/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */
package auth

import (
	"sync"
	"testing"
	"time"
)

// The tests in this file replace compareHashAndPassword,
// generateFromPassword and loginLockedHook, so none of them may run in
// parallel with each other or with any other test that does.

const lockTestPassword = "Password12345"

// lockTestDeadline bounds each wait for another goroutine. It is reached
// only when a regression leaves that goroutine blocked or makes it skip the
// step being waited for, and then turns a hang into a prompt failure; a
// passing test never waits for it.
const lockTestDeadline = 30 * time.Second

// gate holds each call of a replaced bcrypt function until the test
// releases it, announcing the call on entered first.
type gate struct {
	entered chan struct{}
	open    chan struct{}
	once    sync.Once
}

func newGate(t *testing.T) *gate {
	t.Helper()
	g := &gate{entered: make(chan struct{}, 16), open: make(chan struct{})}
	t.Cleanup(g.release)
	return g
}

func (g *gate) wait() {
	g.entered <- struct{}{}
	<-g.open
}

// release lets every held call, and every later one, through. It may be
// called more than once.
func (g *gate) release() { g.once.Do(func() { close(g.open) }) }

// awaitEntry waits for a held call. It fails the test, after releasing the
// gate and letting the operation finish, if the operation returns without
// making the call or makes no progress before the deadline.
func awaitEntry[T any](t *testing.T, g *gate, done <-chan T) {
	t.Helper()
	select {
	case <-g.entered:
	case <-done:
		t.Fatal("the operation finished without making the bcrypt call")
	case <-time.After(lockTestDeadline):
		g.release()
		<-done
		t.Fatal("the operation did not reach the bcrypt call")
	}
}

// blockingCompare replaces compareHashAndPassword with one that waits on
// the returned gate before running the real comparison. It restores the
// original when the test ends, after releasing the gate so that no
// goroutine is left blocked.
func blockingCompare(t *testing.T) *gate {
	t.Helper()
	g := newGate(t)
	saved := compareHashAndPassword
	compareHashAndPassword = func(hash, pw []byte) error {
		g.wait()
		return saved(hash, pw)
	}
	t.Cleanup(func() { compareHashAndPassword = saved })
	return g
}

// blockingGenerate does the same for generateFromPassword.
func blockingGenerate(t *testing.T) *gate {
	t.Helper()
	g := newGate(t)
	saved := generateFromPassword
	generateFromPassword = func(pw []byte, cost int) ([]byte, error) {
		g.wait()
		return saved(pw, cost)
	}
	t.Cleanup(func() { generateFromPassword = saved })
	return g
}

// assertLockFree fails the test if any reader or writer holds the store
// lock. TryLock succeeds only if none does, so this needs no timing
// assumption.
func assertLockFree(t *testing.T, store *AuthStore, g *gate, done <-chan error) {
	t.Helper()
	if !store.mu.TryLock() {
		g.release()
		<-done
		t.Fatal("the store lock is held during the bcrypt call")
	}
	store.mu.Unlock()
}

type authResult struct {
	token string
	err   error
}

