/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */
package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pgedge/ai-workbench/pkg/hostvalidation"
)

// TestBuildMonitoredConnectionParams_RefusesUnsafeTarget checks the
// collector's defensive check: a stored host or hostaddr that would turn
// the connection into a multi-host list, or a hostaddr that is not an
// IP address, never reaches the DSN, and the error does not repeat the
// stored value (it is written to connections.connection_error).
func TestBuildMonitoredConnectionParams_RefusesUnsafeTarget(t *testing.T) {
	cases := []struct {
		name     string
		host     string
		hostaddr string
	}{
		{"comma host list", "db.example.com,169.254.169.254", ""},
		{"inner bracket host", "db.example.com]", ""},
		{"socket directory host", "/var/run/postgresql", ""},
		{"space host", "db.example.com host=evil.example.com", ""},
		{"quote host", "db.example.com' host='evil.example.com", ""},
		{"bracket hostaddr list", "db.example.com", "127.0.0.1]:6379,[127.0.0.1"},
		{"comma hostaddr list", "db.example.com", "127.0.0.1,169.254.169.254"},
		{"hostaddr host name", "db.example.com", "evil.example.com"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			conn := MonitoredConnection{
				ID:           3,
				Host:         tc.host,
				Port:         5432,
				DatabaseName: "d",
				Username:     "u",
			}
			if tc.hostaddr != "" {
				conn.HostAddr = sql.NullString{String: tc.hostaddr, Valid: true}
			}
			params, err := buildMonitoredConnectionParams(conn, "", "", "")
			if err == nil {
				t.Fatalf("expected a refusal, got params %v", params)
			}
			for _, leaked := range []string{tc.host, tc.hostaddr} {
				if leaked != "" && strings.Contains(err.Error(), leaked) {
					t.Errorf("error %q repeats the stored value %q", err, leaked)
				}
			}
		})
	}
}

// TestBuildMonitoredConnectionParams_HostAddrBareIP checks that a valid
// hostaddr, bracketed or not, is carried as one bare address beside the
// host name, which stays the host pgx verifies TLS against, and that
// with no host the address stands in for one.
func TestBuildMonitoredConnectionParams_HostAddrBareIP(t *testing.T) {
	cases := map[string]string{
		"192.0.2.10":    "192.0.2.10",
		"2001:db8::1":   "2001:db8::1",
		"[2001:db8::1]": "2001:db8::1",
	}
	for stored, want := range cases {
		for _, host := range []string{"db.example.com", ""} {
			t.Run(stored+"/"+host, func(t *testing.T) {
				conn := MonitoredConnection{
					ID:           3,
					Host:         host,
					HostAddr:     sql.NullString{String: stored, Valid: true},
					Port:         5432,
					DatabaseName: "d",
					Username:     "u",
					SSLMode:      sql.NullString{String: "disable", Valid: true},
				}
				dsn, err := buildMonitoredConnectionStringForDatabase(conn, "", "", "")
				if err != nil {
					t.Fatalf("error = %v", err)
				}
				cfg, err := pgconn.ParseConfig(dsn)
				if err != nil {
					t.Fatalf("ParseConfig(%q) failed: %v", dsn, err)
				}
				wantHost := host
				if wantHost == "" {
					wantHost = want
				}
				if cfg.Host != wantHost || len(cfg.Fallbacks) != 0 {
					t.Errorf("host = %q with %d fallbacks, want %q alone",
						cfg.Host, len(cfg.Fallbacks), wantHost)
				}
				if got := cfg.RuntimeParams["hostaddr"]; got != want {
					t.Errorf("hostaddr = %q, want %q", got, want)
				}
			})
		}
	}
}

