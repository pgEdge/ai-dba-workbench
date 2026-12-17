# Security Auditor Knowledge Base

This file records where the security-sensitive code in the pgEdge AI
DBA Workbench lives and which design decisions an audit should take as
given. It is a map, not a checklist: verify every entry against the
code before relying on it, and correct the entry when the code has
moved.

## Security-Sensitive Locations

| Location | Why it matters |
|----------|----------------|
| `server/src/internal/auth/` | Users, groups, tokens, permissions and the RBAC checker, backed by SQLite |
| `server/src/internal/auth/federation.go` | Federated identity: linking, provisioning, group reconciliation and unlinking |
| `server/src/internal/oidc/` | OIDC discovery, the authorisation request, ID-token verification, claim extraction and the sealed login-state cookie |
| `server/src/internal/api/` | HTTP handlers; every mutating handler carries an authorisation gate (see `../golang-expert/rbac-patterns.md`) |
| `server/src/internal/tools/` | MCP tools, including ones that execute SQL against monitored databases |
| `server/src/internal/sqllex/` | Shared SQL lexer, side-effecting-function classifier and simple-predicate check (`predicate.go`, which keeps `count_rows`' `where` from reading other tables) used by the query endpoint and the MCP query tools. `ClassifyReadStatement` is the single statement guard both MCP query tools apply: one statement, an allowed first keyword, and no modifying keyword in a WITH statement, under either `standard_conforming_strings` reading. The read-only transaction and this classifier are guardrails, not a security boundary: the classifier refuses known side-effecting functions such as `pg_terminate_backend` (which run inside a read-only transaction) and functions that run SQL given as text, but cannot see SQL built at runtime, such as PL/pgSQL `EXECUTE` in a user-defined function. The monitored role's privileges are the boundary (no write privileges, EXECUTE revoked on dblink, tablefunc and server-side file functions). `test_query` is exempt from the tool-level privilege check (`context_aware_provider.go`) and needs only read access to the connection, so it must never execute what it validates |
| `server/src/internal/database/` | Datastore queries; identifier interpolation is allow-listed and quoted |
| `server/src/internal/llmproxy/` | Outbound proxy to LLM providers with its own `authorize` step and provider API keys |
| `pkg/crypto/` | Encryption of stored monitored-database passwords (AES-GCM) |
| `pkg/smtpauth/` | SMTP PLAIN auth for the alerter's email notifier and the server's test send. Every SMTP login goes through `smtpauth.PlainAuth`, built on the dialled connection, which without TLS sends credentials only when that connection's remote address is loopback; `net/smtp.PlainAuth` must not be used, because its `localhost` exception trusts the host name (#843) |
| `collector/src/database/` | Decrypts credentials through `pkg/crypto` to open monitored connections |
| `collector/src/database/coldfront_insert.go`, `collector/src/probes/coldfront_insert.go` | ColdFront write path (`use_coldfront_for_metrics`): server-side functions that render monitored-server values into a literal INSERT, and the collector code that batches rows into them |
| `alerter/src/` | Alert evaluation and outbound notifications (email, webhook, messaging) |
| `client/src/` | Bearer token handling, admin panels and any rendering of server-supplied text |

## Design Decisions to Audit Against

- Passwords are hashed with bcrypt at cost 12 (`DefaultBcryptCost` in
  `auth/store.go`). Every failed login in `AuthenticateUser` makes
  exactly one bcrypt comparison: unknown usernames, service accounts
  and federated accounts compare against a timing-equaliser dummy
  hash, whilst disabled accounts (including those locked out) compare
  against their own stored hash, as a wrong password does. The
  `failed_attempts` write on the enabled wrong-password path remains a
  small known timing difference (sub-millisecond to a few milliseconds
  against about 250 ms of bcrypt, capped by the 10-attempt lockout),
  pending a decision by the maintainer.
- No bcrypt call runs with `AuthStore.mu` held (GHSA-8r4m-xjrg-xgc5):
  `AuthenticateUser` reads the account under the read lock, compares
  unlocked, then takes the write lock only to count a failure (an
  atomic `failed_attempts + 1 ... RETURNING` on enabled accounts, so
  concurrent failures lock out exactly once) or to re-check the
  account (same id, username and hash, enabled, local, not a service
  account) before creating the session. User create and password
  updates hash before taking the lock via `prepareHash`, and federated
  provisioning and unlinking hash their unusable password the same way
  (`unusablePasswordHash`), provisioning then re-checking the subject
  under the lock before it inserts.
- Session and service tokens are 32 random bytes from `crypto/rand`
  and are stored as SHA-256 hashes; the raw token is shown once.
- Clients authenticate with a bearer token in the `Authorization`
  header, with a `session_token` cookie as the fallback
  (`ExtractBearerToken` in `auth/middleware.go`). There is no
  httpOnly-cookie-only mode; advice assuming one does not apply.
- SQL against Postgres is parameterised with pgx (`$1`); the SQLite
  auth store uses `database/sql` with `?` placeholders. Relation and
  column names that must be interpolated are validated against a
  live-discovered allow-list and quoted (see
  `../golang-expert/metrics-queries.md`).
- The exception to the injection rule is deliberate: MCP tools that
  run operator-supplied SQL execute it as written, under the
  monitored connection's own privileges.
- The read-only MCP tools (`query_database`, `execute_explain`,
  `count_rows`, `test_query`, `query_datastore`) run SQL through
  `tools.BeginReadOnlyTx`, which always rolls back and never commits,
  so nothing a statement creates in the transaction outlives the call.
- `count_rows` is a separate MCP privilege from `query_database`
  (`cmd/mcp-server/privileges.go`), so its interpolated `where` must
  never read a table other than the one it names. `validateWhereClause`
  (`internal/tools/count_rows.go`) calls
  `sqllex.CheckPredicateUnderAnyReading` (`internal/sqllex/predicate.go`),
  which rejects `SELECT`, `TABLE` and `EXISTS` (every subquery), set
  operations and trailing clauses (`GROUP BY`, `ORDER BY`, `LIMIT`,
  `FOR` at depth 0 and so on). Every name followed by `(` must be on
  `allowedPredicateFunctions` (string, numeric, date/time, network,
  text search, range, array and JSON functions that read only their
  arguments, plus grammar forms such as `coalesce` and `trim`), or be
  a keyword that is not a call (`and (`, `in (`, `any (`), `LIKE`,
  `ILIKE`, `SIMILAR` or `ESCAPE` after an operand, or a type's
  modifier. Functions that multiply their input's length (`repeat`,
  `lpad`, `rpad`, `replace`, `regexp_replace`) are left off, since
  nested they exhaust server memory. Every type after `::`, after `AS`
  inside `CAST`, or before a literal (`date '...'`) must be on
  `allowedPredicateTypes`: built-in scalar types, bare, quoted or
  `pg_catalog.`-qualified, and their `_name` and `name[]` arrays
  (`typeAt`). So row types (`NULL::pg_authid`), domains, enums, `oid`,
  `name`, `xml` and the array forms of the `reg*` types (`_regclass`)
  are refused. A deny-list cannot work here, because field selection
  calls any one-argument function (`(x).pg_read_file`,
  `t.row_to_json` is `row_to_json(t)`) and the catalogue readers
  (`pg_get_functiondef`, `obj_description`, `pg_stat_get_*`,
  `version()`) are executable by every role. So a dot is allowed only
  in a name chain that qualifies a column with the named table or
  schema and table, or a type, collation or allowed function with
  `pg_catalog`. The handler re-checks the clause with the table's
  columns from `pg_attribute` (`relationColumns`,
  `checkWhereClauseColumns`), so a qualified name must end in a real
  column (bare names are left to the server). A quoted name matches
  only as written (`"LOWER"` is refused). The OID alias types
  (`regclass`, `regrole` and the other `reg*` types) and `aclitem`,
  with any leading underscores, are refused anywhere as a second
  guard, since their input functions read the catalogs. A number with
  a letter, `_`, `$` or quote glued to it fails closed (`1x''`,
  `1.e0union`), beyond PostgreSQL 16's digit separators (`1_000`) and
  hexadecimal, octal and binary integers (`0x1F`, `radixIntegerEnd`),
  except that a radix integer before `(` is refused, since older
  releases read `0xab(` as `0` then a call to `xab`.
  Implicit casts from integers to `regconfig` mean
  `to_tsvector(99999, 'a')` says whether a text search configuration
  OID exists; that is accepted. Errors never echo the caller's names.
  Only `;` and comments are checked as characters, and only outside
  literals. The side-effect check runs too, as a second guard. A new
  SQL-taking tool that is not `query_database` needs the same
  treatment. Further rules for `count_rows`:
  - It refuses any relation in `pg_catalog`, `information_schema` or a
    `pg_*` schema (`pg_toast`, `pg_temp_N`), and any relation that is,
    or whose schema is, a member of an extension (`pg_depend` with
    `deptype` `'e'`; `pg_stat_statements` and `pg_buffercache` show
    server state), with or without `where`, via `to_regclass` in the
    same read-only transaction (`lookupRelation`, every operator
    written `OPERATOR(pg_catalog.=)`), with the same message as a
    missing table.
  - Filtering the named application table reveals that table's
    contents one predicate at a time; that is by design, and bounded by
    the connection role's grants on the table.
  - Any server error can quote a row value: a failed cast (class 22)
    and a value cast to `tsquery` or `jsonpath` (42601) both do. So
    `countRowsQueryError` returns only the SQLSTATE and a fixed hint
    from `countRowsErrorHints`, never `Message`, `Detail`, `Hint` or
    `Where`; it must not be replaced by `safeToolQueryError`, which
    returns `Message` and `Detail`. `TestCountRows_Database` locks this
    in against the server's real text for a failed cast.
  - Set-returning functions are inert in `WHERE` (PostgreSQL rejects
    them there) only while `ORDER BY` and `GROUP BY` cannot be
    smuggled in.
  - A user-defined overload of an allowed name, or a user-defined
    type, domain, operator or view that reads elsewhere, is not
    detected; that is an accepted limitation.
- `BuildConnectionString` builds the URL with `net/url`, and a name
  with a leading `/` goes in the `dbname` query parameter.
  `ValidateDatabaseName` must still run on every override path: it is
  the first guard against startup-packet injection by an embedded NUL.
  pgx v5.12.0 refuses a NUL too (a raw NUL in `ParseConfig`, `%00` in
  its URI decoder, and any NUL in `StartupMessage.Encode`), but earlier
  releases did not, so the validator must not be dropped on the
  strength of the driver.
- Both URI builders (`Datastore.BuildConnectionString` and the server's
  own `config.DatabaseConfig.BuildConnectionString`) encode query values
  with `connstring.EncodeURIQuery` (`pkg/connstring/uri.go`), because
  libpq and pgx read '+' as a literal plus. `addApplicationName` appends
  to the raw query and must never round-trip it through `url.Values`,
  which would turn '+' into a space in values such as `sslrootcert`.