// TestAuthenticateUserReleasesLockDuringCompare checks that the store lock
// is free whilst AuthenticateUser waits on bcrypt, on the real-password
// path and on each path that compares against the timing-equalizer hash,
// so that authenticated requests are not held up by login attempts.
func TestAuthenticateUserReleasesLockDuringCompare(t *testing.T) {
	tests := []struct {
		name     string
		username string
		setup    func(t *testing.T, store *AuthStore)
	}{
		{name: "local user", username: "alice"},
		{name: "unknown user", username: "nobody"},
		{
			name:     "service account",
			username: "svc",
			setup: func(t *testing.T, store *AuthStore) {
				if err := store.CreateServiceAccount("svc", "", "", ""); err != nil {
					t.Fatalf("CreateServiceAccount: %v", err)
				}
			},
		},
		{
			name:     "disabled user",
			username: "alice",
			setup: func(t *testing.T, store *AuthStore) {
				if err := store.DisableUser("alice"); err != nil {
					t.Fatalf("DisableUser: %v", err)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store, cleanup := createTestAuthStoreForStore(t)
			defer cleanup()
			if err := store.CreateUser("alice", lockTestPassword, "", "", ""); err != nil {
				t.Fatalf("CreateUser: %v", err)
			}
			if tt.setup != nil {
				tt.setup(t, store)
			}

			g := blockingCompare(t)
			done := make(chan authResult, 1)
			go func() {
				token, _, err := store.AuthenticateUser(tt.username, lockTestPassword)
				done <- authResult{token, err}
			}()
			awaitEntry(t, g, done)

			// TryLock succeeds only if no reader or writer holds the
			// lock, so this needs no timing assumption.
			if !store.mu.TryLock() {
				g.release()
				<-done
				t.Fatal("AuthenticateUser holds the store lock during the bcrypt comparison")
			}
			store.mu.Unlock()

			// An authenticated request's user lookup completes meanwhile.
			if user, err := store.GetUser("alice"); err != nil || user == nil {
				t.Fatalf("GetUser during a login: user = %v, err = %v", user, err)
			}

			g.release()
			res := <-done
			if tt.name == "local user" {
				if res.err != nil || res.token == "" {
					t.Fatalf("AuthenticateUser: token = %q, err = %v", res.token, res.err)
				}
			} else if res.err == nil {
				t.Fatal("AuthenticateUser succeeded on a path that must fail")
			}
		})
	}
}

// TestAuthenticateUserConcurrentFailuresLockOutExactly runs more wrong
// password attempts than the lockout threshold, all inside bcrypt at once,
// and checks that they are counted up to the threshold and no further, and
// that the account is locked out exactly once.
func TestAuthenticateUserConcurrentFailuresLockOutExactly(t *testing.T) {
	const threshold = 5
	const attempts = threshold + 5

	store, cleanup := createTestAuthStoreForStore(t)
	defer cleanup()
	store.maxFailedAttempts = threshold
	if err := store.CreateUser("alice", lockTestPassword, "", "", ""); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	g := blockingCompare(t)
	var wg sync.WaitGroup
	errs := make(chan error, attempts)
	for i := 0; i < attempts; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, err := store.AuthenticateUser("alice", "Wrong-Password-123")
			errs <- err
		}()
	}
	// Every attempt is inside bcrypt before any of them finishes.
	allDone := make(chan struct{})
	go func() {
		wg.Wait()
		close(allDone)
	}()
	for i := 0; i < attempts; i++ {
		awaitEntry(t, g, allDone)
	}
	g.release()
	<-allDone
	close(errs)
	for err := range errs {
		if err == nil || err.Error() != "invalid username or password" {
			t.Errorf("err = %v, want invalid username or password", err)
		}
	}

	var failed int
	var enabled bool
	if err := store.db.QueryRow(
		"SELECT failed_attempts, enabled FROM users WHERE username = ?",
		"alice").Scan(&failed, &enabled); err != nil {
		t.Fatalf("reading the user: %v", err)
	}
	if failed != threshold {
		t.Errorf("failed_attempts = %d, want %d", failed, threshold)
	}
	if enabled {
		t.Error("account still enabled after reaching the lockout threshold")
	}

	var lockouts int
	if err := store.db.QueryRow(
		"SELECT COUNT(*) FROM audit_events WHERE action = 'user.disable' AND target_name = ?",
		"alice").Scan(&lockouts); err != nil {
		t.Fatalf("counting lockout events: %v", err)
	}
	if lockouts != 1 {
		t.Errorf("recorded %d lockout events, want 1", lockouts)
	}
}

// TestAuthenticateUserRechecksAccountBeforeSession changes the account
// whilst a correct password is inside bcrypt, and checks that no session
// is created for an account that was disabled, deleted, given a new
// password or federated in the meantime.
func TestAuthenticateUserRechecksAccountBeforeSession(t *testing.T) {
	tests := []struct {
		name   string
		change func(store *AuthStore) error
	}{
		{"disabled", func(store *AuthStore) error {
			return store.DisableUser("alice")
		}},
		{"deleted", func(store *AuthStore) error {
			return store.DeleteUser("alice")
		}},
		{"password changed", func(store *AuthStore) error {
			return store.UpdateUser("alice", "An0ther-Str0ng-Pass!", "", "", "")
		}},
		{"federated", func(store *AuthStore) error {
			_, err := store.db.Exec(
				"UPDATE users SET auth_source = ? WHERE username = ?",
				AuthSourceOIDC, "alice")
			return err
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store, cleanup := createTestAuthStoreForStore(t)
			defer cleanup()
			if err := store.CreateUser("alice", lockTestPassword, "", "", ""); err != nil {
				t.Fatalf("CreateUser: %v", err)
			}

			g := blockingCompare(t)
			done := make(chan authResult, 1)
			go func() {
				token, _, err := store.AuthenticateUser("alice", lockTestPassword)
				done <- authResult{token, err}
			}()
			awaitEntry(t, g, done)

			// The change runs in its own goroutine so that, if the login
			// held the store lock across bcrypt, the test fails at the
			// deadline instead of deadlocking.
			changed := make(chan error, 1)
			go func() { changed <- tt.change(store) }()
			select {
			case err := <-changed:
				if err != nil {
					g.release()
					<-done
					t.Fatalf("changing the account: %v", err)
				}
			case <-time.After(lockTestDeadline):
				g.release()
				<-done
				<-changed
				t.Fatal("the account could not be changed whilst a login was inside bcrypt")
			}
			g.release()

			res := <-done
			if res.err == nil || res.err.Error() != "invalid username or password" {
				t.Errorf("err = %v, want invalid username or password", res.err)
			}
			if res.token != "" {
				t.Error("a session token was issued")
			}
			count := 0
			store.sessions.Range(func(_, _ any) bool {
				count++
				return true
			})
			if count != 0 {
				t.Errorf("%d sessions exist, want 0", count)
			}
		})
	}
}