// TestBuildMonitoredConnectionParams_BracketedHost checks that an IPv6
// literal host stored with one bracket pair reaches the keyword/value
// connection string bare, as pgx needs it.
func TestBuildMonitoredConnectionParams_BracketedHost(t *testing.T) {
	conn := MonitoredConnection{
		ID:           3,
		Host:         "[2001:db8::1]",
		Port:         5432,
		DatabaseName: "d",
		Username:     "u",
		SSLMode:      sql.NullString{String: "disable", Valid: true},
	}
	dsn, err := buildMonitoredConnectionStringForDatabase(conn, "", "", "")
	if err != nil {
		t.Fatalf("error = %v", err)
	}
	cfg, err := pgconn.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("ParseConfig(%q) failed: %v", dsn, err)
	}
	if cfg.Host != "2001:db8::1" {
		t.Errorf("host = %q, want 2001:db8::1", cfg.Host)
	}
}

// TestBuildMonitoredConnectionParams_RefusesEmptyTarget checks that a
// stored connection with neither a host nor a hostaddr is refused rather
// than left to pgx's default host.
func TestBuildMonitoredConnectionParams_RefusesEmptyTarget(t *testing.T) {
	for _, conn := range []MonitoredConnection{
		{ID: 3, Port: 5432, DatabaseName: "d", Username: "u"},
		{ID: 3, Host: "[]", Port: 5432, DatabaseName: "d", Username: "u"},
		{ID: 3, Port: 5432, DatabaseName: "d", Username: "u",
			HostAddr: sql.NullString{String: "", Valid: true}},
	} {
		if params, err := buildMonitoredConnectionParams(conn, "", "", ""); err == nil {
			t.Errorf("host %q: expected a refusal, got params %v", conn.Host, params)
		}
	}
}

// TestMonitoredPoolConfig_HostAddr checks that a hostaddr is taken out
// of the startup parameters and becomes the address pgx dials, whilst
// the host name stays the TLS server name verify-full checks, and that
// the always-blocked floor still applies to that address.
func TestMonitoredPoolConfig_HostAddr(t *testing.T) {
	connStr := "host=db.example.com hostaddr=192.0.2.10 port=5432 user=u dbname=d sslmode=verify-full"
	cfg, err := monitoredPoolConfig(connStr, 1, 0)
	if err != nil {
		t.Fatalf("monitoredPoolConfig: %v", err)
	}
	cc := cfg.ConnConfig
	if _, ok := cc.RuntimeParams["hostaddr"]; ok {
		t.Error("hostaddr left in the startup parameters")
	}
	if cc.Host != "db.example.com" {
		t.Errorf("host = %q, want db.example.com", cc.Host)
	}
	if cc.TLSConfig == nil || cc.TLSConfig.ServerName != "db.example.com" {
		t.Errorf("TLS config = %+v, want ServerName db.example.com", cc.TLSConfig)
	}
	addrs, err := cc.LookupFunc(context.Background(), "db.example.com")
	if err != nil || len(addrs) != 1 || addrs[0] != "192.0.2.10" {
		t.Errorf("lookup = %v, %v, want [192.0.2.10]", addrs, err)
	}

	cfg, err = monitoredPoolConfig(
		"host=db.example.com hostaddr=169.254.169.254 user=u dbname=d sslmode=disable", 1, 0)
	if err != nil {
		t.Fatalf("monitoredPoolConfig: %v", err)
	}
	if _, err := cfg.ConnConfig.LookupFunc(context.Background(), "db.example.com"); !errors.Is(err, hostvalidation.ErrNoPermittedAddress) {
		t.Errorf("metadata hostaddr: err = %v, want ErrNoPermittedAddress", err)
	}

	if _, err := monitoredPoolConfig(
		"host=db.example.com hostaddr=evil.example.com user=u dbname=d sslmode=disable", 1, 0); !errors.Is(err, ErrInvalidMonitoredConnString) {
		t.Errorf("name hostaddr: err = %v, want ErrInvalidMonitoredConnString", err)
	}
}

// TestCreateMonitoredPool_DialsHostAddr checks that the pool dials the
// hostaddr rather than resolving the host name: the name is in the
// reserved .invalid domain, so a lookup would fail, and the error must
// instead be the refused connection on loopback port 1.
func TestCreateMonitoredPool_DialsHostAddr(t *testing.T) {
	connStr := "host=db.invalid hostaddr=127.0.0.1 port=1 user=u dbname=d sslmode=disable connect_timeout=1"
	_, err := createMonitoredPool(context.Background(), connStr, 1, 0)
	if err == nil {
		t.Fatal("expected a dial failure on port 1")
	}
	msg := err.Error()
	if !strings.Contains(msg, "127.0.0.1:1") || strings.Contains(msg, "lookup") {
		t.Errorf("err = %v, want a dial failure on 127.0.0.1:1", err)
	}
}