- Monitored-connection targets are SSRF-sensitive. The REST create and
  update handlers (`validateConnectionTarget` in
  `api/connection_handlers.go`) are the only writers of `host` and
  `hostaddr`; `host` goes through `HostValidator.ValidateHost` and a
  non-empty `hostaddr` through `ValidateHostAddr`, which requires a
  literal IP and then applies the same blocklist, allowlist and
  internal-range checks. Before either list, `ValidateHost` refuses a
  literal, or any address a resolved name returns, that
  `hostvalidation.IsAlwaysBlockedIP` reports (`ErrAlwaysBlockedHost`),
  matching the connect-time floor; an `allowed_hosts` name match is
  still accepted without a lookup. Notification channel create and
  update apply only that floor (`CheckAlwaysBlockedHost`, via
  `refuseAlwaysBlockedTargets`) to supplied `smtp_host`, `webhook_url`
  and `endpoint_url` hosts. An update checks only a `host` or
  `hostaddr` that differs from the stored value (`changedValue`), since
  the server dialog resends the host on every save; the stored target
  meets the connect-time checks instead. The server URL prefers
  `hostaddr` over
  `host`, so skipping either check lets an allowed name front an
  internal address. At connect time `hostvalidation.CheckStoredTarget`
  (in `pkg/`) refuses a stored host carrying `, [ ] / ? @ # %` or
  whitespace and a non-IP hostaddr, in both the server's
  `Datastore.BuildConnectionString` (`ErrUnsafeConnectionTarget`) and
  the collector's `buildMonitoredConnectionParams`. pgx v5.12.0 has no
  `hostaddr` keyword (it would be sent as a startup parameter), so
  `hostvalidation.TakeHostAddr` removes it from the runtime parameters
  and returns a `LookupFunc` giving the address, keeping `host` as the
  TLS server name. The server calls it in `GuardConnConfig`
  (`server/src/internal/database/dial_guard.go`) and the collector in
  `createMonitoredPool` (`collector/src/database/monitored_pool.go`);
  either way the lookup is then wrapped by `GuardedLookup` like any
  resolved address. With a `hostaddr`, `GuardConnConfig` asks the dial
  policy about the address under its own name, not the host name pgx
  looks up, so an `allowed_hosts` name cannot carry a `hostaddr` past
  `CheckDialAddr`'s block-list and internal-range rules.
- The internal-range test is `hostvalidation.IsPrivateIP`
  (`pkg/hostvalidation/hostvalidation.go`), shared by the server's
  `HostValidator` and the alerter's delivery dialer. It ORs the
  `internalNetworks` list with the standard library's `IsUnspecified`,
  `IsLoopback`, `IsPrivate`, link-local and multicast predicates, so a
  range missing from the list is still caught; the list itself also
  holds `::/128` (dialling `::` reaches localhost), the IPv4-embedding
  prefixes `::/96`, `::ffff:0:0:0/96` (SIIT), `64:ff9b::/96`,
  `64:ff9b:1::/48` and `2002::/16`, and `fec0::/10`. Blocking all of
  `64:ff9b::/96` means a deployment on an IPv6-only NAT64 network must
  set `allow_internal_networks` or allow-list the prefix.
- Save-time checks cannot stop DNS rebinding, so every monitored
  connect path re-checks the addresses pgx actually dials, by wrapping
  `pgconn.Config.LookupFunc` with `hostvalidation.GuardedLookup` (pgx
  calls it for every non-socket host, IP literals included). On the
  server the policy is `HostValidator.CheckDialAddr` (the save-time
  rules, judged per address), installed by `Datastore.SetDialPolicy`
  in `initDatastore` and applied by `Datastore.GuardMonitoredConnConfig`
  in `connectMonitoredClient` (`client_manager.go`, via
  `Client.dialGuard`), `api.openQueryPool` and `ListDatabases`. A new
  monitored pool path must apply it too. The datastore's own
  connections are deliberately unguarded. The collector has no policy
  config, so `createMonitoredPool` applies only
  `hostvalidation.CheckAlwaysBlocked` (unspecified, link-local, cloud
  metadata, and IPv6 forms embedding them); private and loopback
  targets pass. `GuardedLookup` applies that same floor before any
  policy, so the server refuses link-local addresses even with
  `allow_internal_networks` on. The floor's IPv6 metadata addresses are
  `fd00:ec2::254` (AWS), `fd00:ec2::23` (AWS EKS Pod Identity Agent)
  and `fd20:ce::254` (GCP, IPv6-only instances); its IPv4 ones are
  `169.254.0.0/16`, `100.100.100.200` (Alibaba) and `168.63.129.16`
  (Azure WireServer, a public address). The embedded forms
  are decoded by `embeddedIPv4` in `pkg/hostvalidation/dial_guard.go`
  (IPv4-compatible, SIIT, the NAT64 well-known `64:ff9b::/96` and
  6to4), and the whole embedded address is judged against the floor; a
  new IPv4-embedding form must be added there, or it bypasses the
  floor. The RFC 8215 local-use prefix `64:ff9b:1::/48` is handled
  separately by `isLocalUseNAT64Metadata`, because the operator chooses
  the sub-prefix length: it reads the IPv4 address at every RFC 6052
  offset (/48: bytes 6,7,9,10; /56: 7,9,10,11; /64: 9-12; /96: 12-15)
  and refuses the address when any reading is in `169.254.0.0/16`,
  `100.100.100.200` or `168.63.129.16` (`metadataIPv4Networks`, which
  must list every IPv4 entry of the floor except `0.0.0.0/8`). It
  deliberately does not refuse `0.0.0.0/8` or private readings, which
  would refuse ordinary servers under a /96 (`64:ff9b:1::c633:6407`);
  the accepted false positive is `x.169.254.y` under the /48 or /56
  layout and `x.y.169.254` under the /48 layout. The whole /48 stays in
  `internalNetworks`, so only the collector, or a policy that permits
  internal addresses
  (`allow_internal_networks`, or a server `allowed_hosts` match), can
  reach the rest of it.
