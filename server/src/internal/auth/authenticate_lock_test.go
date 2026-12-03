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
)

// The tests in this file replace compareHashAndPassword, so none of them
// may run in parallel with each other or with any other test that does.

const lockTestPassword = "Password12345"

// blockingCompare replaces compareHashAndPassword with one that announces
// each call on entered and then waits for release before running the real
// comparison. It restores the original when the test ends, releasing any
// call still waiting so that no goroutine is left blocked.
func blockingCompare(t *testing.T) (entered <-chan struct{}, release func()) {
	t.Helper()

	in := make(chan struct{}, 16)
	gate := make(chan struct{})
	var once sync.Once
	releaseFn := func() { once.Do(func() { close(gate) }) }

	saved := compareHashAndPassword
	compareHashAndPassword = func(hash, pw []byte) error {
		in <- struct{}{}
		<-gate
		return saved(hash, pw)
	}
	t.Cleanup(func() {
		releaseFn()
		compareHashAndPassword = saved
	})
	return in, releaseFn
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

			entered, release := blockingCompare(t)
			done := make(chan authResult, 1)
			go func() {
				token, _, err := store.AuthenticateUser(tt.username, lockTestPassword)
				done <- authResult{token, err}
			}()
			<-entered

			// TryLock succeeds only if no reader or writer holds the
			// lock, so this needs no timing assumption.
			if !store.mu.TryLock() {
				release()
				<-done
				t.Fatal("AuthenticateUser holds the store lock during the bcrypt comparison")
			}
			store.mu.Unlock()

			// An authenticated request's user lookup completes meanwhile.
			if user, err := store.GetUser("alice"); err != nil || user == nil {
				t.Fatalf("GetUser during a login: user = %v, err = %v", user, err)
			}

			release()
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

// TestAuthenticateUserConcurrentFailuresLockOutExactly runs as many wrong
// password attempts as the lockout threshold, all inside bcrypt at once,
// and checks that every one is counted and the account is locked out
// exactly once.
func TestAuthenticateUserConcurrentFailuresLockOutExactly(t *testing.T) {
	const threshold = 5

	store, cleanup := createTestAuthStoreForStore(t)
	defer cleanup()
	store.maxFailedAttempts = threshold
	if err := store.CreateUser("alice", lockTestPassword, "", "", ""); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	entered, release := blockingCompare(t)
	var wg sync.WaitGroup
	errs := make(chan error, threshold)
	for i := 0; i < threshold; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, err := store.AuthenticateUser("alice", "Wrong-Password-123")
			errs <- err
		}()
	}
	// Every attempt is inside bcrypt before any of them finishes.
	for i := 0; i < threshold; i++ {
		<-entered
	}
	release()
	wg.Wait()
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
		change func(t *testing.T, store *AuthStore)
	}{
		{"disabled", func(t *testing.T, store *AuthStore) {
			if err := store.DisableUser("alice"); err != nil {
				t.Fatalf("DisableUser: %v", err)
			}
		}},
		{"deleted", func(t *testing.T, store *AuthStore) {
			if err := store.DeleteUser("alice"); err != nil {
				t.Fatalf("DeleteUser: %v", err)
			}
		}},
		{"password changed", func(t *testing.T, store *AuthStore) {
			if err := store.UpdateUser("alice", "An0ther-Str0ng-Pass!", "", "", ""); err != nil {
				t.Fatalf("UpdateUser: %v", err)
			}
		}},
		{"federated", func(t *testing.T, store *AuthStore) {
			if _, err := store.db.Exec(
				"UPDATE users SET auth_source = ? WHERE username = ?",
				AuthSourceOIDC, "alice"); err != nil {
				t.Fatalf("federating the account: %v", err)
			}
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store, cleanup := createTestAuthStoreForStore(t)
			defer cleanup()
			if err := store.CreateUser("alice", lockTestPassword, "", "", ""); err != nil {
				t.Fatalf("CreateUser: %v", err)
			}

			entered, release := blockingCompare(t)
			done := make(chan authResult, 1)
			go func() {
				token, _, err := store.AuthenticateUser("alice", lockTestPassword)
				done <- authResult{token, err}
			}()
			<-entered
			tt.change(t, store)
			release()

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