// TestFirstAddressOnly checks that the lookup keeps only the first
// resolved address and passes a lookup error through unchanged.
func TestFirstAddressOnly(t *testing.T) {
	t.Parallel()
	lookupErr := errors.New("lookup failed")
	cases := []struct {
		name    string
		addrs   []string
		err     error
		want    []string
		wantErr error
	}{
		{"several addresses", []string{"192.0.2.1", "192.0.2.2", "2001:db8::1"}, nil, []string{"192.0.2.1"}, nil},
		{"one address", []string{"192.0.2.1"}, nil, []string{"192.0.2.1"}, nil},
		{"no address", nil, nil, nil, nil},
		{"lookup error", []string{"192.0.2.1"}, lookupErr, nil, lookupErr},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lookup := firstAddressOnly(func(context.Context, string) ([]string, error) {
				return tc.addrs, tc.err
			})
			got, err := lookup(context.Background(), "db.example.com")
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Errorf("addrs = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestFirstAddressOnly_DialsOneAddress checks that a connect to a name
// resolving to a refused address and a filtered one dials the first
// address only, so the connect fails as soon as the first is refused
// rather than after the second times out. It covers every attempt pgx
// makes, including the plain-text retry sslmode=prefer adds.
func TestFirstAddressOnly_DialsOneAddress(t *testing.T) {
	t.Parallel()
	cfg, err := pgconn.ParseConfig("host=db.example.com port=5432 user=u dbname=d sslmode=prefer connect_timeout=10")
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	cfg.LookupFunc = firstAddressOnly(func(context.Context, string) ([]string, error) {
		// The first address refuses; the second stands for one that
		// drops packets and would only fail at connect_timeout.
		return []string{"192.0.2.1", "192.0.2.2"}, nil
	})
	var mu sync.Mutex
	var dials []string
	refused := errors.New("connection refused")
	cfg.DialFunc = func(_ context.Context, _, addr string) (net.Conn, error) {
		mu.Lock()
		defer mu.Unlock()
		dials = append(dials, addr)
		return nil, refused
	}
	if _, err := pgconn.ConnectConfig(context.Background(), cfg); !errors.Is(err, refused) {
		t.Fatalf("err = %v, want the refused dial", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(dials) == 0 {
		t.Fatal("no address was tried")
	}
	for _, addr := range dials {
		if addr != "192.0.2.1:5432" {
			t.Errorf("tried %s, want only 192.0.2.1:5432 (all dials: %v)", addr, dials)
		}
	}
}

// TestMonitoredPoolConfig_DialsFirstAddressOnly checks that the pool's
// lookup is wrapped by firstAddressOnly: a name resolving to more than
// one address still yields one.
func TestMonitoredPoolConfig_DialsFirstAddressOnly(t *testing.T) {
	t.Parallel()
	cfg, err := monitoredPoolConfig("host=localhost port=5432 user=u dbname=d sslmode=disable", 1, 0)
	if err != nil {
		t.Fatalf("monitoredPoolConfig: %v", err)
	}
	addrs, err := cfg.ConnConfig.LookupFunc(context.Background(), "localhost")
	if err != nil {
		t.Fatalf("lookup localhost: %v", err)
	}
	if len(addrs) != 1 {
		t.Errorf("addrs = %v, want exactly one", addrs)
	}
}

// TestResolveOnce checks that the lookup calls through once per host
// name and repeats that answer, or that error, on every later call for
// the same name, whilst another name gets its own lookup.
func TestResolveOnce(t *testing.T) {
	t.Parallel()
	lookupErr := errors.New("lookup failed")
	calls := map[string]int{}
	lookup := resolveOnce(func(_ context.Context, host string) ([]string, error) {
		calls[host]++
		if host == "bad.example.com" {
			return nil, lookupErr
		}
		// A rotating zone: each call answers with a different address.
		return []string{fmt.Sprintf("192.0.2.%d", calls[host])}, nil
	})
	ctx := context.Background()
	for range 3 {
		addrs, err := lookup(ctx, "db.example.com")
		if err != nil || len(addrs) != 1 || addrs[0] != "192.0.2.1" {
			t.Fatalf("db.example.com: got %v, %v, want [192.0.2.1]", addrs, err)
		}
		// A caller changing the slice must not change the next answer.
		addrs[0] = "198.51.100.1"
		if _, err := lookup(ctx, "bad.example.com"); !errors.Is(err, lookupErr) {
			t.Fatalf("bad.example.com: err = %v, want %v", err, lookupErr)
		}
	}
	if addrs, err := lookup(ctx, "other.example.com"); err != nil || addrs[0] != "192.0.2.1" {
		t.Errorf("other.example.com: got %v, %v, want its own lookup", addrs, err)
	}
	for host, n := range calls {
		if n != 1 {
			t.Errorf("%s looked up %d times, want 1", host, n)
		}
	}
}

// TestLookupWithin checks that the lookup passes an answer or error
// through when it arrives in time, and otherwise gives up at the bound
// with an error wrapping context.DeadlineExceeded, even when the lookup
// it wraps ignores its context, as a slow DNS server would make it.
func TestLookupWithin(t *testing.T) {
	t.Parallel()
	lookupErr := errors.New("lookup failed")

	t.Run("answer in time", func(t *testing.T) {
		t.Parallel()
		lookup := lookupWithin(time.Minute, func(ctx context.Context, host string) ([]string, error) {
			if _, ok := ctx.Deadline(); !ok {
				t.Error("the wrapped lookup ran without a deadline")
			}
			return []string{"192.0.2.1"}, nil
		})
		addrs, err := lookup(context.Background(), "db.example.com")
		if err != nil || len(addrs) != 1 || addrs[0] != "192.0.2.1" {
			t.Errorf("got %v, %v, want [192.0.2.1]", addrs, err)
		}
	})

	t.Run("error in time", func(t *testing.T) {
		t.Parallel()
		lookup := lookupWithin(time.Minute, func(context.Context, string) ([]string, error) {
			return nil, lookupErr
		})
		if _, err := lookup(context.Background(), "db.example.com"); !errors.Is(err, lookupErr) {
			t.Errorf("err = %v, want %v", err, lookupErr)
		}
	})

	t.Run("gives up at the bound", func(t *testing.T) {
		t.Parallel()
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		// The answer never comes before the bound, and the lookup does
		// not watch its context.
		lookup := lookupWithin(10*time.Millisecond, func(context.Context, string) ([]string, error) {
			<-release
			return []string{"192.0.2.1"}, nil
		})
		addrs, err := lookup(context.Background(), "db.example.com")
		if !errors.Is(err, context.DeadlineExceeded) || addrs != nil {
			t.Errorf("got %v, %v, want no addresses and a deadline error", addrs, err)
		}
	})

	t.Run("stops when the caller's context ends", func(t *testing.T) {
		t.Parallel()
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		// The bound is far off and the lookup never answers, so only
		// the caller's cancellation can end the wait.
		lookup := lookupWithin(time.Minute, func(context.Context, string) ([]string, error) {
			<-release
			return []string{"192.0.2.1"}, nil
		})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		addrs, err := lookup(ctx, "db.example.com")
		if !errors.Is(err, context.Canceled) || addrs != nil {
			t.Errorf("got %v, %v, want no addresses and a cancellation error", addrs, err)
		}
	})
}

// TestMonitoredPool_BoundsLookup checks that every connect of a
// monitored pool runs its lookup under a MonitoredLookupTimeout
// deadline, and that a sslmode=prefer connect whose lookup fails does
// not look the name up again for its plain-text retry, so a slow DNS
// answer is waited for at most once per connect.
func TestMonitoredPool_BoundsLookup(t *testing.T) {
	t.Parallel()
	cfg, err := monitoredPoolConfig("host=db.example.com port=5432 user=u dbname=d sslmode=prefer", 1, 0)
	if err != nil {
		t.Fatalf("monitoredPoolConfig: %v", err)
	}
	var mu sync.Mutex
	var remaining []time.Duration
	lookupErr := errors.New("lookup failed")
	cfg.ConnConfig.LookupFunc = func(ctx context.Context, _ string) ([]string, error) {
		mu.Lock()
		defer mu.Unlock()
		if deadline, ok := ctx.Deadline(); ok {
			remaining = append(remaining, time.Until(deadline))
		} else {
			remaining = append(remaining, -1)
		}
		return nil, lookupErr
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("NewWithConfig: %v", err)
	}
	defer pool.Close()

	before := time.Now()
	if err := pool.Ping(context.Background()); !errors.Is(err, lookupErr) {
		t.Fatalf("err = %v, want the lookup error", err)
	}
	elapsed := time.Since(before)
	mu.Lock()
	defer mu.Unlock()
	if len(remaining) != 1 {
		t.Fatalf("looked up %d times, want once", len(remaining))
	}
	if remaining[0] > MonitoredLookupTimeout || remaining[0] < MonitoredLookupTimeout-elapsed {
		t.Errorf("lookup deadline %v away, want MonitoredLookupTimeout (%v)", remaining[0], MonitoredLookupTimeout)
	}
}

// TestMonitoredPool_PreferDialsOneAddressPerConnect checks that, under
// sslmode=prefer, the TLS attempt and the plain-text retry of one
// connect dial the same address even when the host name's records
// rotate between lookups, so that the connect fails within a single
// connect_timeout; and that the next connect resolves the name again.
// The rotating lookup stands in for a DNS zone whose answers change on
// every query.
func TestMonitoredPool_PreferDialsOneAddressPerConnect(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	lookups := 0
	rotating := func(context.Context, string) ([]string, error) {
		mu.Lock()
		defer mu.Unlock()
		lookups++
		return []string{fmt.Sprintf("192.0.2.%d", lookups)}, nil
	}
	var dials []string
	refused := errors.New("connection refused")
	dial := func(_ context.Context, _, addr string) (net.Conn, error) {
		mu.Lock()
		defer mu.Unlock()
		dials = append(dials, addr)
		return nil, refused
	}

	// Without resolveOnce pgx looks the name up for each attempt, so the
	// rotating lookup does give the two attempts different addresses;
	// if it stops doing so this test no longer exercises anything.
	raw, err := pgconn.ParseConfig("host=db.example.com port=5432 user=u dbname=d sslmode=prefer")
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	raw.LookupFunc = rotating
	raw.DialFunc = dial
	if _, err := pgconn.ConnectConfig(context.Background(), raw); !errors.Is(err, refused) {
		t.Fatalf("unwrapped connect: err = %v, want the refused dial", err)
	}
	mu.Lock()
	if len(dials) != 2 || dials[0] == dials[1] {
		t.Fatalf("unwrapped connect dialed %v, want two different addresses", dials)
	}
	dials, lookups = nil, 0
	mu.Unlock()

	cfg, err := monitoredPoolConfig("host=db.example.com port=5432 user=u dbname=d sslmode=prefer", 1, 0)
	if err != nil {
		t.Fatalf("monitoredPoolConfig: %v", err)
	}
	cfg.ConnConfig.LookupFunc = rotating
	cfg.ConnConfig.DialFunc = dial
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("NewWithConfig: %v", err)
	}
	defer pool.Close()

	for connect, want := range []string{"192.0.2.1:5432", "192.0.2.2:5432"} {
		if err := pool.Ping(context.Background()); !errors.Is(err, refused) {
			t.Fatalf("connect %d: err = %v, want the refused dial", connect+1, err)
		}
		mu.Lock()
		got := dials
		dials = nil
		mu.Unlock()
		if len(got) != 2 {
			t.Fatalf("connect %d tried %v, want the TLS attempt and the plain-text retry", connect+1, got)
		}
		for _, addr := range got {
			if addr != want {
				t.Errorf("connect %d tried %v, want only %s", connect+1, got, want)
			}
		}
	}
}