- A failed connect to a monitored server must not show why it failed
  (issue #850). Timing or text that separates a refused port from a
  filtered one lets a user who can save a connection scan ports from
  the server's network. Every server path that connects to a monitored
  server whilst the caller waits goes through
  `database.ConnectMonitored`, or `boundedConnect` plus
  `GetClientForSession`'s hold for `ClientManager` clients. The connect
  runs under `MonitoredConnectTimeout` (10 s), and a failure returns no
  sooner than that, timed from the caller's own request.
  `LoadMonitoredMetadata` applies the same deadline to the metadata
  load. Failures match `database.ErrConnectFailed`; replies use fixed
  text (`database.FailedConnectText`, or the HTTP handlers' "Failed to
  connect to database"), and the cause goes only to the log; this
  includes `tools.BeginReadOnlyTx`, whose `pool.Begin` may dial
  (`beginTxErrorText`), and its `SET TRANSACTION READ ONLY` and
  `SET LOCAL statement_timeout` failures, which log the error and
  reply with fixed text. Check that
  a new monitored-connect path uses the helper, and that its reply text
  does not unwrap or print the error chain. `ClientManager` connects run
  outside `cm.mu`, with one connect shared per key and connection
  string, detached from any caller's cancellation. Holding the lock
  during a connect would let a cache hit's latency show another
  connect's outcome.
- Alerter notification deliveries are guarded at the dial, not before
  it: `notifications/dial_guard.go` builds one
  `hostvalidation.GuardedDialContext` (resolves the host itself and
  dials only permitted IP literals) and uses it as the
  `http.Transport.DialContext` of the client the webhook, Slack,
  Mattermost and Telegram notifiers share, and as the email
  notifier's SMTP dial on both the port-465 and STARTTLS paths. The
  policy is `hostvalidation.CheckNotInternal` (`IsPrivateIP` plus the
  always-blocked set), or `CheckAlwaysBlocked` when the alerter's
  `notifications.allow_internal_networks` is set; the alerter has no
  allow- or block-list, and does not read the server's
  `connection_security`. Refusals are `ErrNoPermittedAddress`, which
  names neither host nor address. The transport's `Proxy` is nil on
  purpose (HTTP_PROXY is ignored), since through a proxy the guard
  would only see the proxy's address; the shared client also never
  follows redirects. A new outbound notification path must dial
  through the same function.
- The server's "send test notification" senders are guarded at the
  dial as well: `api/test_send_guard.go` builds one
  `GuardedDialContext` for the Slack, Mattermost, generic webhook and
  Telegram HTTP client (Proxy nil, redirects refused) and the SMTP
  implicit TLS, STARTTLS and plain dials. The policy is
  `testSendPolicy`: `CheckAlwaysBlocked`, then the server's
  `HostValidator.CheckDialAddr` (`connection_security`), so it can
  differ from the alerter's `notifications.allow_internal_networks`
  and only the server honours allow- and block-lists. Refusals answer
  400 with the pre-check's generic message (Telegram 502), naming
  neither host nor address.
- pgx reads `sslrootcert`, `sslcert` and `sslkey` while it parses a
  connection string (the CA file even under `sslmode=disable`), so
  stored SSL paths are a file-read primitive. The server and the
  collector each confine them to their own
  `connection_security.ssl_cert_dir` (`sslpaths.ValidateSSLFilePaths`
  in `pkg/sslpaths`): absolute, no `..` element, and resolved through
  `EvalSymlinks` (nearest existing ancestor for a missing file) to a
  location inside the directory. Unset refuses every path except
  `sslrootcert=system`. On the server the REST create and update
  handlers check on write, and `Datastore.BuildConnectionString`
  checks again at connect time (`ErrUnsafeSSLPath`). The collector
  (flag `-connection-ssl-cert-dir`; it has no environment layer)
  checks in `buildMonitoredConnectionParams`, logging only the field
  name and returning `ErrInvalidMonitoredConnString`. Both assume the
  directory and its contents are writable only by root or the service
  account: the path is resolved and then opened separately by pgx, so
  a writer there could swap a link in between (no `os.OpenRoot`).
- Every path that builds a connection string for a monitored host must
  set `sslcertmode=disable` unless the connection names both `sslcert`
  and `sslkey` (`connstring.NeedsSSLCertModeDisable`). Otherwise pgx
  completes the pair from `PGSSLCERT`/`PGSSLKEY`, a `PGSERVICE` service
  file or `~/.postgresql/postgresql.{crt,key}` of the service account
  and presents that certificate to a user-chosen host. The two
  builders are `Datastore.BuildConnectionString` and the collector's
  `addMonitoredSSLParams`; a new one must do the same, and
  `monitoredConnStringKeys` must keep `sslcertmode`. A half pair is
  refused (`connstring.CheckClientCertPair`): 400 from the REST create
  and update handlers, judged on the values stored after the update,
  and `ErrIncompleteClientCert` from both builders for older rows.
  `~/.postgresql/root.crt` and `PGSSLROOTCERT` deliberately still
  apply: they only tighten server verification and send nothing. The
  datastore connection is operator-configured and keeps the defaults.
- The same builders must always set `password` (empty when none is
  stored) and `passfile` to `connstring.EmptyPassfile` (`/dev/null`).
  Otherwise pgx fills the password from `PGPASSWORD`, a `PGSERVICE`
  entry or the service account's `~/.pgpass`, which it looks up by
  `host` whilst the dial goes to `hostaddr`, so a user-chosen
  `hostaddr` receives another server's password. The server sends the
  empty password as the `password=` query parameter, because pgx's
  URL parser drops an empty `user:@` password; `monitoredConnStringKeys`
  must keep `passfile`.
- pgx `ParseConfig` errors must never reach a response: they quote the
  connection string with the password redacted only on a best-effort
  basis, and name SSL file paths. `Client.ConnectTo` returns
  `ErrInvalidConnectionString` and the collector's
  `createMonitoredPool` returns `ErrInvalidMonitoredConnString`; both
  log the detail through `describeParseConfigError`, which drops the
  string.
- No connect or dial error for a monitored connection may reach a
  response or a stored column: pgx's text names the address and port
  and tells refused, timeout, TLS, dial-policy and the target's FATAL
  apart, a network-probing oracle for anyone who can save a connection
  (GHSA-gj3p-3mhc-8gr4). The scheduler stores only
  `database.StoredConnectionError` in `connection_error`, including
  when a probe's deadline expires before it connects, and logs the
  error; migration 35 replaced older text there and in the description
  of every `connection` alert, whatever its status, and nulled any
  `ai_analysis` cached from the old text. A connect failure is written
  no sooner than `database.MonitoredLookupTimeout` (5 s, the bound on
  the host name lookup) plus `database.MonitoredConnectTimeout` (10 s,
  the collector's `connect_timeout`) plus `failedConnectMargin` (1 s, the
  setup before pgx dials) after the probe started (the scheduler's
  `scheduleFailedConnect`, on a timer so the probe's slots are freed),
  so polling `connection_error` cannot tell a refusal from a timeout.
  pgx applies `connect_timeout` per resolved address, so the collector
  wraps its lookup in `firstAddressOnly` and dials one address;
  removing that reopens the timing gap for multi-address hosts.
  pgx also looks the name up once per attempt, and `sslmode=prefer`
  (an unset `sslmode`) makes two, so a rotating DNS answer could put
  them on different addresses, each with its own `connect_timeout`;
  the pool's `BeforeConnect` installs `resolveOnce` so every attempt
  of one connect reuses the first answer. Removing it reopens the gap
  for round-robin names. pgx resolves before `connect_timeout` starts,
  so `resolveOnce` wraps `lookupWithin(MonitoredLookupTimeout, ...)`;
  removing that bound lets a slow DNS zone delay a filtered port's
  failure past the floor but not a refused port's.
  `SetConnectionError` must not stamp `updated_at`: `query_datastore`
  returns that column, and the time of each failure tells a refusal
  from a timeout. On the server, the issue #850 rule above covers the
  connect itself; a pool can re-dial on any query, so `safeQueryError`,
  `safeToolQueryError` (also used for `BeginReadOnlyTx`'s `Begin`) and
  `ExecuteResourceQuery` replace any error that
  `database.IsConnectFailure` matches (a `*pgconn.ConnectError`, which
  is checked before the deadline branch so a timed-out dial is not
  reported as a query timeout, or a FATAL or PANIC, or SQLSTATE class
  08, 28 or 3D) with generic text; resources reply with
  `database.FailedConnectText` and match `database.ErrConnectFailed`.
  The API's `openQueryPool` and `Datastore.ListDatabases` also return
  `ErrInvalidConnectionString`. No error may format a raw connection
  string: `Client.LoadMetadataFor` returns a fixed "connection not
  found", and anything shown or logged goes through `SanitizeConnStr`,
  which masks the userinfo password and any `password` or
  `sslpassword` parameter in URI or keyword/value form.
- Monitored-database credentials are encrypted at rest with a
  server-side secret and only decrypted in the collector when a pool
  is opened.
- Monitored pools built by `database.Client.ConnectTo` reset session
  state with `DISCARD ALL` in `AfterRelease` (#709); any new
  long-lived pool on a monitored database must set the same hook.
  The pools are keyed by token and connection, and `DISCARD ALL` does
  not close dblink or postgres_fdw connections nor undo `LOAD` or
  extension backend state, so those can pass between calls by the
  same token on the same connection for up to the pool's one-hour
  `MaxConnLifetime` (see `../golang-expert/pool-session-reset.md`).
- Clearing an alert is a security-relevant decision, because a false
  resolution hides a live problem: the `clearWhenAbsent` flag on each
  `metricRegistry` entry in
  `alerter/src/internal/database/metric_registry.go` decides whether a
  metric that returns no row may clear its alert, and its default must
  stay `false` (a metric the registry does not know clears nothing).
  Clearing on absence is additionally gated on probe freshness: the
  entry's `probeName` must be reporting for the alert's connection, per
  `GetProbeStalenessByConnection`, before `resolveAbsentMetric` clears,
  so a stopped collector, a stalled probe or a disabled one leaves the
  alert active (issue #407).
- Visibility is per user: connections are scoped to their owner or to
  groups the user belongs to, except that a shared connection no
  connection-specific grant restricts is visible, and open at
  `read_write`, to every user, subject to token scope (#592).
  Connection endpoints mostly do not hide
  existence: a caller without access to a connection gets 403, and
  several of them echo the requested connection ID in the message (see
  `handleTopQueries` and its neighbours in
  `internal/api/perf_summary_handlers.go`, and `getConnection` in
  `internal/api/connection_handlers.go`). The exceptions answer 404 for
  a record the caller cannot see, as for one that does not exist:
  clusters and cluster groups whose members the caller cannot see
  (the cluster-group update and delete handlers check visibility
  before ownership, so an unseen group never draws the ownership 403,
  issue #649; their token-scope 403 runs before the lookup, so it does
  not depend on whether the group exists; all four `/cluster-groups/{id}`
  handlers load visibility before the lookup, so a missing and a hidden
  group run the same queries; a group with no members is visible for
  update to its owner and `manage_connections` holders, and for get,
  list and delete only to callers who see every connection), another
  user's conversation on every
  `/api/v1/conversations/{id}` method, the
  target cluster of `PUT /api/v1/connections/{id}/cluster` (a missing
  cluster id answers 404 too, not 500 from the foreign key),
  blackouts and blackout schedules outside a token's connection scope,
  probe configs: `GET /api/v1/probe-configs?connection_id=N`,
  `GET /api/v1/probe-configs/{id}` and `PUT /api/v1/probe-configs/{id}`
  answer 404 for a server, cluster or group config the caller cannot
  see, PUT before the token scope or the body is checked (#647), and
  `PUT` and `DELETE /api/v1/connections/{id}` for every caller,
  `manage_connections` holders included (#677, #710; the permission
  lets a caller change a connection it can see without owning it, not
  reach one it cannot see).
  Judge an enumeration concern against the convention of the endpoint
  in question rather than assuming either model throughout.
- The MCP tools that go through `resolveAccessibleConnection` in
  `server/src/internal/tools/connection_access.go` (`get_alert_history`,
  `get_blackouts`, `get_metric_baselines` and `get_timeline_events`) do
  hide existence: a missing ID, a forbidden ID and a failed access check
  get the same "connection not found or not accessible" response, and
  the suggestions list only `VisibleConnectionIDs` (issue #571).
- An API token's connection scope is a third constraint, intersected
  with both of the above. `CanAccessConnection` and
  `VisibleConnectionIDs` in `server/src/internal/auth/access.go` apply
  it on every path, ownership and sharing included, and it can only
  lower an access level, never raise one.
- `IsConnectionInTokenScope` treats a token with no scope rows as
  unrestricted, so an unscoped token inherits its owner's access in
  full.
- Token scope constrains a superuser too, since issues `#471` and
  `#482`. Each check intersects the owner's superuser rights with the
  acting token's scope for the surface being reached, and a superuser
  holds everything, so the intersection is the scope itself: a token
  scoped to one admin permission, one connection or one tool may use
  exactly that, with no group grant on the owning account, and nothing
  else. A scope kind the token leaves empty, or scopes with the
  wildcard, is unrestricted on that surface, and a narrowed scope of
  one kind never narrows another.
- Creating a cluster (`POST /api/v1/clusters`,
  `POST /api/v1/cluster-groups/{id}/clusters`), and changing a
  cluster's definition or relationships, need every connection in the
  token's scope; adding a server to or removing one from a cluster, or
  moving it between clusters, needs that connection at `read_write`.
  The cluster-group create, update and delete routes, and connection
  create, update and delete, accept API tokens acting as their owner
  (since #668 `getUserInfoCompat` reads the identity the auth wrapper
  put in the context, never the bearer directly); the cluster-group
  routes and connection create need every connection in the token's
  scope.
- A connection marked for deletion (`connections.deleted_at`, #669) is
  as inaccessible as a missing one, to a superuser too
  (`CanAccessConnection` asks the sharing lookup even on the superuser
  path), and every `query_datastore` source drops its rows for every
  caller until the background purge removes them.
- Grants made with an API token are bounded by the token's effective
  access, its owner's privileges narrowed by its scope, per connection
  and level, MCP item and admin permission (ruling of 06-10-2026;
  `tokenCeiling` in `internal/auth/token_ceiling.go`, checks in
  `internal/auth/grant_scope.go`, handler helpers in
  `internal/api/rbac_grant_scope.go`). An unscoped token owned by a
  non-superuser is bounded by its owner. read can grant only read; a
  revoke needs read (hidden and missing connections refused
  identically) and read_write when it removes a connection's last
  group grant, decided inside the revoke's (or group delete's) own
  store transaction from a precomputed `LiftGuard`, so a concurrent
  revoke cannot race past it (`ErrRevokeLiftsRestriction`); group delete and member removal need read on every
  connection the group confers; an admin grant needs the permission
  and every connection at read_write, and a permission in
  `reachEverythingAdminPermissions` needs every MCP item and admin
  permission too; making a superuser, minting a token for one and
  changing a group the OIDC `group_map` names need a superuser's token
  unrestricted in every kind; membership add, password set, re-enable,
  user delete and token creation need the principal's whole reach
  within the ceiling; scope set and clear (self included) may grant
  only within it. Accepted trade-off, by ruling, so do not report it:
  a read-level token with `manage_permissions` can revoke another
  group's read_write. Known gaps, which do not widen anyone's reach:
  revoking a group's MCP privileges or admin permissions, editing or
  disabling a user, and deleting a token are not ceiling-gated. Token
  deletion stays open to any holder of `manage_token_scopes` (bar the
  superuser-owned rule below), deliberately, since revoking narrows.
- `manage_token_scopes` is not a route to another user's access
  (#522). A caller who is not a superuser (`RBACChecker.IsSuperuser`)
  may create a token only for the user it acts as, and may widen or
  clear only that user's tokens; to any other token it may only narrow
  the scope (every kind a subset of the stored one) or delete it. The
  handler checks the owner name first (`requireOwnTokenOwner`, 403
  `refuseTokenForOtherOwner`), and the store re-checks inside the write
  transaction: `TokenOwnerGuard` (`AnyTokenOwner()` for a superuser and
  the CLI, `TokensOwnedBy(userID)` otherwise; the zero value owns
  nothing) is passed to `ActorStore.CreateTokenFor`, which compares the
  owner id the insert reads, and to `SetTokenScope` / `ClearTokenScope`,
  whose `guardTokenOwnerTx` refuses a widening or clear of a token the
  guard does not own; both return `ErrTokenNotOwned`. Scope writes
  validate MCP names against the registered set first
  (`requireKnownMCPPrivileges`, 400). The ceiling (#528) still bounds
  token callers, siblings included, and its judgement is pinned to the
  write: the handler passes the `TokenScopeSnapshot` it judged, and
  `guardJudgedTokenScopeTx` refuses with `ErrTokenScopeChanged` (409)
  if the stored rows differ in the write's transaction. The owner's
  reach a clear is judged against is still read outside it. The
  single-kind setters (`SetTokenConnectionScope`, `SetTokenMCPScope`,
  `SetTokenMCPScopeByNames`, `SetTokenAdminScope`) and
  `ActorStore.CreateToken` apply neither guard and are CLI-only; a
  handler calling one is a finding.
- A token owned by a superuser is bounded by its scope alone, so
  minting one, setting or clearing its scope, and deleting it, needs a
  superuser (session, or a superuser's token with an unrestricted admin
  scope, as `requireSuperuser` checks only that kind), as `updateUser`
  does for a superuser target. The owner is read inside the store's
  write transaction, not by the handler (#607):
  `guardSuperuserOwnedTokenTx` in `auth/token_superuser_owner.go` (and
  the owner lookup in `createToken`) refuses with
  `ErrSuperuserTargetForbidden`, and the handlers pass the caller's
  authority as `superuserOwnerAllowed` (`api/rbac_token_handlers.go`),
  which also exempts a token acting on itself. In the ceiling, a
  non-superuser caller holding everything may narrow such a token but
  never widen or clear it.
- A token with no rows in a scope kind is unrestricted in it, so every
  token scope read in the store returns `auth.ErrTokenNotFound` for a
  token that no longer exists (`requireTokenLocked` in
  `auth/token_scope.go`), and every check denies on that error. A token
  that deletes itself mid-request, after the handler's permission check,
  is therefore refused by the later checks rather than read as
  unrestricted (6 October review on PR #528).
- `RegisterMCPPrivilege` refuses `*`; the MCP wildcard is
  `privilege_identifier_id` 0 only, on group and token paths alike, and
  a non-zero row named `*` (left by an older release) confers nothing.
- A connection scope may not combine connection 0 (all connections)
  with any other entry, nor name a connection twice
  (`ValidateScopedConnections`, store, HTTP and CLI alike); legacy rows
  that mix them are read with the specific entry taking precedence
  everywhere, and the ceiling takes the lowest level of any entry.
  Admin scope names must be known permissions or `*`.
- The store refuses to demote, disable or delete the last enabled
  superuser (`ErrLastSuperuser`, 409 over HTTP, counted inside the
  change's transaction), for sessions, tokens and the CLI alike.
  The lockout disable in `disableForLockout` and the federated login's
  `is_superuser` sync in `federation.go` bypass the guard by ruling on
  #595, and each logs a warning when it leaves no enabled superuser; do
  not report the bypass as a finding.
  `query_datastore` no longer runs SQL (#566): it builds each query
  from the source catalog in `internal/tools/datastore_catalog.go`,
  limited to the caller's visible connections and to columns that
  carry no credentials; review any new catalog entry's scope and
  columns. Metric column names are matched by substring against
  `secretColumnFragments` (passwords, tokens, connection strings, SSL
  files). A credential can also sit inside a value (pg_settings'
  `primary_conninfo` or `archive_command`, pg_hba_file_rules'
  `ldapbindpasswd=` and `radiussecrets=` options), which no column-name
  check catches, so `ProbeRedactions` masks such values, chosen by
  setting or option name against the broader `secretNamePatterns`, in
  the inner subquery, where the caller's filters cannot see the real
  value (this holds for those settings columns, not for statement text
  the `RedactedText` patterns miss; see below). Free-text columns (`pg_stat_activity.query`,
  `pg_stat_statements.query`, Spock exception and resolution
  statements and row images and, in `query_datastore` only,
  `connections.connection_error`, `alerts.description` and
  `alerts.ai_analysis`) pass through `RedactedText`. Statement text
  (`metrics.RawStatementColumns`: the `query` columns and Spock
  `ddl_statement`/`error_message`) is then masked again in Go on every
  route, `query_datastore` included (#724), by
  `metrics.RedactStatementText` (`sqlredact.RedactQuery`, then
  `redact.Text`) over the text as stored, selected beside the masked
  column under `RawStatementAlias`; lexing the `RedactedText` output
  instead lets a quote the patterns moved return the secret (#670).
  In `query_datastore`, `redactDatastoreStatements` fails closed: it
  masks every result column with a stored-text alias beside it, and
  replaces whole any statement output (`statementOutput`, including
  `min_`/`max_` forms) that has none. Filters, `order_by` and
  `group_by` on statement columns still see only the `RedactedText`
  output, so the Go pass does not protect them, and a `like` or
  range filter is an oracle for a secret the patterns miss, one
  character at a time; the user accepted this risk on 2026-10-21
  (PR #730), so do not re-raise it as a new finding. The
  `query_text` filter of `GET /api/v1/metrics/top-queries` (#757)
  matches the `RedactedText` output in the same way, but its exposure
  is wider than #730 accepted: `query_datastore` needs a non-public MCP
  privilege, whereas top-queries needs only read access to the
  connection. The window is rows stored before #643 that the collector
  migration has not rewritten. This wider exposure is NOT yet accepted;
  it awaits explicit confirmation from the project owner, so raise it
  until this line records that decision.
  `RedactedText` is
  `left(value, 65536)` under a chain of `regexp_replace` calls built from
  `textRedactions` (URI userinfo, JSON keys, ALTER SYSTEM SET of a
  `pgsettings.CredentialSettings` entry, quoted name and value as in `set_config`,
  name=value, and name followed by a string constant, with secret names
  derived from `textSecretNamePatterns`, the column fragments plus API
  and access key names, without `key$`/`pass$`/`salt`, which over-mask
  identifiers). A value nested in another literal
  (`CONNECTION 'password=''x'''`) is matched by `sqlNestedQuoted`, and
  one in an escape string (`E'password=\'x\''`) by
  `sqlBackslashQuoted`. Row images are masked as JSON text, where every
  backslash is doubled and a line break is `\n`, so each escape
  backslash (`escapeBackslash`) may be doubled and `blank` accepts
  `\n`; `TestTextInJSON` and `TestRedactedTextIntegration` run every
  case in that form and require the secret to be gone even for JSON
  inputs. White space is the ASCII class `ws`, never `[[:space:]]`, so
  the engines agree. A name may be followed by white space and at most
  two comments (`sep`, not nested): a block comment must be closed and
  is bounded to 32 body units, so a run of `/*` cannot make each match
  scan to the end of the text (for `Text` and `RedactedText` the 64 Ki
  cap bounds the rest; about 1 s worst case in PostgreSQL, under the
  tools' 10 s `statement_timeout`). `TextUncut` and `SettledUncut` have
  no cap: their time is linear in the input, about 2.5 s per MiB per
  pass for the worst `AdversarialInputs` (fifteen times that under
  `-race`), and `MaskStoredText` replaces stored text over
  `MaxRewriteLength` (1 MiB) whole instead of masking it;
  `TestUncutAdversarial` runs them at 4 MiB, or 64 KiB under `-race`.
  An unquoted value after `=` is masked whatever it starts with (`--x`,
  `/*x*/x`); comments after `=` are allowed only before a quoted value.
  `PASSWORD` may be followed by `sep` or nothing, and may start a
  quoted string (`'PASSWORD ''x'''` in a concatenated EXECUTE) when a
  separator follows it; an unquoted `$n` value is kept only when white
  space, a comma, a bracket, a semicolon, a double quote or a
  backslash ends it.
  `pg_hba_file_rules.error` is masked whole (`WholeColumns`,
  `MaskWhole`), since PostgreSQL quotes an unparsable option there, and
  `nonCredentialSettings` exempts `password_encryption` and similar
  from the pg_settings mask. Each pattern accepts every SQL
  string constant form (quoted with either escape style, E'', U&'',
  dollar-quoted, truncated), keeps only capture group 1, and is applied
  through E'' literals so `standard_conforming_strings` cannot change
  it; add every bypass input to `redacttest.Cases`, which run in both
  Go (`pkg/redact`) and PostgreSQL (`internal/metrics/redaction_test.go`),
  and keep `redacttest.AdversarialInputs` fast in both. A dollar-quoted value that
  itself contains a `$name$` tag leaks its tail, since the patterns
  cannot use back-references. Row images retyped to text keep their
  stored type for entity-key selection (`StoredType`). The masking is best effort:
  query text and row images can still carry sensitive data or a
  password in an unrecognised form, and read access to a connection
  grants that visibility, as the user guide states.
  The free-text patterns themselves live in `pkg/redact` (with the
  shared test inputs in `pkg/redact/redacttest`), so the alerter masks
  `connections.connection_error` with `redact.Text` before it becomes an
  alert description, notification or LLM prompt (#679). After the
  evaluation loop, each pass also rewrites every other open (active or
  acknowledged) connection alert holding maskable text, blackouts
  included; it skips the alerts the loop raised or compared, and masks
  with `redact.MaskStoredText` (`SettledUncut`, or the whole value
  replaced over 1 MiB), which reapplies the patterns until the text
  stops changing, for at most three passes, and logs an alert whose
  text would still change on a fourth, because `Text` is not
  idempotent (a second pass can take the quote after a masked value
  into the next value; `TestSettledUncut` pins the cases) and the two
  stages would otherwise rewrite the same alert on every pass. Collector
  migration 27 masks the stored descriptions of all connection alerts
  once, with `MaskStoredText` too. Unlike `Text`, `TextUncut` and
  `SettledUncut` do not cut the value to `MaxTextLength` (Go's engine is
  linear), so a rewrite in place never loses the end of a long
  description; use them, never `Text`, for any in-place rewrite. The server masks `alerts.description`
  and `alerts.ai_analysis` with `RedactedText` in `GET /api/v1/alerts`,
  and the description in the timeline fired and cleared summaries
  (`get_alert_history` reads the description but does not return it).
  `alerts.anomaly_details` is returned unmasked on both routes, and
  since #626 it can hold LLM text under `tier3_reasoning`, written once
  by `GET /api/v1/alerts/reasoning` from stored alert fields (no
  statement text) after control and format characters are stripped;
  this was accepted as the same exposure as `tier3_result`.
  The SQL rules live in `internal/metrics/redaction.go` and apply on every
  route returning credential-bearing metrics: `query_datastore`,
  `GET /api/v1/metrics/latest` (#670) and the latest-rows mode of
  `GET /api/v1/metrics/query` (through `ReturnableColumns` and
  `MaskedProbeColumn`, which uses `RedactedSetting`), the statement text of
  `GET /api/v1/metrics/top-queries` (`RedactStatementText`), and the old and
  new values of configuration-change events on
  `GET /api/v1/timeline/events` (`RedactedSetting`, which returns a
  connection string setting such as `primary_conninfo` as stored when
  `RedactedText` leaves it unchanged, as it leaves one the collector
  redacted, and whole as `********` otherwise, never partly rewritten,
  returns a shell-command setting such as `archive_command` as stored
  only when it matches `redactedShellCommandPattern` (already in
  `pgsettings.RedactShellCommand`'s output form) and masks it whole otherwise
  (#911), and masks the whole of any other credential setting;
  `query_datastore` keeps `MaskedSetting`, which masks all of them whole;
  changes are detected on the raw values, and `get_timeline_events`
  lists no details). The latest routes and the timeline then run a Go
  `pgsettings.RedactValue` pass (`metrics.RedactProbeRows`,
  `redactTimelineEvents`) over what the SQL returned, so that pass sees
  the string SQL already rewrote: a partial SQL rewrite that takes a
  quote moves libpq's quote boundaries and can hide a password from it,
  which is why `RedactedSetting` is all or nothing for connection
  strings. For the same reason the latest routes refuse `order_by` on a
  setting value column (`SortableColumn`: `setting`, `reset_val`,
  `boot_val`), since the sort runs before the Go pass.
  `datastore_masking_routes_test.go` runs the masked probes through all
  of them, so add a new route there. `TestCredentialTableReadersAreReviewed`
  in `internal/metrics/source_guard_test.go` checks each SQL string
  literal: one naming `pg_settings`, `pg_hba_file_rules`,
  `pg_stat_activity`, `pg_stat_statements`, `spock_exception_log`,
  `spock_resolutions` or `pg_stat_replication` fails unless the
  function (or package-level constant) holding it calls a masking
  helper or is a reviewed allow-list entry, and one naming a probe
  table chosen at run time (`metrics.%s`, `"metrics." + ...`) fails
  unless its function calls `ReturnableColumns` or `MaskedProbeColumn`
  or is reviewed. A function that masks one value and returns another
  raw still passes, so review what each helper-using function returns.
  The guard scans only `internal/metrics`, so it misses the registry SQL
  in `pkg/anomaly/metrics.go` that `/metrics/anomaly-comparison` splices
  in (`comparisonSeriesQuery`); several of those queries read
  `pg_stat_activity` and `pg_stat_statements`, so check by hand that each
  still projects only the numeric `value` and `collected_at` (plus the
  `connection_id` and `database_name` keys).
  Scope predicates must be applied before any caller predicate can be
  evaluated: the builder puts the scope and time
  window in an inner `OFFSET 0` subquery the planner cannot merge, and
  the caller's filters outside it, because a caller expression that
  errors on some values (a LIKE pattern ending in an escape, a bad
  cast) is otherwise an oracle for hidden rows. Errors from a running
  datastore statement reach the caller only as a general message (the
  detail is logged). `explain` is refused unless the visible set is
  All (`checkDatastoreExplain`), because planner row estimates are
  computed over the whole table and count hidden connections' rows.
  `describe_datastore` is admitted by a
  `query_datastore` grant or token scope (`rbacCompanionTools` in
  `internal/tools/context_aware_provider.go`), one way only.
  A `read` connection entry
  allows acknowledging, unacknowledging and saving an analysis of an
  alert, and managing blackouts and blackout schedules on that server;
  the user ruled this intended, so do not report it as a finding.
- Probe names are an allowlist, because all of the masking above is
  keyed by a probe's exact name (`ProbeRedactions`, `ProbeColumnMask`,
  `RedactProbeRows`, `MaskedProbeColumn`, `RawStatementColumns`). A
  relation holding a probe's rows under another name would be served
  in clear: a collector weekly partition (`pg_stat_activity_20261102`,
  information_schema reports it as a BASE TABLE), a detached partition,
  a table created under another name, or a view such as `CREATE VIEW
  metrics.activity_report AS SELECT * FROM metrics.pg_stat_activity`.
  Every route that resolves a caller's probe or source name must
  therefore decide through `metrics.LookupProbeRelation` or
  `metrics.ListProbeRelations` (`internal/metrics/probe_relations.go`):
  `ProbeExists` (describe_probe, query_metrics, `/api/v1/metrics/latest`,
  `/api/v1/metrics/query`, `QueryTimeSeries`, `QueryLatestRows`), the
  datastore catalog behind query_datastore and describe_datastore, and
  list_probes. They admit only a `metrics.IsKnownProbe` name, refusing
  any other before a query, and then a catalog row with relkind `r`,
  `p` or `v`, `NOT relispartition` and SELECT privilege
  (`has_table_privilege`). Before PR #790 `ProbeExists` admitted any BASE TABLE in
  `metrics`, partitions included, on the four `ProbeExists` routes; the
  datastore catalog and list_probes already excluded partitions. Report
  a new route that reads a caller-named metrics relation without these
  functions, or a new catalog filter written by hand.
  `TestMaskedProbesOnEveryRouteIntegration`
  (`internal/tools/datastore_masking_routes_test.go`) partitions each
  masked probe by week and checks all seven routes refuse the partition
  (found through `pg_inherits`), the same partition once detached, and
  a renamed view.
  The connection purge applies the same allowlist to views: it deletes
  only through a `metrics` view named for a known probe
  (`purgeableViews` in `internal/database/connection_purge.go`), skips
  any other with a once-per-view WARN, and still removes the row.
- A user must never manage a blackout that covers a server they cannot
  see (#732). Every create, update, stop and delete of a blackout or
  blackout schedule goes through `requireBlackoutTargetWritable`
  (`internal/api/blackout_write_visibility.go`): a missing target, or
  one the caller cannot see at all, answers 404 as though missing
  (a missing target on create or schedule update maps the foreign key
  violation to 404, never 500); a target the caller sees but may not
  change answers the audited missing-permission 403. That covers a
  cluster or group with a hidden member and every estate-scope blackout
  or schedule for a caller who cannot see every connection, since
  estate rows are visible to everyone. A server-scope row has a
  non-NULL `connection_id` (migration 30); one written before that is
  read as estate, as the alerter reads it. The member check holds at
  write time only, so a connection added later to a cluster or group
  is silenced by a blackout or schedule already on it, and there is no
  transaction between the check and the write; both are accepted, so
  do not report them as findings. For an estate target the member
  check compares the visible set, resolved first, with every live
  connection, listed second (`GetAllConnectionIDs`), so a user granted
  every connection by ID passes and a connection added between the two
  reads is refused; a superuser or `*` grant (`a.all`) skips the list.
- `CanAccessConnection` admits a connection's owner at `read_write`
  even when a group restricts the connection (`connectionAccessRule` in
  `internal/auth/access.go`), and `updateConnection` and
  `deleteConnection` admit the owner likewise, so every reach
  computation must count owned connections, restricted or not.
- Only a grant naming a connection restricts it; an all-connections
  grant restricts nothing (#592). `RestrictedConnectionIDs` and
  `IsConnectionAssignedToAnyGroup` (`internal/auth/privileges.go`) are
  the single definition of a restricted connection, shared by access,
  visibility and #528's token ceiling and reach code; never re-derive
  it elsewhere.
- The cluster-group update and delete handlers admit a group's owner
  as the connection handlers admit a connection's owner, so a user's
  reach also counts every member connection of each cluster group
  their username owns (`ownedClusterGroupsCovered` in
  `internal/auth/token_ceiling.go`), failing closed when the groups
  cannot be listed.
- The denial-audit coalescing key (`denialKey` in
  `internal/auth/audit_denials.go`) must never contain a value the
  caller chooses without limit, such as the request path, a resource
  id or a non-standard HTTP method, or a client mints a fresh key, and
  so a fresh audit row, per request. Such values belong in the row's
  bounded `targets` list instead. The failure-audit key (`failureKey`
  in `internal/auth/audit_failures.go`, which coalesces failed changes
  by authenticated callers) and `denialKey` both bound the client
  address through `capAuditIP` (`maxAuditIPLen`, 64 bytes, cut on a
  UTF-8 boundary); never copy `Actor.IP` into a key without it.
- Every REST 403 for a missing admin permission is audited (since
  `#648`): `requireAdminPermission` in `internal/api/helpers.go`
  records through the handler's `denialAuditor`, and the cluster and
  connection handlers refuse through `h.denialRecorder.refuse`. A new
  permission 403 written with a bare `RespondError` is an audit gap.
  Recording needs an auth store: without one the server wires no
  recorder and `RBACHandler.recordDenial` writes nothing, though the
  request is still refused. Connection-access 403s are audited too
  (since `#675`), through `refuseConnection` and `refuseTarget` in
  `internal/api/access_denial_targets.go`, which attach the action and
  target (`connections/<id>`, `alerts/<id>`) to the request; refusing
  to act on a system alert records the `manage_alert_rules` reason
  (`alertRefusalReason`). The one refusal deliberately left unaudited
  is the MCP `store_memory` tool's `store_system_memory` refusal in
  `internal/tools/store_memory.go`, which is an MCP tool error rather
  than a REST 403.
- A blanket superuser gate is the exception, because it names nothing
  to intersect against: `RBACChecker.IsSuperuser` returns false for a
  token whose admin scope has been narrowed, which is what
  `requireSuperuser` in `internal/api/rbac_handlers.go` uses. The MCP
  listing filters are not blanket gates: since `#482` they name each
  item and go through `CanAccessMCPItem`, so a scoped superuser token
  is listed exactly the items it may call. So
  `GetEffectivePrivileges` reporting `IsSuperuser: false` alongside a
  populated `AdminPermissions` map is correct and deliberate, not a
  contradiction: the token may exercise the permissions it names, but
  cannot pass a gate that would hand it every permission at once.
  `tools/list` on `/mcp/v1` and `/api/v1/mcp/tools` both use
  `ListForContext`, as do `resources/list` and
  `read_resource(list=true)`. `prompts/list` is unfiltered because
  `prompts/get` has no privilege check; no prompts are registered.
- Everything on these paths fails closed: an unreadable scope denies
  (and withdraws `IsSuperuser` in the report), and an API-token
  context carrying no token id denies. Session callers carry no token
  and are unaffected throughout.
- `http.auth.local.enabled` is enforced in exactly one place:
  `handleLogin` in `api/auth_handlers.go`, which refuses before the body
  is parsed when the flag is false. `AuthStore.AuthenticateUser`
  deliberately knows nothing about the flag, keeping its single meaning
  of "does this password verify"; `handleLogin` is its only caller
  outside the store, which is what makes one enforcement point
  sufficient. The refusal answers with the same body, status and headers
  as a wrong password, so it discloses nothing further about a
  credential, but it is not indistinguishable from one and does not need
  to be: the flag itself is public, reported as `local_enabled` by the
  capabilities endpoint.
- Only a local account may have a password written to it, enforced by
  `writePasswordHashLocked` in `server/src/internal/auth/store.go`, the
  single path through which `UpdateUser` and `UpdateUserAtomic` write a
  hash. The rule is a condition on the `UPDATE` itself
  (`AND auth_source = 'local'`) followed by a `RowsAffected` check, not
  a check made beforehand, so the CLI linking the account in another
  process during the bcrypt computation cannot slip a hash onto a
  federated account; when no row matches, the store looks up
  `auth_source` only then to tell a missing user (no error) from a
  refused write. Without it a hash written onto a federated account
  lies dormant until `UnlinkFederatedIdentity` with `-restore-password`
  returns `auth_source` to local and makes it live. The refusal is the
  only copy of the rule: it is an `*auth.InvalidInputError`, so
  `updateUser` in `api/rbac_user_handlers.go` answers it with a 400
  naming the reason, and because that endpoint applies the password,
  enabled and superuser changes in one transaction, the refusal rolls
  back the others too (#485).
- Most `http.auth` settings are read once at start-up and need a
  restart: `local.enabled`, `max_failed_attempts_before_lockout` and the
  OIDC settings baked into the provider (issuer, client credentials,
  redirect URL, scopes, claim names, and switching `enabled` on when the
  server started with it off). The OIDC login policy is the exception
  (#484): `OIDCHandler` and the capabilities endpoint read
  `provision_users`, `allowed_email_domains`, `superuser_group`,
  `group_map`, `button_label` and `enabled: false` through
  `HandlerDependencies.LiveConfig` (wired to `ReloadableConfig.Get`) on
  every request, so SIGHUP applies them. `logOIDCChanges` in
  `config/reload.go` says which is which, comparing the provider
  settings with `rc.startup`, and `oidcAccessWarnings` warns on each
  widening change (provisioning on, a domain added or the list emptied,
  `superuser_group` set or retargeted, a new `group_map` mapping);
  `logOIDCChanges` itself warns when `enabled` is switched back on.
  `allow_api_tokens` (#742) is live too: `SetupHandlers` registers
  `AuthStore.SetFederatedAPITokenPolicy` reading `LiveConfig`, and
  `oidcAccessWarnings` warns when it is switched on. The CLI reads it
  from the configuration file only (`loadCLITokenPolicy`).
- Federated sessions (#742, `auth/federated_session.go`) expire with
  the ID token; `ValidateSessionToken` hands an expired one to
  `OIDCHandler.RefreshFederatedSession` (`api/oidc_refresh.go`),
  single-flighted per session by `federatedSession.mu`, which checks
  the account, redeems the in-memory refresh token, re-checks subject
  and email domain when the refresh returns an ID token (a refresh
  without one skips them, as `applyRefreshedIdentity` runs only on
  `tokens.Identity != nil`), and reconciles groups only when the refreshed ID
  token carries the groups claim (`Identity.GroupsClaimPresent`; an
  absent claim or no ID token keeps memberships and the superuser
  flag). Because of that, every federated session also has an absolute
  lifetime: `federatedSession.deadline` is set at login to
  `DefaultSessionExpiry` on, refreshes are capped at it, and
  `unrefreshableReason` and the sweeper end a session past it, so a
  group removal reaches the user at the next login at the latest; a
  change that lets a refresh run past the deadline reopens that hole.
  Any refresh failure ends the session (fail-closed, deliberately,
  including a provider outage). The refresh token must never
  reach disk, logs or errors. Whilst `allow_api_tokens` is off,
  `createToken` and `validateToken` (`auth/federated_tokens.go`) refuse
  tokens whose OWNER is federated, whoever the caller is; the use
  refusal is audited as a coalesced `token.use` denial.
  `http.auth.oidc.auth_params` (operator-supplied authorisation request
  parameters, read per login so a reload applies them) is validated in
  `config/oidc_auth_params.go`, which refuses the reserved names
  (state, nonce, PKCE, redirect_uri, client_id, response_type, scope,
  response_mode, request, request_uri) case-insensitively;
  `oidc.Provider.AuthCodeURL` drops any reserved name again, and
  appends the server's own nonce and PKCE options after the extras.
  Removing a group from `group_map` revokes nothing because only mapped
  Workbench groups are reconciled; clearing `superuser_group` revokes
  nothing because `ReconcileFederatedGroups` leaves `is_superuser`
  alone when no superuser group is configured. Separately,
  `checkALoginMethodSurvives` refuses a reload that switches OIDC off
  when local login was off at start-up.
- A federated account is matched on the pair `(issuer, subject)` and
  NEVER on username. `ExternalSubjectKey` in `auth/federation.go`
  builds the key and `ResolveFederatedUser` looks the account up by it
  alone, so an identity provider that reissues a username cannot hand
  one person another person's account. Any change that reintroduces a
  username lookup on the login path is a privilege-escalation bug, and
  this is the single most important invariant in the federated surface.
- `pkg/crypto`'s `EncryptGCM` and `DecryptGCM` accept any key length
  `aes.NewCipher` will take (16, 24 or 32 bytes), despite doc comments
  promising AES-256 and exactly 32 bytes. A short key therefore
  downgrades the cipher silently rather than failing, so every caller
  must check the length itself; `internal/oidc/state.go` does, in
  `SealState` and `OpenState`, against its own `keySize` constant.

- A notification channel's URL is itself a credential (Slack and
  Mattermost incoming webhooks, a Telegram bot token, a generic webhook
  endpoint holding a token in its path, query string or userinfo), so
  no error in a sender wraps with `%w` anything `net/http` or `net/url`
  produced, and every piece of borrowed text goes through
  `sanitizeEcho` first. `(*url.Error).Error` renders the *raw input
  string* rather than a parsed URL and masks no password, so a parse
  failure is never echoed at all, sanitised or otherwise. `sanitize.go`
  is duplicated between `alerter/src/internal/notifications` and
  `server/src/internal/api` and the two copies must stay byte-identical
  below the copyright header; check with
  `diff <(tail -n +11 <a>) <(tail -n +11 <b>)`.
- Chat memories (`internal/memory`, the `/api/v1/memories` routes in
  `api/memory_handlers.go` and the MCP memory tools): a system-scoped
  memory is visible to every user, so answering 403 for one leaks
  nothing, whilst another user's memory answers 404 exactly as a
  missing one does and runs no write. Every pin, unpin or delete of a
  system memory, through REST or MCP, needs `store_system_memory`,
  because a pinned system memory is injected into every user's
  assistant context. A system memory carries its creator's username,
  so a store method matching on username alone would let the creator
  bypass the permission: `Store.Delete` and `Store.UpdatePinned` match
  `scope = 'user'` rows only, and system rows are changed only through
  `DeleteByID` and `UpdateSystemPinned` after the permission check
  (issue #704).
- Under `use_coldfront_for_metrics` the collector writes metrics
  through `workbench_coldfront.insert_rows(table, jsonb)`, because
  ColdFront caps a cold-tier INSERT at 99 bound parameters (issue
  #755). The function renders monitored-server values into a literal
  multi-row INSERT and EXECUTEs it, so its quoting is the injection
  boundary: identifiers with `%I`, values through
  `workbench_coldfront.literal` (quotes doubled) and cast to the
  column's catalog type, arrays as `ARRAY[...]` built from the typed
  elements, and only views registered in `coldfront.tiered_views`
  under `metrics` accepted. The functions live in a schema the
  collector's role must own (startup refuses a schema or function
  owned by another role) with PUBLIC revoked, are `SECURITY INVOKER`
  with a pinned `search_path`, and have no `EXCEPTION` handler, because
  pg_duckdb refuses the subtransaction one opens. Residual risk: when
  the INSERT fails, the error CONTEXT, and with the default
  `log_min_error_statement` the statement, can carry batch values,
  including credentials from `pg_settings` and `pg_hba_file_rules`,
  into the datastore log; avoiding it needs a subtransaction or a
  superuser-only setting, so datastore log access must be restricted.
  The collector logs only the error message and SQLSTATE. Batches are
  bounded by 16 MiB of JSON as well as 5,000 rows, and a row ColdFront
  refuses is dropped with only its table, connection and SQLSTATE
  logged. See `../golang-expert/coldfront-metrics.md`.

## The RBAC Audit Log

Administrative changes to users, tokens, groups and permissions are
recorded in the `audit_events` table of the SQLite auth store
(`server/src/internal/auth/audit.go`), with the acting principal, the
client address, before and after snapshots and a hash chain.

- Each row's hash covers the previous row's hash, its own
  `hash_version` and every other audited column except `id`. Each row
  stores the rendering version it was hashed under, and `auditHash`
  dispatches on it, but a format change is not free: version 2 left
  every version 1 row unverifiable, and an upgraded database has to be
  re-chained. A version `auditHash` will not compute is reported as
  tampering, wrapped in `ErrAuditChainBroken` in `VerifyAuditChain`,
  because the version is a value in the file and relabelling a row must
  not put it beyond the verifier. Both renderings length-prefix each
  field, so text cannot be shifted between two columns without changing
  the digest.
- Version 1 is an unkeyed SHA-256. No row this build writes carries
  it, and `auditHash` refuses to compute it at all, returning
  `ErrAuditUnkeyedRow`: the only code that still computes it is
  `verifyLegacyAuditChain`, which reports on a log the re-chain is
  about to replace. Version 2 is an HMAC-SHA256 under
  `DeriveAuditKey(serverSecret)`, so a chain cannot be recomputed
  without the server secret. `NewAuthStore` refuses an empty or
  under-32-byte key, and every caller, the CLI included, must supply
  one.
- Two rules stop the keying being downgraded away, which without them
  would be the `alg: none` attack: the version is inside the digest, so
  a version 2 row cannot be relabelled and recomputed as version 1, and
  `VerifyAuditChain` refuses a version that falls as the chain
  advances. Behind both, `ensureNoUnkeyedAuditRows` runs on every open
  and refuses to open a database holding any version 1 row at all.
- The re-chain is only for a log wholly inherited at upgrade, and both
  `ensureNoUnkeyedAuditRows` and `auditRechainPlan` test that shape
  through `checkNoKeyedAuditRows`: any keyed row at all alongside an
  unkeyed one means unkeyed rows were written into a log that was
  already keyed, and the refusal names that case and points at a
  restore rather than at `-rechain-audit-log`. Row order is not
  consulted, and must not be: `id` is `INTEGER PRIMARY KEY
  AUTOINCREMENT`, which constrains only the values SQLite assigns, so
  an explicit `INSERT` at id 0 or -1 sorts below every genuine row and
  satisfies any test phrased as a prefix (VULN-307). Without the check,
  an attacker who rewrote the log, relabelled every row version 1 and
  recomputed the unkeyed chain (which needs no secret) could rely on
  the start-up refusal to pressure an operator into signing the
  forgery. `-confirm-rechain` additionally refuses a plan whose
  `LegacyChainOK` is false, so an unattended run cannot sign a log the
  command has just reported does not recompute.
  `verifyLegacyAuditChain` carries the same downgrade check as
  `VerifyAuditChain`, so `LegacyChainOK` cannot be true for a log with
  a version 1 row above a keyed one.
- The approved plan is bound to the rows that get signed.
  `AuditRechainPlan` carries `Events`, `LowestID` and `HighestID`, and
  `checkAuditRechainPlanStillHolds` re-reads all three as the first
  statement inside the rewrite transaction, which holds the write lock,
  and returns `ErrAuditRechainChanged` if any has moved. `s.mu` is no
  help here: the adversary is another writer on the same file, and the
  confirmation prompt can wait indefinitely.
- The one way past that gate is `RechainAuditLog`, driven by the
  operator command `-rechain-audit-log`. It opens through the
  unexported `newAuthStore` with `allowUnkeyedAuditRows`, shows the
  operator the figures, requires confirmation, and then re-hashes every
  row as version 2 in one transaction, re-linking each `prev_hash` to
  the new hash of the row before it and appending an `audit.rechain`
  event. It drops and re-creates the append-only trigger inside that
  transaction; SQLite makes DDL transactional, `_txlock=immediate`
  holds the write lock from BEGIN, and WAL readers see the last
  committed snapshot, so no other connection ever observes the table
  without the trigger and a rollback restores both rows and trigger.
- There is deliberately no boundary machinery between inherited and
  keyed rows. Three earlier designs kept a signed watermark, and each
  provided a route to have the server sign a forgery: the last one let
  the retention purge re-anchor the boundary onto a backdated row.
  `PurgeAuditEvents` now deletes and records its own event, and writes
  no hash over a row it did not create. Treat any proposal that has an
  unattended path re-sign existing rows as that bug returning.
- `PurgeAuditEvents` deletes a contiguous id-prefix and can express
  nothing else: it reads `cut = MIN(id) WHERE occurred_at >= ?`, checks
  the prefix, then runs `DELETE ... WHERE id < cut`. `occurred_at` is
  attacker-writable. The append-only trigger stops an UPDATE changing
  an `id`, but `id` is not in the HMAC, so a writer can delete a
  genuine row and re-insert it at another id and it still verifies; an
  id-prefix is a log prefix only because `verifyAuditPurgePrefix`
  requires the rows to link in id order from the recorded head. A
  row inserted at a chosen id can only move the boundary earlier,
  never past the oldest row in the window. Deleting by
  timestamp alone
  made retention, which runs unattended every five minutes, a
  suffix-deletion oracle: backdated newest rows were deleted, the chain
  relinked to the last survivor, and the appended `audit.purge` event
  raised `MAX(id)` back into agreement with `sqlite_sequence`, which is
  exactly what `verifyAuditTail` reads. Where no row is inside the
  window the subquery yields NULL and nothing is deleted, deliberately:
  an empty log would hand the same oracle back, and a fixed cut-off
  such as 0 would delete rows inserted at negative ids. Any change that filters
  the purge on a column a writer of `auth.db` controls reopens this.
- Verification distinguishes a wrong key from tampering, because the
  responses differ. A failing row is `ErrAuditKeyMismatch` (CLI exit 3)
  only if no row outside the history has verified yet (`keyProven`)
  and `looksLikeKeyChange` sees a linked run of failing rows followed
  by the end of the log or by rows that ALL verify and link, with
  `verifyAuditTail` passing. It walks the whole log, deliberately: the
  re-anchor's history runs to the last failing row anywhere, so a
  verdict drawn from the leading rows let `-confirm-rechain` launder a
  later deletion. `classifyUnverifiedRow`, and the purge's
  `auditPurgeUnverified`, also never report a key mismatch when a
  verified anchor recording a head exists
  (`anchorFound`): the verifier returns on the first bad row before the
  history-digest and head checks, so asking would let one edit just
  past an anchor's head or history launder a deletion there (both fixed
  in #502; the A-to-B-to-A secret rotation falls to the interactive
  path). `scanAuditForReanchor` re-derives the shape
  (`failsAfterVerified`) and clears `KeyMismatch` if a row was written
  between the verify and the scan, and `reanchorAuditLogTx` re-runs
  `verifyAuditTail` under the write lock on a key mismatch; otherwise
  it is `ErrAuditChainBroken`, and downgrades and unkeyed
  rows are exit 2 as well. An attacker who rewrites the oldest rows
  keeping their links therefore gets the key-mismatch wording; exit 3
  is advice, not proof of innocence.
- `prev_hash` carries a unique index, so no two events can name the
  same predecessor and only one event can be the genesis row with an
  empty `prev_hash`. A forked chain is refused by the schema.
- A `BEFORE UPDATE` trigger makes rows immutable. It does not cover
  `DELETE`, which the retention purge needs.
- `ensureAuditSchema` re-runs the `IF NOT EXISTS` audit DDL on every
  open regardless of the recorded schema version, and
  `VerifyAuditChain` first asserts through `verifyAuditSchema` that the
  unique index and the trigger exist. Without both, a database stamped
  with the current version could run without either for good: an
  earlier draft did exactly that, and a store created between the
  commit that set the version and the one that added the index was
  never given it.
- `verifyAuditTail` compares `MAX(id)` with the `sqlite_sequence`
  entry and reports any disagreement: missing, above or below, and a
  missing `sqlite_sequence` table as well, each wrapped in
  `ErrAuditChainBroken` so `-verify-audit-log` exits with the tampering
  status. `MAX(id)` and the sequence are read by one statement, so a
  server insert whilst the CLI, which opens its own store, is verifying
  cannot separate them.
- The tail anchor (`audit_tail.go`, #544) is two `audit_tail` slots.
  The primary (id 1) names the newest event by id and hash under an
  HMAC with its own label; `planAuditTailMove` decides before the
  insert (the insert moves `sqlite_sequence`), and moves it on only
  when it names the newest row and verifies under the key in use, or
  for the first event of a log whose sequence never issued an id.
  Anything else is left stranded as evidence: moving it on when both
  it and the newest row failed let a decoy row copying the next row's
  hash get the anchor re-signed over a truncated tail. A changed
  secret strands the primary at the last row under the old key, and
  the current-key slot (id 2) covers the rows after it: started when
  the primary names the newest row, both fail and slot 2 is absent,
  then advanced by the same rule. Its HMAC (`auditTailCurrentMAC`) also
  covers the whole primary row, because without that the decoy works
  again against a rotated log (save the primary, cut, delete slot 2,
  point the primary at a decoy, let the server start slot 2, delete
  the decoy, restore the primary). A second rotation promotes slot 2
  unchanged into slot 1 at the first event under the third key, so
  A-B-C reads as exit 3; slot 1 keeps the slot-1 fields promotion
  overwrote in `bound_event_id`, `bound_event_hash` and `bound_mac`,
  because the promoted MAC is the slot-2 rendering over them, and
  `primaryTailVerifiesUnder` checks a promoted slot 1 with that
  rendering under the previous key. The server sets those columns only
  by promotion, only on id 1, but a writer can set them too: copying a
  server-signed slot 2 into slot 1 with its binding made slot 1 verify
  under the key in use, so a cut behind a decoy verified as exit 0.
  `auditTailVerifies` therefore never counts a bound slot 1 as
  verifying under the key in use, since a genuine promoted value was
  always written under an earlier key. Between a rotation and
  the first write under the new key, case 4 of `checkRotatedAuditTail`
  can match slot 2 by id and hash only (security audit VULN-001), so
  cutting old-key rows, rewriting the sequence and planting slot 2
  verifies as exit 3, before and after promotion; only
  `-previous-secret-file` catches it. `proveAuditReanchorTail` checks
  slot 2 under the previous key while it fails under the current one
  (before promotion), else slot 1 binding-aware, and
  `proveAuditReanchorPlan` runs it even when the history proof failed,
  so the reason names the tail, and re-scans the log in the proof's
  own transaction, refusing if it differs from what the plan showed.
  A slot-2 MAC proves only that the server signed the pair, and the
  server can be led to sign one beside a primary naming a decoy, which
  promotion then moves into `bound_*` (Ant, PR #565). So a binding,
  slot 2's view of slot 1 in case 4 or slot 1's `bound_*` in case 3,
  is checked against the rows: `checkAuditTailBinding` (verify) needs
  the bound row present, below the anchored id, with the bound hash;
  `proveAuditTailBinding` (re-anchor) additionally needs it to fail
  under the previous key, since the server starts slot 2 only over a
  failing row and the purge never removes it. Verify's exit 2 for a
  missing bound row is not a guarantee: it checks a binding only when
  `bound_*` is set and cannot check the promoted MAC, so clearing
  `bound_*` or repointing it at a row still in the log reads exit 3
  (`TestClearedBindingIsTheDocumentedLimit`), as does rewriting the
  bound row's hash and putting the decoy back linked to it
  (`prev_hash` is unique, so the rewrite is needed;
  `TestDecoyPutBackLinkedIntoTheChain`), a row altered to fail and
  then restored, and a further key change with no edit, since case 4
  checks only slot 2's binding and the next promotion drops slot 1's
  (`TestFurtherRotationIsTheDocumentedLimit`). Only the re-anchor with
  the previous key refuses these, via `primaryTailVerifiesUnder`,
  `proveAuditHistory` or the binding proof.
  Operators are told to re-anchor with
  the previous secret after each rotation, before the next. A genuine
  log spanning three keys never proves unattended: `proveAuditHistory`
  needs every history row under one previous key. In a rotation-shaped
  log, `verifyAuditTailAfterKeyChange` requires the primary at the last
  failing row and slot 2 at the newest row, verifying; a log where
  every row verifies checks the primary alone. `proveAuditReanchorTail`
  must verify under `-previous-secret-file` before `-confirm-rechain`
  proceeds. Rows carry hash version 3; a v3 newest row with no primary
  is tampering. `seedAuditTail` anchors a v2 log at open only when the
  sequence agrees and the newest row verifies under the key in use.
  The re-chain and re-anchor reset both slots (`resetAuditTail`).
  `ensureAuditSchema` refuses any trigger acting on `audit_tail`
  (before migrating, whose rename would drop it), migrates the two
  pre-release definitions (`auditTailLegacyDDLs`) and then requires the
  normalised definition to equal `auditTailDDL`; failures wrap
  `ErrAuditChainBroken`, and `verifyAuditSchema` repeats the check, so
  `-verify-audit-log` exits 2. Starting and promoting slot 2 each log a
  `[WARN]` to the server log. Any new path that writes `audit_tail`,
  or any "self-heal" that seeds an anchor when it is found missing,
  reopens #544.
- Snapshots never carry `password_hash`, and no token material reaches
  a row, a log line or a response.

Know the limits before crediting the chain in a report, and say them
plainly rather than crediting the design with more than it does.

- An attacker holding both `auth.db` and the server secret can forge
  the log freely, since the key is derived from the same secret the
  server reads. Only a copy of the events somewhere the server cannot
  reach defends against that, and there is no anchor outside the file.
- Tail truncation with `sqlite_sequence` rewritten is caught by the
  anchor, not the sequence comparison, but only against the current
  file: restoring an older `audit_tail` row with the rows after it
  deleted, or an older whole file, passes; deleting every v3 row plus
  the anchor (sequence rewritten) returns the log to its pre-upgrade v2
  state; deleting every row since the last rotation plus slot 2
  (sequence rewritten) returns it to the moment of the rotation, which
  verifies as exit 3, which `-confirm-rechain` refuses until the server
  writes its next row (`LaterEventsVerify`) and accepts after; and wiping
  the log, anchor and sequence row reads as empty. Slot 1 does not
  change while one key is in use, so a saved slot 2 put back after
  the rows following the one it names are cut (sequence rewritten)
  verifies as exit 3, and `-confirm-rechain -previous-secret-file`
  accepts it, since nothing under the previous key covers slot 2; the
  binding stops slot 2 being paired with a different slot 1, not a
  replay of the pair. Likewise a saved slot 1 put back under the
  previous key, after the rows following it are cut, slot 2 removed
  and the sequence rewritten, reads exit 3 after one write under the
  new key, and `-confirm-rechain -previous-secret-file` accepts it
  (`TestSavedPrimaryAnchorIsTheDocumentedLimit`): the proof cannot
  tell an earlier copy of either slot from the current one. Exit 3
  vouches for nothing written
  under the previous key (VULN-002): verification checks neither those
  rows nor slot 1, so a cut back to any earlier old-key row reads as
  exit 3; only `-previous-secret-file` on the re-anchor checks them,
  and the interactive re-anchor warns "NOT PROVEN" before asking.
  `-verify-audit-log` deliberately takes no previous secret.
- Head deletion (#502) is caught against the head the newest purge
  event recorded (`oldest_retained_hash`); a record-less purge event
  never overrides an older recorded one, in the verifier
  (`findAuditAnchor`) or in the purge (`verifyAuditPurgePrefix`). Only
  on a log whose purge events all predate the record does the weak
  fallback apply (a missing predecessor passes if any `audit.purge` row
  survives). With no record, a genesis row (`prev_hash` "") is accepted
  only at id 1 or as an `audit.purge` row (`auditGenesisAllowed`), so
  an emptied table plus one new event fails, as does a replayed
  re-anchor event, since a re-anchor refuses an empty log; emptying all
  but a genuine row 1, or restoring a copy of it, is tail truncation,
  which the tail anchor (#544) now catches. The id is not in the hash,
  so moving the new event to id 1 (delete and reinsert with an explicit
  id) passes the chain; the tail anchor names the newest row by id, so
  it catches that too, and comparing a recorded `oldest_retained_id`
  would add nothing for the same reason. The purge refuses, and retention
  stalls, on a prefix that does not verify and link from the recorded
  head, including for benign causes such as a rotated secret, until an
  operator re-anchors with `-rechain-audit-log`.
- The re-anchor (`audit_reanchor.go`) appends one keyed `audit.rechain`
  event and accepts every row through the last failing one as history,
  bound only by an unkeyed SHA-256 digest and count. History rows lose
  attribution: anything done to them before the re-anchor is accepted,
  and only later changes are detectable. An older anchor re-inserted
  into the log is refused by `checkAuditAnchorLinks` in the purge and
  by the link check in the verifier; the newest anchor recording a
  head, which must verify, wins. The key-mismatch shape is forgeable
  (delete rows 1..j, insert one row whose hash is row j+1's
  `prev_hash`), so `-confirm-rechain` (`confirmAuditReanchor`)
  re-anchors unattended only when the shape matches, the history
  verifies, links and passes the head check under the key from
  `-previous-secret-file` (`proveAuditHistory`), and some later row
  verifies under the current key (`LaterEventsVerify`, against a run
  under the wrong secret). One previous key cannot prove an A-B-A
  rotation or history containing an earlier re-anchor's history; those
  need an interactive run. Both prompts, re-anchor and legacy re-hash,
  require a terminal (`requireAuditTerminal`), so piped stdin cannot
  answer them. `-previous-secret-file` is refused when the log would be
  re-hashed, since no key vouches for unkeyed rows: a script that
  passes it for a keyed log must not have a fabricated v1 log re-hashed
  in its place.
  `previous_*` head fields are
  signed into the event only when the previous anchor verified, and the
  CLI prints file-sourced hashes only if they are 64 lowercase hex
  (`auditPlanHash`).
- Rows deleted and later restored at their original ids from a copy
  leave no trace; that needs an anchor outside the file.
- `verifyAuditSchema` refuses any trigger other than
  `audit_events_no_update` whose table is `audit_events` or whose SQL
  mentions it, and `recordAudit` fails unless the INSERT wrote exactly
  one row, which catches only `RAISE(IGNORE)`: SQLite's changes count
  excludes trigger work, so a trigger deleting the row after insert is
  caught only by `verifyAuditSchema`.
  `prev_hash` stored as a BLOB escapes the unique index (BLOB and TEXT
  compare unequal); the id-order walk still rejects a fork, and no
  `typeof` check exists yet.
- A re-chain attests the database exactly as it stood at the moment it
  ran, and says nothing about anything before it. On an upgraded
  installation the keyed chain starts at that point.
- Nothing verifies at start-up. `VerifyAuditLog` has one non-test
  caller, `verifyAuditLogCommand` under `-verify-audit-log`, so on an
  installation that never runs it the chain is never checked.

A verification that passes is not evidence that nothing happened.

The audit write is fail-closed everywhere but two places: a mutation
whose event cannot be recorded is rolled back. The first exception is
`disableForLockout` in `actor_store_users.go`, which commits the
failed-login lockout first and records `user.disable` afterwards in a
transaction of its own, logging rather than returning a failure. This
is deliberate. Sharing one transaction let an audit failure, a full
disk or a lock held past the busy timeout roll the lockout back and
hand a password-guessing attacker an account that stayed enabled.

The second exception is the revocations a federated login makes in
`ReconcileFederatedGroups` (`federation.go`):
`revokeFederatedSuperuserLocked` and `revokeFederatedLocked` commit
the removal of superuser and of mapped-group memberships first, then
record `user.update` and `group.member.remove` in a separate
transaction, logging a failure. Refusing a revocation on an audit
failure would leave a privilege the identity provider has withdrawn in
place, which is the worse outcome; `TestReconcileFederatedGroupsKeepsAnUnauditedRevocation`
in `federation_audit_test.go` pins it, including the logged failure.
The grants in the same login stay fail-closed: `grantFederatedLocked`
writes `group.member.add` and the superuser `user.update` inside the
grant transaction, so an audit failure rolls the grant back and the
login is refused (`TestReconcileFederatedGroupsRollsBackAnUnauditedGrant`).
Provisioning a federated account (`user.create`, system actor) and the
operator's link and unlink (`user.link_identity` and
`user.unlink_identity`, `cli` actor) are fail-closed too; the token
revocations an unlink makes afterwards are recorded as `token.delete`
under the operator, and a failure there is reported as
`ErrPartialUnlink` rather than swallowed.

Do not report either best-effort event as a missing fail-closed path;
report any *new* audited mutation that copies the pattern, or a
federated grant that moves out of its transaction.

## Alert Object Names Hold Client-Controlled Text

Since #985, `alerts.object_name` for the `tls_sessions_below_1_3` and
`unencrypted_network_sessions` rules carries `usename` and
`application_name` from the monitored server, which any client can set.
It is written with bound parameters, rendered only as escaped React
text, and deliberately left out of notification payloads
(`buildPayload`) and of the alert context built into LLM prompts.
The LLM can still read it as a plain column through the `alerts`
source of `query_datastore`; that is not a new exposure, since
`application_name` already reaches the LLM through
`metrics.pg_stat_activity`. Report any change that adds it to
notification payloads or prompt templates without per-channel
escaping, control-character removal and a length cap.

## Trusted Proxies Pair the Loopback Addresses

Since #954, `NewIPExtractor` (`server/src/internal/auth/middleware.go`)
calls `pairLoopbackProxies`: when `http.trusted_proxies` covers one of
`127.0.0.1` and `::1` but not the other, the other is added as a
single-host network, so any forwarder on the loopback interface is a
trusted proxy whichever family it uses. This is deliberate: a same-host
nginx pointed at `localhost` alternates between the two, which made the
OIDC state cookie name and the rate-limit key flip between requests.
Do not report `::1` being trusted when only `127.0.0.1` is configured
(or the reverse). Report any change that adds anything beyond those two
host addresses, or that adds one when neither loopback is configured.
A bare IPv4-mapped entry (`::ffff:a.b.c.d`) parses as that single IPv4
host, not as `::/32`.

## Alert Analysis Tool Calls Are Pinned

A saved alert analysis is shown to everyone who can see the alert, so
its tool calls must not reach another connection the analysing user
can read. `useAlertAnalysis` passes `onlyOfferedTools: true` and
`prepareToolInput: pinToolConnection(...)` to `runAgenticLoop`
(`client/src/utils/agenticLoop.ts`): a tool not offered is refused
without a server call, arguments the tool does not declare are
dropped, and every `connection_id` and `connection_ids` is set to the
alert's connection. A declared `database_name` is set to the alert's
database, or removed when it has none, so `get_schema_info` and
`test_query` cannot read another database on the same server. It also
refuses an alert without a positive integer connection id. Report any
new alert-analysis tool with another connection-identifying argument
that `pinToolConnection` does not cover, or a caller that drops either
option.

## Reporting

Findings go in the audit report returned to the primary agent, with
file path, symbol, severity and a concrete remediation. This agent
does not edit code or this knowledge base; the primary agent applies
fixes and updates this file when a decision above changes.