// TestLoginHelpersFailClosedOnStoreErrors checks that a renamed account or
// a database error never lets a verified login through to a session, and
// that a failure which cannot be recorded does not panic.
func TestLoginHelpersFailClosedOnStoreErrors(t *testing.T) {
	store, cleanup := createTestAuthStoreForStore(t)
	defer cleanup()
	if err := store.CreateUser("alice", lockTestPassword, "", "", ""); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	user, _, err := store.readLoginUser("alice")
	if err != nil {
		t.Fatalf("readLoginUser: %v", err)
	}

	// A renamed account is not the account that was verified.
	renamed := user
	renamed.Username = "someone-else"
	store.mu.Lock()
	ok := store.loginStillValidLocked(renamed)
	store.mu.Unlock()
	if ok {
		t.Error("a login verified under another username was accepted")
	}

	if err := store.db.Close(); err != nil {
		t.Fatalf("db.Close: %v", err)
	}
	store.recordFailedLogin(user.ID, "alice")
	store.mu.Lock()
	ok = store.loginStillValidLocked(user)
	store.mu.Unlock()
	if ok {
		t.Error("a login was accepted when the account could not be re-read")
	}
}

// TestAuthenticateUserHoldsLockForLockedSteps checks that the two steps of
// AuthenticateUser that must not interleave with other writers hold the
// store lock for writing: counting a failure, and re-checking the account
// through to creating its session, so that a password change cannot commit
// between the re-check and the session insert.
func TestAuthenticateUserHoldsLockForLockedSteps(t *testing.T) {
	tests := []struct {
		name     string
		password string
		wantOK   bool
	}{
		{name: "session", password: lockTestPassword, wantOK: true},
		{name: "failure count", password: "Wrong-Password-123"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store, cleanup := createTestAuthStoreForStore(t)
			defer cleanup()
			if err := store.CreateUser("alice", lockTestPassword, "", "", ""); err != nil {
				t.Fatalf("CreateUser: %v", err)
			}

			calls, unlocked := 0, 0
			loginLockedHook = func() {
				calls++
				if store.mu.TryLock() {
					unlocked++
					store.mu.Unlock()
				}
			}
			t.Cleanup(func() { loginLockedHook = nil })

			token, _, err := store.AuthenticateUser("alice", tt.password)
			if (err == nil) != tt.wantOK || (token != "") != tt.wantOK {
				t.Fatalf("AuthenticateUser: token = %q, err = %v", token, err)
			}
			if calls != 1 {
				t.Fatalf("the locked step ran %d times, want 1", calls)
			}
			if unlocked != 0 {
				t.Error("the store lock was free during a step that must hold it")
			}
		})
	}
}

// TestPasswordHashingRunsOutsideTheLock checks that every caller of
// prepareHash, and so of bcrypt's hashing, leaves the store lock free whilst
// it hashes, so that creating or re-passwording an account, provisioning a
// federated user or unlinking one does not stall other requests.
func TestPasswordHashingRunsOutsideTheLock(t *testing.T) {
	newPassword := "An0ther-Str0ng-Pass!"
	tests := []struct {
		name  string
		setup func(t *testing.T, store *AuthStore)
		run   func(store *AuthStore) error
	}{
		{name: "create user", run: func(store *AuthStore) error {
			return store.CreateUser("bob", lockTestPassword, "", "", "")
		}},
		{name: "update user", run: func(store *AuthStore) error {
			return store.UpdateUser("alice", newPassword, "", "", "")
		}},
		{name: "atomic update", run: func(store *AuthStore) error {
			return store.UpdateUserAtomic("alice", UserUpdate{Password: &newPassword})
		}},
		{name: "federated provisioning", run: func(store *AuthStore) error {
			_, err := store.ResolveFederatedUser(testIdentity(),
				FederationOptions{ProvisionUsers: true})
			return err
		}},
		{
			name: "federated unlink",
			setup: func(t *testing.T, store *AuthStore) {
				linkedLocalUser(t, store, "carol")
			},
			run: func(store *AuthStore) error {
				_, _, err := store.UnlinkFederatedIdentity("carol", false)
				return err
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store, cleanup := createTestAuthStoreForStore(t)
			defer cleanup()
			if err := store.CreateUser("alice", lockTestPassword, "", "", ""); err != nil {
				t.Fatalf("CreateUser: %v", err)
			}
			if tt.setup != nil {
				tt.setup(t, store)
			}

			g := blockingGenerate(t)
			done := make(chan error, 1)
			go func() { done <- tt.run(store) }()
			awaitEntry(t, g, done)
			assertLockFree(t, store, g, done)

			g.release()
			if err := <-done; err != nil {
				t.Fatalf("%s: %v", tt.name, err)
			}
		})
	}
}

// TestUnusablePasswordHashRefusesAnEmptyHash checks that an empty hash,
// which the empty password would verify against, is never handed back for
// storing on a federated account.
func TestUnusablePasswordHashRefusesAnEmptyHash(t *testing.T) {
	store, cleanup := createTestAuthStoreForStore(t)
	defer cleanup()

	saved := generateFromPassword
	generateFromPassword = func([]byte, int) ([]byte, error) { return []byte{}, nil }
	t.Cleanup(func() { generateFromPassword = saved })

	if got := store.unusablePasswordHash(); got.err == nil {
		t.Errorf("unusablePasswordHash returned %q without an error", got.hash)
	}
}

// TestProvisionFederatedUserLockedSurfacesDatabaseErrors covers the username
// check failing once the caller holds the lock, which a closed database
// cannot reach through ResolveFederatedUser because its subject lookup fails
// first.
func TestProvisionFederatedUserLockedSurfacesDatabaseErrors(t *testing.T) {
	store, cleanup := createTestAuthStoreForStore(t)
	defer cleanup()
	if err := store.db.Close(); err != nil {
		t.Fatalf("db.Close: %v", err)
	}

	identity := testIdentity()
	store.mu.Lock()
	_, err := store.provisionFederatedUserLocked(identity,
		ExternalSubjectKey(identity.Issuer, identity.Subject), "unused")
	store.mu.Unlock()
	if err == nil {
		t.Fatal("provisioning through a closed store succeeded")
	}
}

// TestResolveFederatedUserRechecksTheSubjectUnderTheLock starts two first
// logins for one new subject, holds both whilst they hash their unusable
// password with the lock free, then lets them finish. The second to take the
// lock must find the account the first created rather than try to create
// another, so both return the same account and only one user.create event is
// recorded.
func TestResolveFederatedUserRechecksTheSubjectUnderTheLock(t *testing.T) {
	store, cleanup := createTestAuthStoreForStore(t)
	defer cleanup()

	g := blockingGenerate(t)
	results := make(chan resolveResult, 2)
	for range 2 {
		go func() {
			user, err := store.ResolveFederatedUser(testIdentity(),
				FederationOptions{ProvisionUsers: true})
			results <- resolveResult{user: user, err: err}
		}()
	}
	awaitEntry(t, g, results)
	awaitEntry(t, g, results)

	g.release()
	var ids []int64
	for range 2 {
		r := <-results
		if r.err != nil {
			t.Fatalf("ResolveFederatedUser: %v", r.err)
		}
		ids = append(ids, r.user.ID)
	}
	if ids[0] != ids[1] {
		t.Errorf("the two logins resolved to accounts %d and %d, want one account",
			ids[0], ids[1])
	}
	if got := len(federatedEvents(t, store, "user.create")); got != 1 {
		t.Errorf("recorded %d user.create event(s), want 1", got)
	}
}

// TestResolveFederatedUserFailsWhenTheRecheckFails covers the subject lookup
// under the lock failing after the unlocked lookup and the hash succeeded.
func TestResolveFederatedUserFailsWhenTheRecheckFails(t *testing.T) {
	store, cleanup := createTestAuthStoreForStore(t)
	defer cleanup()

	g := blockingGenerate(t)
	results := make(chan resolveResult, 1)
	go func() {
		user, err := store.ResolveFederatedUser(testIdentity(),
			FederationOptions{ProvisionUsers: true})
		results <- resolveResult{user: user, err: err}
	}()
	awaitEntry(t, g, results)
	if err := store.db.Close(); err != nil {
		g.release()
		<-results
		t.Fatalf("db.Close: %v", err)
	}

	g.release()
	if r := <-results; r.err == nil {
		t.Fatal("provisioning succeeded although the re-check could not run")
	}
}

type resolveResult struct {
	user *StoredUser
	err  error
}
