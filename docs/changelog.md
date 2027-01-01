# Changelog

All notable changes to the pgEdge AI DBA Workbench are
documented in this file.

The format is based on
[Keep a Changelog](https://keepachangelog.com/), and this
project adheres to
[Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [2.0.0] - 2026-12-22

This release is the general-availability release of the 2.0 line of
the pgEdge AI DBA Workbench, graduating it from beta. The notes for
2.0.0-beta2 and 2.0.0-beta1 describe what is new since 1.0.0; this
release adds only the fixes below.

### Fixed

- Label the value axis and tooltip of the Memory Usage, Disk Space,
  Network I/O and WAL Activity charts in KB, MB and GB (in powers of
  1024, as the KPI tiles do) rather than with the K, M and B count
  abbreviations, which showed 30.82 billion bytes as '30.82B' and gave
  the chart and its tile different figures for the same value. WAL
  Activity now plots WAL records per second on a second axis of its
  own, which keeps the K, M and B abbreviations, as do other count
  charts. (#998)

- Stop counting page cache as used memory wherever memory usage is
  shown or evaluated. On Linux, the `system_stats` extension reports used
  memory as total memory less free memory, so a nearly idle host with
  a warm page cache showed memory usage above 90%. The Memory Usage
  tile and its sparkline, the Used series of the Memory Usage Over
  Time chart on the server dashboard, the memory bar in the server
  information dialog, the `memory_used_bytes` field of the server
  information API and the `pg_sys_memory_info.used_percent` alert
  metric now take used memory as total memory less the collector's
  estimate of available memory (free memory plus page cache), falling
  back to the reported used memory where there is no estimate. The
  default `memory_usage_high` alert rule therefore no longer fires
  for reclaimable page cache, and anomaly baselines for the metric
  use the same calculation. The host context sent with AI analysis of
  servers, alerts, charts and queries now also carries the available
  memory estimate alongside free memory. On Windows, where the free
  memory that `system_stats` reports already includes reclaimable
  memory, the estimate is free memory alone, including for samples
  collected before this release, and memory in use is clamped to the
  range from zero to total memory. On Linux with PostgreSQL 15 and
  later, the collector takes the monitored instance's shared memory
  out of the page cache in new samples, unless the shared memory lives
  in huge pages; older samples are not corrected. (#997)

- Collect subscription metrics from PostgreSQL 19. The
  `pg_stat_subscription` probe failed on every run there, because
  PostgreSQL 19 replaced the `sync_error_count` column of
  `pg_stat_subscription_stats` with `sync_table_error_count`. The probe
  now reads whichever of the two columns the server has into the
  existing `sync_error_count` metric, and also collects the sequence
  synchronisation errors that PostgreSQL 19 counts separately into a
  new `sync_seq_error_count` metric. A datastore migration adds the
  column, which is NULL for earlier PostgreSQL versions. The `_delta`
  form of any counter a server does not provide is now `null` in the
  metrics API rather than zero. (#1006)

## [2.0.0-beta2] - 2026-12-17

### Added

- Add three built-in `connections` alert rules at info severity that
  follow NSA's December 2026 post-quantum guidance:
  `tls_hybrid_key_exchange_missing` reports a PostgreSQL 18 server whose
  `ssl_groups` names no hybrid post-quantum group such as
  `X25519MLKEM768`, or names one only with the optional `?` prefix;
  `tls_min_protocol_below_1_3` reports a server whose
  `ssl_min_protocol_version` is below TLS 1.3; and
  `tls_hybrid_key_exchange_needs_upgrade` reports a PostgreSQL 17 or
  earlier server, which cannot use hybrid key exchange. The first two
  are enabled by default; `tls_hybrid_key_exchange_needs_upgrade` is
  disabled by default, since only a major-version upgrade clears it.
  All three stay quiet on servers with `ssl` off. (#950)

- Add two built-in `connections` alert rules at info severity, enabled
  by default, that report what sessions have actually negotiated:
  `tls_sessions_below_1_3` counts sessions, replication included, using
  TLS 1.2 or older, which cannot use hybrid post-quantum key exchange;
  and `unencrypted_network_sessions` counts client and replication
  sessions from a non-loopback address that use neither SSL nor GSSAPI
  encryption. Each raises one alert per server whose object name lists
  up to five offending sessions, and clears when the count returns to
  0. PostgreSQL does not report the negotiated key-exchange group, so a
  TLS 1.3 session cannot be confirmed as hybrid post-quantum. (#985)

- Return active alert counts by severity from `GET /api/v1/alerts/counts`
  in a `by_severity` object, which always holds `critical`, `warning`
  and `info`; the server counts them in the same query as `total` and
  `by_server`, so all three figures come from one snapshot. The
  endpoint also accepts an optional `connection_ids` filter, which
  narrows the counts to the listed connections the caller can see and
  leaves out system alerts. (#901)

- Add an optional `time_end` parameter (RFC 3339) to the
  `get_alert_history` MCP tool, so an assistant checking whether an
  alert fired at a given moment can bound the window at both ends
  rather than paging back from now. The output header shows the
  window, and the matching-alert count covers only that window.
  A relative or omitted `time_start` (default seven days) now
  counts back from `time_end`, and both bounds hold whatever the
  database session's time zone.

- Add the alerter `llm.temperature` option, which sets the sampling
  temperature for tier 3 classification and alert re-evaluation. The
  default stays at `0.1`; `off` sends no temperature, for models that
  reject one, such as `claude-sonnet-5`. The alerter refuses to start
  when the value is outside `0` to `2`, or above `1` when
  `llm.reasoning_provider` is `anthropic`.

### Changed

- Breaking: require TLS 1.3 on the server's built-in TLS listener
  (`http.tls`); the listener now refuses TLS 1.2 connections, and
  continues to offer Go's hybrid post-quantum key exchanges
  (X25519MLKEM768, SecP256r1MLKEM768 and SecP384r1MLKEM1024) to clients
  that support them. Clients limited to TLS 1.2 must upgrade or connect
  through a reverse proxy configured to accept TLS 1.2. The commented
  HTTPS example in the packaged nginx configuration now uses TLS 1.3
  only, with an optional `ssl_ecdh_curve` line for post-quantum key
  exchange when nginx loads OpenSSL 3.5 or later at runtime. SMTP
  connections still accept TLS 1.2 or later for mail server
  compatibility. See
  [Upgrading to 2.0.0](admin-guide/upgrading-to-2.0.md#server-tls-version).
  (#949)

- Send a sampling temperature only when `llm.temperature` is set. The
  server previously sent 0.7 to the chat proxy and 0.3 to the AI
  Overview, server analysis and alert reasoning, so models that reject
  temperature, such as `claude-sonnet-5`, failed and retried requests.
  Unset, the parameter is now omitted and the provider default applies;
  set `llm.temperature: 0.7` to restore the previous chat behaviour. An
  explicit value, 0 included, now applies to all four features.

- Check `execute_explain` and `query_database` queries with one
  shared statement guard. `execute_explain` now accepts a query that
  starts with a comment, a `VALUES` or `TABLE` statement, and a `WITH`
  query whose strings or comments contain words such as `delete`.
  `query_database` now refuses input with more than one statement, and
  a `WITH` query containing `INSERT`, `UPDATE`, `DELETE` or `MERGE`,
  before it connects, rather than leaving both to the database. A
  trailing semicolon is still accepted, and each refusal states the
  form the tool accepts.

- Default the server's `llm.prompt_caching` option to `auto`. With
  Anthropic, each step of an Ask Ellie conversation and of the web
  client's alert, server and query analyses now reads the tool list
  and the system prompt from the cache. OpenAI and Gemini cache
  prompts automatically and Ollama ignores the option, so other
  providers are unaffected. Set `prompt_caching: off` to restore the
  previous behaviour. The alerter's default is unchanged.

- Roll back, rather than commit, the transaction of each read-only MCP
  tool (`query_database`, `execute_explain`, `count_rows`, `test_query`
  and `query_datastore`), so nothing a statement creates in it outlives
  the call.

### Fixed

- Reject a negative `recent_window` or `max_tokens` in a
  `POST /api/v1/chat/compact` request with `400 Bad Request`. A
  negative `recent_window` previously made the handler panic and drop
  the connection. The OpenAPI schema now states a minimum of 0 for
  both fields, and a `recent_window` near the largest integer no
  longer overflows and forces compaction. (#981)

- Show each chunk's own relevance score in `similarity_search` results.
  When the diversity filter picked chunks out of their ranked order,
  each returned chunk carried the score of whichever chunk had held its
  position in the ranking, so a lower-ranked chunk could be reported
  with a higher score than it earned, and the other way round. (#982)

- Stop federated login failing intermittently behind a reverse proxy on
  the same host. A proxy that points at `localhost` reaches the server
  over both `127.0.0.1` and `::1`, and when `http.trusted_proxies` listed
  only one of them, the login start and callback could use different
  state cookie names, so the callback rejected the login. The server now
  trusts both loopback addresses when the list contains either one, and
  the packaged nginx configuration and documentation examples proxy to
  `127.0.0.1` rather than `localhost`. A bare IPv4-mapped entry such as
  `::ffff:10.0.0.5` in `http.trusted_proxies` now trusts that single
  IPv4 address; it previously became the IPv6 network `::/32`, which did
  not trust the proxy at `10.0.0.5` but did trust `::1`. (#954)

- Send the certificates from the server's `http.tls.chain_file` after
  the server certificate in the TLS handshake. The server read the
  chain file but then loaded the certificate and key again without it,
  so it sent only the server certificate unless `cert_file` already
  held the full chain, and clients that do not cache intermediate
  certificates failed to verify it. The server now sends only the chain
  file's certificates, never a private key or other PEM block from it,
  skips any certificate it already sends, and refuses to start when the
  chain file holds no certificates or a certificate that does not
  decode or parse. (#952)

- Keep an active anomaly alert's description current. The alerter
  already updated the alert's value and z-score while the anomaly
  continued, but the description, which is what the alert panel shows
  for an anomaly alert, kept quoting the value the alert was raised
  with. (#958)

- Count a server that is not offline as a warning in the status
  cards, the Health Overview chart and the estate cluster cards when
  its alerts fire after the page has loaded, and stop counting it as
  one once they clear. The client ignored a topology refresh in which
  only the alert counts had changed, so these kept showing the server
  as OK whilst the Active Alerts list showed its alerts, or as a
  warning after its alerts had cleared. A refresh also no longer
  switches the view back to the last server selected after you have
  chosen a cluster or the estate. (#957)

- Stop the query AI Overview from suggesting an index that already
  exists. The overview now sends the model the statement's estimated
  `EXPLAIN` plan, so it can see which indexes the query already uses,
  and tells it not to recommend new indexes when no plan is available.
  (#964)

- Show the real client address as a query's last observed client when
  the query ran with parallel workers. Parallel workers report the
  leader's query ID without a client address, so a worker sampled
  after its leader made a TCP client show as `local`; only client
  backends and walsenders are now used to attribute a client. (#956)

- Label the replication lag chart's y-axis ticks distinctly when lag
  is below a millisecond. The ticks were rounded to whole
  milliseconds, so they could all read `1 ms`; they now switch to
  microseconds below a millisecond and keep the digits each tick
  needs (`300 µs`, `600 µs`, `900 µs`, `1.2 ms`). (#962)

- Show dates and times in the custom time range picker in the
  browser's locale, so that, for example, a British browser shows
  `DD/MM/YYYY` with a 24-hour clock; the picker previously used the US
  format for every user. (#961)

- Fix the "Hide monitoring queries" toggle on the Top Queries panel
  leaving the statements the server sends to a monitored database around
  the query tool's Run and Validate actions and Ask Ellie's database
  tools: the `BEGIN`, `COMMIT` and `ROLLBACK` that wrap them,
  `SET TRANSACTION READ ONLY`, `SET LOCAL statement_timeout`, the
  savepoint statements, and the `EXPLAIN` commands behind the Query Plan
  panel, query validation and Ellie's `execute_explain` and `test_query`
  tools, along with the `DISCARD ALL` that resets each pooled
  connection, the database list, the table and column metadata read when
  a session first connects to a database, and the version query behind
  Ellie's system information. These now carry the same marker as the
  collector's statements. The statements that Run and Ellie execute on
  the user's behalf stay visible, as does the `deallocate all` whose
  text the database driver fixes. On PostgreSQL 16 and later,
  `pg_stat_statements` counts every `BEGIN`, `COMMIT` and `ROLLBACK` run
  by one role in one database as a single entry and keeps the text it
  saw first, so those three are hidden only where the Workbench's tagged
  statement was the first of its kind for that role and database, which
  is the usual case when the Workbench connects with a role of its own.
  The same rule applies to `EXPLAIN`: a user's `EXPLAIN` that matches
  one the Workbench recorded first for that role and database, apart
  from its constants, is counted in the Workbench's hidden entry.
  PostgreSQL 15 and earlier versions keep each text as an entry of its
  own, so there the Workbench's statements are always hidden and the
  user's never are. As with the earlier marker, entries already in the
  view keep their untagged text until the statistics for the Workbench's
  connection role are reset on the monitored instance, as the Server
  dashboard guide describes; avoid `pg_stat_statements_reset()` without
  arguments, which discards every role's statistics. (#960)

- Tell Ellie and the alert analysis to check `pg_stat_statements` and
  sequential scans before blaming slowness on connection load, and give the
  alert analysis the `query_datastore` tool so that it can find the statements
  and tables responsible on the alerted connection and, for a database-scoped
  alert, in the alerted database. Both also check for an existing index before
  recommending one, request a plan without rerunning a slow statement,
  recommend only PostgreSQL features, pgEdge products or software already in
  use rather than third-party tools such as connection poolers, and convert
  figures to the same unit and show the arithmetic for any speed-up or ratio.
  Previously Ellie could blame a missing index on pool exhaustion and report a
  13.9 s to 0.608 ms improvement as 23 times faster. (#959)

- Give a SQL code block run from Ask Ellie or an AI report up to four
  minutes, rather than 30 seconds, when it contains a maintenance
  statement such as `CREATE INDEX`, `REINDEX` or `VACUUM`; the nginx
  configurations that ship with the Workbench now allow `/api/` requests
  300 seconds to match. When a `CREATE INDEX CONCURRENTLY` or
  `REINDEX CONCURRENTLY` fails or times out, the error now names each
  index left `INVALID` while it ran, with the `DROP INDEX CONCURRENTLY`
  statement that removes it, and asks you to confirm that the index
  belongs to this operation before dropping it, since another session
  could have created one concurrently. While another index build on the
  same table, or one your role cannot see, is still running, the error
  gives a general warning rather than naming indexes. The catalog reads
  behind this report carry the Workbench's marker, so the "Hide
  monitoring queries" toggle on the Top Queries panel hides them. (#955)

- Stop recording a probe run as collected when its query fails or its
  metrics fail to store. Every probe is affected: one that keeps
  failing after it has collected once now raises `metric_staleness`
  rather than staying silent, and a failed store no longer raises
  `probe_unavailable` for a probe that needs an extension. (#950)

- Delete an auto-detected cluster when its last server is deleted,
  rather than hiding it. The hidden cluster kept its name, so adding a
  binary or logical replication cluster's servers again logged a
  duplicate-key error on `clusters_group_name_unique` and left them
  out of any cluster, and a Spock cluster whose nodes were added again
  stayed hidden. A cluster the user deleted from the navigator stays
  hidden as before. Deleting the cluster also removes its blackouts,
  blackout schedules, alert thresholds, probe settings and notification
  channel overrides, which the hidden cluster used to keep. Clusters
  hidden by earlier server deletions are not removed retrospectively.
  (#963)

- Wrap long identifiers, URLs and inline code in chat replies, error
  messages and system notices inside the message bubble rather than
  letting them run past its right edge. Fenced code blocks and tables
  still scroll horizontally.

- Stop a table or view with no columns from failing every database
  tool on its connection with `cannot scan NULL into *string`. The
  relation is now listed with no columns, and the rest of the schema
  loads as before.

- Render a single-line fenced code block with no language tag in the
  chat panel as a code block, with its own horizontal scroll and copy
  button. The client rendered it as inline code, so a long line
  widened the whole chat panel.

- Return archive and recovery commands, such as `archive_command` and
  `restore_command`, with their program name from
  `GET /api/v1/metrics/latest`, the latest-rows mode of
  `GET /api/v1/metrics/query` and timeline configuration change
  events, as the collector stores them
  (`PGPASSWORD=******** pgbackrest ********`), rather than replacing
  the whole value with `********`. A value not already in that form is
  still returned as `********`. (#911)

- Accept the `*` wildcard (`All MCP Privileges`) in the server's
  `-grant-privilege` and `-revoke-privilege` commands. The commands
  reported "privilege '*' not found", so the wildcard could be granted
  only through the REST API; they now resolve the identifier through
  the same store call as the API. An unknown identifier is still
  refused, with a pointer to `-list-privileges`. Revoking one privilege
  from a group that holds `*` now says the group holds it through the
  wildcard, rather than that the group does not hold it.

- List only the tools the caller may run from the MCP endpoint's
  `tools/list`, as `GET /api/v1/mcp/tools` already did. It listed every
  tool to every authenticated user and token, so an MCP client offered
  its model tools that `tools/call` then refused. The filter honours
  group grants, the `*` wildcard, superuser status and API token MCP
  scopes.

- List only the resources the caller may read from the MCP endpoint's
  `resources/list` and from the `read_resource` tool's `list` option.
  Both listed every resource to every authenticated user and token,
  while reading one was refused without the matching privilege.

- Hide the collector's capability checks with the "Hide monitoring
  queries" toggle on the Top Queries panel. Statements such as
  `SELECT pg_is_in_recovery()`, the server version, extension, view and
  column checks, the connectivity check and the node role counts of
  publications, subscriptions and replication slots carried no
  Workbench marker, so they stayed in the list with the toggle on. Every
  recurring query the collector runs now carries the marker. On an
  existing installation, reset the monitoring role's
  `pg_stat_statements` statistics once, as the server dashboard page
  describes, to hide the entries recorded before the upgrade; where the
  datastore shares an instance with a monitored database, reset the
  datastore role's statistics as well. (#912)

- Collect replication slot metrics from PostgreSQL 13 servers. The
  `pg_replication_slots` probe's query for servers without
  `pg_stat_replication_slots` referred to a table alias that it never
  declared, so every collection on PostgreSQL 13 failed.

- Print alert values and thresholds in plain decimal in the
  `get_alert_history` and `get_alert_rules` tools. A replication lag of
  148897792 bytes against a 104857600-byte threshold read as
  `1.48897792e+08` and `1.048576e+08`; both now print as exact integers,
  and fractional values keep their own digits without an exponent.

- Re-check the caller's access to the selected connection when
  returning connection info. When the caller can no longer access the
  connection, the `pg://connection_info` MCP resource, read directly or
  through the `read_resource` tool, reports that the connection is no
  longer accessible, clears the selection and records the refusal in
  the audit log.

- Stop the alert, server and query analyses in the web client from
  showing a report that the output token limit (`llm.max_tokens`) cut
  off as if it were complete. The client now asks the model to
  continue the report up to twice and joins the parts; a report that
  is still unfinished ends with a notice that it is incomplete and
  suggests raising `llm.max_tokens`. An incomplete report is not
  cached, so trying the analysis again runs a new one.

- Stop the chat in the web client from losing or blanking replies.
  Text the model wrote while it was still running tools, such as a
  finding it reported before checking alert history, was never shown,
  so the reply could lack its main answer; the reply now includes it.
  When the model spent its whole output budget on reasoning, the chat
  showed an empty reply and the next message in that conversation
  could fail; the client now retries that request once and otherwise
  shows an error, and marks a reply that the output limit cut short.
  The chat also no longer runs a tool call that the output limit cut
  off, which showed as a failed tool.

- Refuse to register an MCP privilege named `*`, which is reserved for
  `All MCP Privileges`. The `-register-privilege` command accepted it
  and stored an ordinary privilege that a grant of `*` could never
  reach, since grants resolve `*` to the wildcard.

- Convert group grants of an MCP privilege named `*`, which earlier releases
  could register, into the `All MCP Privileges` grant when the server upgrades
  its authentication store. Such a grant already gave the group every MCP tool,
  but revoking `*` did not remove it; the upgrade keeps the group's access,
  records an audit event for each group it changes, and deletes the privilege
  unless a token scope still names it, in which case it logs a warning naming
  each such token on every start and deletes it once none does. Revoking `*`
  now also removes any such grant, and a token scope naming the privilege no
  longer counts as `All MCP Privileges` when the server decides what the token
  may grant.

- Keep what the model had already written when a chat reply in the web
  client ends in an error, such as a failed model request, a tool that
  kept failing or the step limit. The reply showed only the error; it
  now shows the earlier text followed by the error.

- Explain the statement as written in the `query_database` MCP tool.
  The tool appended its `LIMIT` and `OFFSET` to an `EXPLAIN` statement,
  which limited the statement being explained and so changed its plan;
  it now pages the rows of the `EXPLAIN` output instead. (#943)

- Return no more time buckets than requested from the `query_metrics`
  MCP tool and `GET /api/v1/metrics/query`. Each result held one bucket
  more than asked for, opening at the window's end, and a width that
  was not a whole number of seconds was truncated in the query whilst
  the tool's header printed it unrounded: 500 buckets over an hour
  returned 515 buckets of 7 seconds under a header of 7.2 seconds. The
  buckets now cover the window from its start up to but excluding its
  end, and the width is rounded up to a whole second, so a window that
  does not divide evenly gets fewer buckets than requested (450 of 8
  seconds for that hour), as do the `query_datastore` tool's `buckets`.
  A sample taken exactly at the window's end now belongs to the next
  window. When the width does not divide the window, the buckets are
  counted back from its end, so every bucket is full; the first bucket
  starts up to one width before the requested start, includes the
  samples in those seconds, and `time_start` and the tool's header
  report that earlier start.

- Keep `query_metrics` MCP tool results small enough for an assistant
  to read. Seven days of `pg_stat_database` at the default 150 buckets
  could exceed 70,000 characters, mostly averages printed to seventeen
  significant digits. Each result now starts with a summary per metric
  (minimum, maximum and their buckets, average, last value, the
  largest rise between buckets, and the highest single sample, which a
  bucket average would dilute), which answers most questions about a
  spike alone. When `buckets` is omitted the tool uses at most 60
  buckets, scaled to the time range and no narrower than the probe's
  collection interval. A probe with more than 8 metrics returns the
  summary only unless `metrics` names the columns or `series` is true.
  Values are rounded to six significant digits, interval values are
  given in seconds, and a range with no data says so rather than
  listing empty buckets. The web client's analysis flows describe the
  same behaviour.

- Print every time in the `query_metrics`, `get_timeline_events`,
  `get_alert_history` and `recall_memories` MCP tool results in UTC.
  On a server running outside UTC, the bucket, event and alert times
  were printed in the server's local zone under a window given in
  UTC, and a memory's creation time was printed in the local zone with
  a `UTC` suffix.

- Stop the alert, server and query analyses in the web client from
  losing their report. When the model spent its whole output budget on
  reasoning, the analysis showed a blank report with no error; the
  client now retries that request once and otherwise shows an error;
  it also no longer runs a tool call that the output limit cut off.
  When the model wrote its report while still running tools and its
  last reply held only SQL or other fragments, that last reply
  replaced the report; the client now keeps the earlier report.

- List MCP tools in a stable order, sorted by name, from both
  `tools/list` and `GET /api/v1/mcp/tools`. The order used to change
  between requests, so the tool list the web client sends to the LLM
  differed from request to request and prompt caching could not reuse
  it.

- Name the valid values in the `query_metrics` MCP tool's name errors,
  so an assistant can correct its call after one error. The alert
  analysis flow offers `query_metrics` without `list_probes` or
  `describe_probe`, which the errors pointed to. An unknown probe now
  lists the probe names, closest match first; unknown metrics, up to 10
  distinct names with a count of the rest, are reported in one error
  with the probe's metric columns, closest match first; and a metric
  given with a probe prefix, or a probe name given as `probe.metric`,
  shows the accepted form with an example. Alert metric names such as
  `pg_stat_replication.lag_bytes` are computed by the alerter rather
  than stored, and the error now says so. More than 40 valid names are
  cut to the 10 closest, with the total.

- Show where each alert metric's data comes from in the
  `get_alert_rules` and `get_metric_baselines` MCP tools, so an
  assistant analysing an alert queries the right columns first. Alert
  metric names such as `pg_stat_database.deadlocks_delta` look like a
  probe and a column, but the alerter computes them; a new
  `query_metrics_source` column or section gives the probe and columns
  to pass to `query_metrics` (for example `pg_stat_database:deadlocks`),
  a stand-in marked `~`, or `none` when `query_metrics` cannot return
  the value. The `query_metrics` tool's `metrics` parameter and its
  unknown-metric error say the same, in the server and in the web
  client's analysis flows.

- Ship `pool.monitored_max_wait_seconds: 120` in the sample collector
  configuration that the RPM and Debian packages install as
  `/etc/pgedge/ai-dba-collector.yaml`. The default rose from 60 to 120
  seconds in 2.0.0-beta1 (#308), but the sample still set 60, so packaged
  installations kept timing out slow probes after 60 seconds. The
  package manager keeps an existing configuration file that has been
  edited, so set the value by hand on such an installation. (#904)

- Store each `pg_stat_statements` row under the database the statement
  ran in, resolved from its `dbid`, rather than under the database the
  collector read the server-wide view through; on a connection that
  monitors several databases, `database_name` on those rows from
  `GET /api/v1/metrics/query` could name the wrong database. Rows
  stored by earlier collectors keep the name of the database they were
  read through until retention removes them. (#903)

- Answer MCP notifications and client responses over HTTP with
  `202 Accepted` and no body, as the Streamable HTTP transport
  requires. The server previously answered them with `200` and a JSON
  body, which strict clients such as Codex reject, loading no tools.

- Show the event timeline on a pgEdge ColdFront metrics datastore.
  Every timeline request, and the estate and scoped snapshots that
  include it, previously failed with `operator does not exist: json =
  json`, because ColdFront returns the `pg_ident.conf` mappings that
  the timeline compares between snapshots as `json`, which has no
  equality operator; the timeline now compares them as text. (#886)

- Negotiate the MCP protocol version during `initialize`. The server
  supports versions `2025-11-25`, `2025-06-18`, `2025-03-26`, and
  `2024-11-05`; it answers with the requested version when it supports
  that version and with `2025-11-25` otherwise. Over HTTP, the server
  previously always answered `2024-11-05`, and over stdio it echoed any
  version the client sent. The HTTP endpoint now also answers an
  unsupported `MCP-Protocol-Version` header with `400 Bad Request`, a
  JSON-RPC batch with an `Invalid Request` error, and a request whose
  `Origin` header does not match `cors_origin` with `403 Forbidden`.

- Show an error with a Retry button in the web client's cluster
  navigator when the server list fails to load. The navigator
  previously showed "No servers configured", as though no connections
  were registered; the error now stays in place, without being
  re-announced, whilst a retry or the automatic refresh runs. (#890)

- Stop the server's API requests timing out against a pgEdge ColdFront
  datastore. The cluster, connection, alert, blackout, estate and
  timeline requests allowed their datastore queries 10 or 30 seconds,
  which a ColdFront metrics view can exceed on its own the first time a
  connection queries it, so they failed with `context deadline
  exceeded`. On a ColdFront datastore every request now has at least
  two minutes, unless the new `database.query_timeout` server property
  sets a different allowance, which it can do on any datastore. An
  unset `statement_timeout` now defaults to the larger of `30s` and
  that allowance. An explicit shorter non-zero value, such as the `30s`
  that earlier example configuration files carried, is raised to the
  allowance and the server logs a warning at startup; remove the line
  to silence the warning. A value of `0` still disables the timeout,
  and a longer value is kept. (#891)

- Keep `query_datastore` MCP tool results small enough for an
  assistant to read. A page of every `alerts` column could run to
  more than two million characters, almost all of it cached AI
  analysis text. `page_size` now defaults to 50 rows with a maximum
  of 200; a larger value, up to the former maximum of 1000, is
  lowered to 200 with a note rather than refused. When `columns` is
  omitted, text and JSON values longer than 200 characters are cut
  and marked; naming a column returns its values whole, and the
  `aggregate` shape's group keys are never cut. The line
  before the rows now gives the total number of matching rows, and an
  empty page past the end names the last page.

- Return metric baselines from the `get_metric_baselines` MCP tool
  one page at a time, filtered and sorted, so a highest or lowest
  value question takes one small call. The tool returned every
  matching row, so one connection's baselines ran to more than 50,000
  characters. It now returns 100 rows by default and accepts `limit`
  (up to 100) and `offset` arguments, a `period_type` filter (`all`,
  `hourly` or `daily`) and an `order_by` sort (`metric`, `mean_desc`,
  `mean_asc` or `stddev_desc`); the line after the title states how
  many baselines match and which offset holds the next page.

- Return a table listing from the `get_schema_info` MCP tool when more
  than 10 tables match, rather than every column of every table, so a
  call filtered by schema stays small. A schema of 200 tables returned
  more than 200,000 characters in one result; it now returns tables
  100 at a time, with each table's column count, in under 6,000
  characters a page. Columns are returned when 10 or fewer tables
  match, for a named table, or on request with `detail` set to
  `columns` (10 tables a page). The tool accepts a new `table_filter`
  argument that matches part of a table name in any schema, and
  `limit` and `offset` arguments; the line after the scope header
  states how many tables match and which offset holds the next page.
  The listing produced by `compact` now includes the column count.

- Register the `get_blackouts` MCP tool as a grantable privilege. The
  server never registered the tool, so it was refused to every user
  except a superuser, including members of a group granted the tool by
  name or through `All MCP Privileges`, and Ellie did not offer it to
  them. Groups can now be granted the tool like the other alert tools.

- Make the `get_alert_history` MCP tool say when more alerts matched
  than it returned. A summary line under the header now gives the
  number of matching alerts and the `offset` for the next page, or says
  that every matching alert is shown; previously the output ended with
  only a row count, so an assistant could read the newest page as the
  whole history. Alerts that share a trigger time now page in a stable
  order.

- Stop one failing dashboard request from showing the "Disconnected"
  dialog in the web client and logging the user out. Three consecutive
  server or network errors from any requests previously declared the
  connection lost, so a single panel retrying an endpoint that kept
  answering with an error was enough. The client now first checks
  whether the server still answers, and shows the dialog only when it
  does not; otherwise the panel reports its own error and keeps
  retrying. A session that has expired still shows the dialog at
  once. (#872)

- Show an error in the Event Timeline when its events cannot be loaded.
  A failed request previously displayed `No events in this time range`,
  so a failure looked like a range with no events; the pane now reads
  `Failed to load timeline events` with the error, or `Reconnecting…`
  while an automatic retry is pending. (#874)

- Compute the dead tuple ratio in the server dashboard's Database
  Summaries pane over each database's user tables only, as
  `pg_stat_user_tables` does, excluding the `pg_catalog`,
  `information_schema`, and `pg_toast*` schemas. The ratio previously
  included the system catalogs, and the shared catalogs report the
  same counts in every database, so databases with little data of
  their own showed the same ratio. A database with no user tuples now
  shows `0.0%`. (#868)

- Apply the documented datastore defaults to a `database` section in
  the server configuration file. A section that omitted `host`, `port`,
  `database`, or `sslmode` previously left that field empty, so an
  omitted `port` produced a connection to port `0` and the server
  failed to start; the omitted fields now default to `localhost`,
  `5432`, `postgres`, and `prefer`, as they already did when the
  datastore was configured only through the `-db-*` flags. (#860)

- Make the server's user, group, token, privilege, and audit commands,
  such as `-add-user`, exit with `configuration file not found` when
  `-config` names a file that does not exist, as start-up does. They
  previously ran with the default data directory and server secret,
  so a command could write to an `auth.db` the configured server never
  reads. (#861)

- Deliver a new alert to every notification channel when one channel
  is slow. The alerter sent to the channels in turn within one shared
  30-second limit, so a channel that used up the limit left the
  channels after it without a delivery record, and they never received
  the alert. The alerter now sends to all of the channels at the same
  time, each attempt with its own 30-second limit, and records an
  attempt that runs out of time as a failed attempt for the retry
  worker. (#836)

- Stop the alerter from sending the same notification twice. The
  retry worker sent every pending notification that was due without
  claiming it first, so it could send a reminder that the reminder
  worker was still sending, or a new alert whose first attempt had not
  yet recorded its outcome. Each delivery attempt now claims its
  notification for 40 seconds before sending it, and no other attempt
  can claim it whilst that claim lasts; a send that is still running
  when its claim expires can still be repeated by a retry, but its
  late outcome no longer overwrites the retry's. A notification whose
  alert or channel has been deleted is now marked failed rather than
  retried indefinitely. (#866)

- Show the number of client connections across the estate in the
  estate dashboard's Total Connections tile, which showed the number
  of servers. (#833)

- Count only active alerts on the estate's servers in the estate
  dashboard's Active Alerts tile, which stopped at 200 and included
  acknowledged alerts, system alerts and alerts on other servers. (#834)

- Stop the web client's page scrolling behind the dashboard. A chart
  tooltip left near the edge of the window could make the whole page
  scrollable, so scrolling to the end of a dashboard scrolled the
  header and cluster navigator out of view; chart tooltips now also
  close when the dashboard scrolls rather than staying on screen at
  their old position. (#882)

- List the cards in the server dashboard's Database Summaries section
  in database name order. The `/api/v1/metrics/database-summaries`
  endpoint returned the databases in a random order, so the cards
  could move each time the dashboard loaded; it now sorts them by
  name. (#875)

- Correct the server's `-data-dir` help text and the `data_dir`
  comments in the example configuration and installation guides, which
  said the data directory holds conversation history. The directory
  holds the authentication database (`auth.db`); the server stores
  conversations in the PostgreSQL datastore. (#876)

- Make the Database Dashboard's `Dead Tuple Ratio` tile and sparkline
  report the database's ratio from the live and dead tuples totalled
  across its user tables at each sample. The tile previously read the
  latest sample of a single, arbitrary relation, so it could show 0.0%
  for a database with millions of dead tuples. The `dead_tuple_ratio`
  metric of `GET /api/v1/metrics/query` now totals every relation in a
  sample before applying `aggregation=last`, and the endpoint accepts
  `exclude_system_schemas` to leave out `pg_catalog`,
  `information_schema`, and `pg_toast*` relations, as
  `GET /api/v1/metrics/latest` does. (#869)

- Show estate totals in the Transactions and Checkpoints graphs when
  several servers are selected, rather than one line that jumped
  between the servers' values. Commits per second and checkpoint write
  and sync times are summed for each point in time, and the rollback
  percentage is weighted by each server's commit rate. (#837)

- Include active alerts on offline servers in the alert count on the
  estate dashboard's cluster cards, and count a server whose collected
  data is stale as a warning rather than online on the cluster cards,
  the server status chart, the status panel and in the AI overview.
  (#835)

- Refuse unspecified, link-local and cloud metadata addresses when a
  connection or notification channel is saved, as the server, collector
  and alerter already did when connecting, so that a target that could
  never connect fails with an immediate error instead of being saved.
  The check applies whatever `allow_internal_networks` or
  `allowed_hosts` say, and covers host names that resolve to such
  addresses, except a connection host name that `allowed_hosts` lists
  by name, which is not resolved when saved and is refused only when
  the server connects. An update checks a connection's host and
  hostaddr only when they change, so an existing connection can still
  be edited. (#842)

- Make the server verify a monitored connection that has both a `host`
  and a `hostaddr` against the host name, as the collector already
  does. The server connected to the `hostaddr` as though it were the
  host, so with `sslmode=verify-full` it checked the certificate
  against the IP address and sent no TLS server name, and the query
  tools and the MCP tools failed against a certificate that names only
  the host. (#840)

- Make the collector and alerter connect to their datastore when a
  datastore `hostaddr` is configured; previously PostgreSQL refused the
  connection with `unrecognized configuration parameter "hostaddr"`, so
  neither service could start. Both now connect to the `hostaddr`
  address and use `host` for SSL certificate verification, as libpq
  does. (#841)

- Show top queries, and connections grouped by client, on a ColdFront
  datastore whose DuckDB cannot install extensions. Both read the
  client address through a cast to `inet`, which needs DuckDB's `inet`
  extension, so they failed with an `Extension Autoloading Error` when
  that extension was not already installed and
  `duckdb.autoinstall_known_extensions` was off. The server now reads
  the address as text, without needing the extension. (#889)

- Count only the active alerts on the estate's servers in the estate
  dashboard's Alert Distribution chart, which stopped at 200 alerts,
  included acknowledged alerts, system alerts and alerts on other
  servers, and never refreshed; the chart now refreshes with the rest
  of the dashboard. The chart sends one counts request for each batch
  of up to 100 servers, so each batch's severity counts come from one
  snapshot, and a refresh no longer restarts a request that is still
  loading the same servers, which kept the chart loading or showing
  stale counts on a large estate. (#864, #901)

- Store the `pg_stat_statements` statement list once per collection.
  The collector read the server-wide view in every database that has
  the extension installed and stored each statement once for each such
  database, which multiplied the probe's write volume and datastore
  size by the number of those databases; it now reads the view in the
  first database that has the extension. The query detail charts and
  the `query_metrics` tool count each reading once, so they keep their
  history when that database changes and no longer multiply the
  figures stored by earlier releases, and the latest-rows mode of
  `/api/v1/metrics/query` returns each statement's newest reading once
  rather than one reading per database it was read through. (#762)

- Bound the size of a `query_database` MCP tool result. A `SELECT *`
  over wide rows returned more than 200,000 characters at the default
  limit of 100 rows. Values longer than 200 characters are now
  truncated, with a marker giving the full length; a query that
  selects one column reads values of up to 20,000 characters. Output
  stops before the row that would take it past 20,000 characters, and
  a `Result` line after the database name states the rows shown,
  whether more exist, the offset of the next page and how many values
  were truncated. The analysis flows' copy of the tool now accepts
  `limit` and `offset`.

- Make `SHOW` statements work in the `query_database` MCP tool. The
  tool appended `LIMIT` and `OFFSET` to them, which is a syntax error
  for `SHOW`, so `SHOW work_mem` failed with
  `syntax error at or near "LIMIT"`. The tool now runs them unchanged
  and applies `limit` and `offset` to the rows they return, so
  `SHOW ALL` pages as a `SELECT` does.

### Security

- Breaking: [GHSA-8qvf-gm7c-2rg8](https://github.com/pgEdge/ai-dba-workbench/security/advisories/GHSA-8qvf-gm7c-2rg8)
  (High): protect the REST API and the MCP endpoint against cross-site
  request forgery, through which another site could have a signed-in
  user's browser make changes such as creating a superuser account.
  Cookie-authenticated write requests (any method other than `GET`,
  `HEAD` or `OPTIONS`) to the REST API and the MCP endpoint, and every
  request to `POST /api/v1/auth/login`, now require the browser to
  mark them as coming from the web client's own origin or the
  configured `http.cors_origin` (HTTP 403 otherwise), and refuse a
  request body whose `Content-Type` is not `application/json` with
  HTTP 415. Requests that authenticate with an `Authorization: Bearer`
  token are unaffected. Upgrade note: a reverse proxy in front of the
  server must forward the host the browser requested, including any
  port, in `X-Forwarded-Host` or `Host`, and the scheme in
  `X-Forwarded-Proto`; otherwise browser writes over plain HTTP are
  refused with HTTP 403. The bundled Nginx configurations now send
  `X-Forwarded-Host`; a login script that posts without
  `Content-Type: application/json` must add it.

- [GHSA-xr2f-26wx-pwqv](https://github.com/pgEdge/ai-dba-workbench/security/advisories/GHSA-xr2f-26wx-pwqv)
  (High): refuse more functions that run SQL given to them as text in
  the read-only checks that the server applies to the query endpoint
  and the MCP query tools, starting with the `tablefunc` extension's
  `crosstab` and `connectby` functions, which the checks let through.
  The documentation now describes these checks as guardrails against
  accidental writes rather than a security boundary, and recommends
  restricting the privileges of the database role that each monitored
  connection uses; see
  [Restricting What the Monitoring Role Can Do](admin-guide/monitored-database-privileges.md#restricting-what-the-monitoring-role-can-do).
  `SECURITY.md` now explains that a way round the read-only checks is
  fixed as hardening, without a security advisory, unless it also gets
  past correctly configured database privileges. Because PostgreSQL can
  read `name.function` as a call to `function`, the checks also count as
  a write any query that names a qualified table or column whose name
  matches, or starts like, one of these functions; the `query_database`
  tool refuses such a query.

- Breaking: [GHSA-6x6c-j5g5-73r4](https://github.com/pgEdge/ai-dba-workbench/security/advisories/GHSA-6x6c-j5g5-73r4)
  (High): stop the server and the collector authenticating to
  monitored hosts with the service account's default PostgreSQL
  client certificate and password. A connection that did not set its
  own `ssl_cert_path` and `ssl_key_path` fell back to
  `~/.postgresql/postgresql.crt` and `postgresql.key` (or `PGSSLCERT`,
  `PGSSLKEY` and a `PGSERVICE` entry), and one with no stored password
  fell back to `PGPASSWORD`, a `PGSERVICE` entry or the service
  account's `~/.pgpass`, which is looked up by the connection's host
  whilst the connection dials its `hostaddr`. A user who can manage
  connections could therefore have the Workbench send that
  certificate, or a password meant for another server, to a host of
  their choosing. A monitored connection now presents a client
  certificate only when it names both files itself, and the server
  refuses a connection that names only one of them; it sends the
  password stored on the connection, or an empty password when none
  is stored. Existing connections may break: a monitored connection
  that relied on `.pgpass`, `PGPASSFILE`, `PGPASSWORD` or `PGSERVICE`
  for its password stops authenticating, and no configuration option
  restores the old behaviour. Store the password on each such
  connection before upgrading, as
  [Connection Management](admin-guide/connections.md) describes. The
  datastore connection is unchanged.

- [GHSA-hp5h-3xwq-cj77](https://github.com/pgEdge/ai-dba-workbench/security/advisories/GHSA-hp5h-3xwq-cj77)
  (Medium): stop `POST /api/v1/connections/{id}/query` reading a whole
  result into server memory. The 500-row limit was a `LIMIT` appended
  on the same line as the statement, which a trailing `--` comment
  swallowed, which was skipped whenever the word `LIMIT` appeared
  anywhere (such as in a subquery, when every row was also returned),
  and which `TABLE` and `VALUES` statements never received; every row
  was read before the result was cut. The endpoint now stops reading
  after 501 rows for every statement that returns rows and stops the
  statement there, and places any appended `LIMIT` on its own line. A
  statement still sending rows when it is stopped loses its
  connection, so the statements after it in the same request are
  reported as not run. The query plan viewer adds a closing line to a
  text plan that was cut short at that limit.

- [GHSA-3q79-mhp9-2pq2](https://github.com/pgEdge/ai-dba-workbench/security/advisories/GHSA-3q79-mhp9-2pq2)
  (Medium): stop a successful password login clearing the client
  address's count of failed login attempts. Anyone holding a valid
  account could interleave their own logins with password guesses
  against other accounts, so the per-address failure limit (by default
  10 failures in 15 minutes) never tripped; failures now expire only
  when the rate-limit window passes. OIDC logins were not affected.
  Behind a reverse proxy, `http.trusted_proxies` must be set so that
  clients do not share one failure count; the server now warns at
  start-up when password login is enabled and the list is empty.

- [GHSA-c876-6f62-6xxp](https://github.com/pgEdge/ai-dba-workbench/security/advisories/GHSA-c876-6f62-6xxp)
  (Medium): stop the `count_rows` MCP tool's `where` argument reading
  other tables. The argument accepted subqueries, set operations such as
  `UNION`, and functions that read a table or run a query given as text,
  for example `table_to_xml()` and `query_to_xml()`, so a user granted
  `count_rows` but not `query_database` could read any other table that
  the connection's role can read. The argument now accepts only a simple
  predicate over the named table, rejecting `SELECT`, `TABLE`,
  `EXISTS`, set operations and trailing clauses such as `ORDER BY` and
  `LIMIT`; it may call only an allow-list of plain string, numeric,
  date and time, array, JSON, text search, range and network
  functions, cast only to an allow-list of built-in base types, and
  qualify a name only when it is one of the table's own columns;
  anything more needs `query_database`. The tool also refuses
  relations in `pg_catalog`, `information_schema`, other `pg_` schemas
  and those that belong to an extension, and returns only the SQLSTATE
  of a database error, since the message can quote a row's value. An
  unquoted column named `fetch` must now be written as `"fetch"`, and
  a filter that uses field selection such as `(x).field` or a function
  outside the allow-list is refused.

- [GHSA-gj3p-3mhc-8gr4](https://github.com/pgEdge/ai-dba-workbench/security/advisories/GHSA-gj3p-3mhc-8gr4)
  (Medium): stop connection errors revealing which hosts and ports the
  collector and server can reach. When the collector could not connect
  to a monitored server it stored the driver's full error, which the
  cluster and topology views, `list_connections` and connection alerts
  returned, and an MCP session on a selected connection, the query
  endpoints and the MCP query tools could report similar detail; that
  error names the address and tells a refused connection from a
  timeout, a TLS failure or a failed password, so a user who could
  save a connection could use it to probe the network. Each now
  reports only a generic message such as `unable to connect to the
  database server` or `Failed to establish database connection`,
  including when a probe runs out of time before it connects, and a
  connect that times out during a query is reported as a connection
  error rather than as a query timeout. The collector records a failed
  connection no sooner than sixteen seconds after the probe started, so
  the time at which the message appears no longer shows whether the
  port refused the connection or did not answer; the collector abandons
  a host name lookup after five seconds, so set the connection's
  `hostaddr` for a name whose DNS server answers more slowly; when a
  host name resolves to more than one address, the collector now
  connects to the first address only, so set the connection's
  `hostaddr` where another address should be used. A collector schema
  migration replaces the error text already stored for connections and
  in the description of every connection alert, whether active,
  acknowledged or cleared, and discards any AI analysis cached for those
  alerts. The collector no longer changes a connection's `updated_at`
  time when it records or clears a connection error. This removes the
  cause from the web client and from alerts, so administrators should
  look in the collector log, or the server log for the server's own
  connections, for the reason a connection fails.

- [GHSA-j8cf-xq32-w83c](https://github.com/pgEdge/ai-dba-workbench/security/advisories/GHSA-j8cf-xq32-w83c)
  (Medium): make an email channel's Use TLS setting require encryption
  on every port. On a port other than 465, the alerter and the server's
  test send used STARTTLS only when the SMTP server offered it, and
  otherwise sent the message unencrypted, along with the credentials
  when the server was on a loopback address. They now fail the
  delivery when the server does not offer STARTTLS or the upgrade
  fails, including to a relay on a loopback address. With Use TLS off,
  STARTTLS is still used when offered. Before upgrading, check email
  channels against the upgrade note in
  [Configuring Email Channels](admin-guide/notification-channels/email.md#use-tls-and-starttls),
  because a channel that delivered before may now fail by design
  rather than through an alerter fault.

- [GHSA-8r4m-xjrg-xgc5](https://github.com/pgEdge/ai-dba-workbench/security/advisories/GHSA-8r4m-xjrg-xgc5)
  (Low): stop login attempts stalling authenticated requests. The
  server held its authentication store's lock whilst bcrypt checked
  each submitted password, including for unknown usernames, so a
  stream of unauthenticated login attempts made every authenticated
  request wait and processed logins one at a time. The password is
  now checked with the lock released, and the lock is taken again
  only to record a failed attempt, apply lockout, or confirm that the
  account is unchanged before creating the session; creating a user,
  changing a password, and provisioning or unlinking a federated
  account also hash before taking the lock.

- [GHSA-mvhj-gj2c-wjr2](https://github.com/pgEdge/ai-dba-workbench/security/advisories/GHSA-mvhj-gj2c-wjr2)
  (Low): refuse the Azure WireServer address, `168.63.129.16`, as a
  target for monitored connections, notification deliveries and test
  sends, whatever `allow_internal_networks` or `allowed_hosts` says.
  The address is public, so it passed the internal network check; it
  now joins the always-refused cloud metadata addresses, together with
  the IPv6 forms that embed it.

- Build with, and require, Go 1.26.12 in place of Go 1.26.11, picking
  up the security fixes in that release to the `mime`,
  `mime/multipart` and `net/http` packages, and update
  `github.com/jackc/pgx/v5` from 5.12.0 to 5.13.0, which fixes a panic
  in `Rows.Values` when a server sends a row with fewer values than it
  declared fields
  ([GHSA-w9rp-vfrh-q8vv](https://github.com/jackc/pgx/security/advisories/GHSA-w9rp-vfrh-q8vv));
  the server and collector read results from monitored servers with
  that function. The other Go modules, including `golang.org/x/crypto`
  v0.62.0 and `github.com/coreos/go-oidc/v3` v3.22.0, and the web
  client's Node.js dependencies also take minor and patch updates.
  (#992)

- Send SMTP credentials without TLS only when the address the alerter
  or the server's test send actually connected to is a loopback
  address, rather than whenever the SMTP host is named `localhost`,
  `127.0.0.1` or `::1`; a host named `localhost` that resolves
  elsewhere no longer receives the credentials in the clear, whilst a
  local relay reached on any loopback address still works without
  TLS. (#843)

- Check the supplied password against the stored hash on a failed
  login for a disabled account, including one locked out after too
  many failed attempts, rather than returning before any comparison;
  this removes the large timing difference that showed the account
  existed but was disabled. (#851)

- Bound the connect to a monitored server at 10 seconds on the query,
  query validation and database list endpoints and in the MCP tools,
  and hold any failed connect until the 10 seconds have passed, so
  that a refused port and a filtered port take the same time to
  report and the reply time no longer serves as a port scan. The MCP
  tools and resources now report every failed connect to the selected
  connection with the same fixed message, which no longer names the
  cause. A wrong host or port therefore takes 10 seconds to report.
  (#850)

- Run alert analysis only with its offered tools and declared
  arguments, pinned to the alerted connection, and to the alerted
  database for tools that take a database name, so an analysis saved
  from now on cannot carry another connection's data to users who can
  see the alert. (#988)

## [2.0.0-beta1] - 2026-11-12

!!! warning "Breaking changes"

    This release contains breaking changes, migrates the datastore and
    the authentication database forward only, and must be upgraded in a
    fixed order. Before upgrading from release 1.0.0, read
    [Upgrading to 2.0.0](admin-guide/upgrading-to-2.0.md).

### Added

- Publish Debian and RPM packages for the server, collector, alerter
  and web client, for amd64 and arm64, on Ubuntu 22.04, 24.04 and
  26.04, Debian 12 and 13, and AlmaLinux 9 and 10. The service
  packages install systemd units, and the web client package ships an
  Nginx configuration. (#298, #338, #452)

- Limit how many AI Overview summaries each user can cause the server
  to generate, so that a script in a loop or a browser tab that keeps
  reconnecting cannot run up the bill on the LLM account (#822). A user
  over the limit is served the cached summary for the scope, even if it
  is stale, or an HTTP 429 response with a `Retry-After` header when
  none is cached, in which case the AI Overview card says how long to
  wait; forced refreshes are throttled per user. The new
  `llm.rate_limit.overview` settings default to 60 generations an hour
  with a burst of 20, and one forced refresh every 30 seconds.

- Add a `-health-check host:port` flag to `ai-dba-server`, which checks
  that a listener accepts TCP connections at the address and exits.
  The example Docker Compose files now use it for the server's health
  check.

- Refuse a Debian or RPM package upgrade whose installed server
  configuration the new server would refuse at start-up (#784). A new
  `pgedge-ai-dba-upgrade-check` package, which every other package of
  the suite requires before installation, checks
  `/etc/pgedge/ai-dba-server.yaml` with the new server before any
  installed files are replaced; on failure the upgrade stops with the
  server's error, and the installed version stays in place and keeps
  running. The check is skipped on a fresh installation, and protects
  upgrades from this release onwards; release 1.0.0 predates federated
  login, so an upgrade from 1.0.0 cannot meet the trusted proxy rule.
  Unattended upgrades through `unattended-upgrades` or `dnf-automatic`
  fail on every run until the configuration is corrected, and on
  Debian and Ubuntu the first upgrade needs `apt upgrade` or
  `apt-get dist-upgrade`, since `apt-get upgrade` keeps back an upgrade
  that adds a package. The new `ai-dba-server -check-config` flag runs
  the same check by hand. See the
  [Upgrading the Workbench](admin-guide/upgrading.md) page.

- Add column sorting and a query-text filter to the Top Queries section
  of the Server Dashboard and the Database Dashboard (#757). Clicking
  the Calls, Total Time, Mean Time or Rows header sorts the list by
  that column, largest first, and clicking the same header again
  reverses the order; the default remains Total Time, largest first.
  A Filter queries field in the section header keeps only the queries
  whose text contains the term, ignoring case. Sorting and filtering
  apply across the whole result set, and either change returns the
  section to its first page. The `GET /api/v1/metrics/top-queries`
  endpoint gained an optional `query_text` parameter, a plain
  substring of at most 1,000 characters matched against the statement
  text with passwords masked; a longer term, or one that is not valid
  UTF-8 or contains a NUL character, returns status 400.

- Compare a metric with its anomaly baselines on the server
  dashboard (#348). The new Baseline comparison section plots a
  baselined metric against the band of normal values (the baseline
  mean plus or minus 2, 3 or 4 standard deviations) that the
  alerter's tier 1 detection uses, with a choice of baseline model
  (as scored, day of week, hour of day or overall), faded stretches
  where a baseline is not yet warm, solid markers for points that
  raised an anomaly alert and hollow markers for points outside the
  band with no alert. An alert raised before the window covers the
  points up to where it cleared, and hourly metrics include the hour
  that contains the window start. The server provides the data
  through the new `GET /api/v1/metrics/anomaly-comparison` and
  `GET /api/v1/metrics/anomaly-comparison/metrics` endpoints, and
  scores with the alerter's own code, which moved to the shared
  `pkg/anomaly` package together with the baselined metrics'
  historical queries. The alerter now publishes its effective scoring
  settings to the new `alerter_settings.tier1_scoring` column
  (collector schema migration 31) when it starts and when it reloads
  its configuration; until it does, the view uses the default
  settings and says so. Upgrade the collector before, or together
  with, the alerter; an alerter upgraded first logs a warning that
  it could not publish its settings. The `GET
  /api/v1/metrics/baselines` endpoint also accepts the new
  `period_type` and `database_name` parameters, and `GET
  /api/v1/alerts` accepts the new `active_start` and `active_end`
  parameters, which return the alerts active at any instant in a
  range.

- Configure reasoning effort, prompt caching and extra request body
  fields for LLM requests (#726). The server's `llm` section, and
  each of the alerter's `llm.openai`, `llm.anthropic`, `llm.gemini`
  and `llm.ollama` sections, accept `reasoning_effort` (`none`,
  `minimal`, `low`, `medium`, `high`, `xhigh` or `max`),
  `prompt_caching` (`auto` or `off`) and `extra_body`, a mapping of
  fields added to each request the `openai` provider sends, for
  options such as an OpenAI-compatible gateway's. With
  `prompt_caching: auto`, Anthropic caches the tool list, the system
  prompt and the conversation, so each step of an Ask Ellie tool loop
  reads them from the cache; in the alerter it caches the
  classification system prompt. All three are unset by default,
  leaving requests as they were. An unknown value, `stream` in
  `extra_body`, or an `extra_body` value that cannot be sent as JSON
  stops the server or alerter from starting, and the alerter rejects
  a reload that contains one; changing a setting takes a restart.

- Store metrics in pgEdge ColdFront (#755). The new collector option
  `use_coldfront_for_metrics` (default `false`), or the
  `-use-coldfront-for-metrics` flag, creates each `metrics.*` table as
  a PostgreSQL view over an Apache Iceberg table on object storage;
  the server and alerter need no setting. The datastore needs
  ColdFront 1.0.0-beta3 or later, prepared before the collector's
  first start; the operator must schedule ColdFront's compactor, and
  an existing datastore cannot switch between storage modes. The
  [Storing Metrics in pgEdge ColdFront](configuration/collector/coldfront-metrics.md)
  page describes the prerequisites, the setup and every difference
  from a standard datastore.

- Classify tier 3 anomaly candidates with an optional decision
  model (#626). The new `llm.decision_provider` option selects
  `typesafe` (the TypeSafe Jev models, configured in the new
  `llm.typesafe` section with `api_key_file`, `base_url` and
  `decision_model`, default `jev-latest`) or `openai` (the
  OpenAI Decisions API, with the new
  `llm.openai.decision_model` option, default `gpt-6-luna`);
  leaving it empty, `none` or `disabled` keeps the existing
  behaviour. The decision model returns the probability that a
  candidate is a real issue, and tier 3 suppresses the candidate
  when one minus that probability reaches the new
  `anomaly.tier3.decision_suppress_threshold` option (default
  0.5). Any decision model failure falls back to the reasoning
  model for that candidate, or raises the alert when no
  reasoning provider is configured; re-evaluation of
  acknowledged alerts still uses the reasoning model. A failing
  decision provider raises its own `Tier 3 decision` provider
  health system alert. Collector schema migrations 22 and 23
  add the `tier3_source` and `tier3_model` columns to
  `anomaly_candidates`, recording which kind of model, and which
  model, decided each candidate; upgrade the collector before,
  or together with, the alerter. An alerter upgraded first logs
  `ERROR: Failed to get anomaly candidates` once each cycle and
  raises no anomaly alerts, and its queued candidates expire
  unprocessed after two and a half hours. Changing the decision
  provider takes an alerter restart. In a
  [spike](https://github.com/pgEdge/ai-dba-workbench/issues/626#issuecomment-6187170285)
  on 150 real candidates, the Jev model agreed with the stored
  reasoning-model decisions 89% of the time, at about a fiftieth
  of the cost, at October 2026 prices, and a fifteenth of the
  median latency of Claude Haiku 4.5, so `typesafe` is the
  recommended provider.

- Explain why an anomaly alert was raised (#626). Anomaly alerts
  in the status panel have a "Why was this flagged?" button that
  shows the reasoning behind the tier 3 decision, served by the
  new `GET /api/v1/alerts/reasoning` endpoint. A reasoning model
  verdict returns the model's stored reasoning. A decision model
  verdict carries no explanation, so the first request asks the
  LLM configured in the server's `llm` section to write one from
  the alert's stored data, and stores it in the alert's
  `anomaly_details` under `tier3_reasoning` for later requests.
  Without a server LLM, a decision model verdict has no
  explanation. Any user who can see an alert can view, and so
  trigger generation of, its reasoning. Logging out now also
  clears the client's cached query analyses and SQL validation
  results, as well as the cached reasoning, so the next user to
  log in on the same browser cannot see them.

- Add the `describe_datastore` MCP tool, which lists the sources
  that `query_datastore` can read, with each source's kind, time
  column and scoping rule, and describes one source's columns
  (#566). The new `builtins.tools.describe_datastore` option
  switches the tool off, the tool is a grantable MCP privilege that
  anyone holding `query_datastore` also has, and Ellie can call the
  tool.

- Add a Run button to SQL code blocks in Ellie's chat
  replies (#623). The query runs on the connection named by
  a leading `-- connection_id: N` comment when the reply's
  tool calls used that server, or on the single server and
  database that the reply's tool calls used; when the
  target is unclear the block shows a server selector
  instead. Results appear inline and are not sent back to
  Ellie. SQL with placeholders is labelled a template with
  no Run button; besides `$1`, this now covers `<name>`,
  `{{name}}`, `${name}` and `:name` placeholders in every
  view. The write confirmation prompt now names the server
  and database the statements will run on.

- Raise a system alert when anomaly detection is degraded by
  a failing embedding or reasoning provider (#582). The
  alerter counts consecutive failures for each tier (tier 2
  embeddings, tier 3 classification and re-evaluation) and
  provider, treating a tier 3 or re-evaluation response that
  holds no decision the alerter can parse as a failure
  (#594), and raises one warning alert for the tier and
  provider when the count reaches the new
  `anomaly.provider_health.failure_threshold` option
  (default 3), or at once when the embedding or reasoning
  provider fails the new startup health check. The alert is also
  raised for a provider that fails a steady share of its calls
  without failing consecutively (#593): the new
  `anomaly.provider_health.failure_rate` (default 0.3) and
  `anomaly.provider_health.failure_rate_window` (default 20) options
  raise it once that share of the last window of calls has failed,
  and keep it open until fewer have. The alert
  names the provider, the model, the failure count and the
  last error, clears on the next successful call to the
  provider (from either tier 3 or re-evaluation for the
  reasoning provider), is not raised again within five
  minutes of clearing, and goes to the estate default
  notification channels. System alerts use the new `system` alert type
  and have no connection, which collector schema migration
  19 allows; every user and API token with alert access sees
  them, the REST API reports a `null` `connection_id` for
  them, and `GET /api/v1/alerts/counts` gains a `system`
  total. Acknowledging or restoring a system alert requires
  a superuser or the `manage_alert_rules` admin permission,
  bounded by an API token's admin scope, and the server
  refuses to save AI analysis on a system alert with a 400
  response. The web client lists system alerts on the estate
  view with an "AI DBA Workbench" source label and a
  "System" type chip in place of a server name, offers no AI
  analysis for them, since they concern no monitored
  connection, and shows their acknowledge and restore
  actions only to a superuser or a holder of
  `manage_alert_rules`.

- Add the `probe_unavailable` built-in alert rule, which reports a
  probe that had been collecting and has stopped being available, for
  example because an extension, a privilege or the connection has
  gone (#512). Collector schema migration 16 seeds the rule in the
  `availability` category on the new `probe_available` metric, which
  reads 0 whilst the probe is unavailable and 1 whilst it collects, at
  warning severity and enabled by default. The rule fires only for a
  probe that has collected at least once, so a probe whose extension
  was never installed never raises one. The alert clears when the
  probe collects again, or when an operator disables the probe, stops
  monitoring the connection or removes the availability row. A held
  `metric_staleness` alert and a `probe_unavailable` alert may be
  active on the same probe at once, and per-connection threshold
  overrides, blackouts and the alert cooldown apply to the new rule as
  they do to `metric_staleness`.

- Add federated login through an OpenID Connect identity
  provider, configured in the new `http.auth.oidc` section
  and offered as a second button on the login page. The
  Workbench discovers the provider at start-up, runs an
  authorisation code flow with PKCE, matches the account on
  the issuer and `sub` claim, and can provision an account on
  first login. Provider groups map onto Workbench groups
  through `group_map`, and `superuser_group` names one
  provider group that confers superuser; both are reconciled
  at each login, and a group the map does not name is left
  alone. Access may be restricted with
  `allowed_email_domains`, which matches exact domains and
  requires the provider to have verified the address.
  Authorisation is otherwise unchanged, and service-account
  API tokens remain the mechanism for MCP clients. Local
  username and password login is unaffected and stays on
  unless `http.auth.local.enabled` is set to `false`. The new
  Single Sign-On page in the Administrator's Guide covers the
  configuration, provider registration and the operational
  limits, including the need for `http.trusted_proxies`, the
  username rule the chosen claim has to satisfy, and why a
  local break-glass administrator should be kept. The server
  warns at start-up when federated login is enabled without a
  trusted proxy list, when `superuser_group` is set, and it
  names the host that `redirect_url` sends authorisation codes
  to, so that a typo there is caught before the first login
  fails. A federated session ends when the identity provider
  stops vouching for the user: the login requests the
  `offline_access` scope, the session expires with its ID token,
  and the server then redeems the provider's refresh token,
  ending the session if the provider refuses, or in any case 24
  hours after the login; a refresh also reconciles the mapped
  groups and superuser flag when the new ID token carries the
  groups claim. The `auth_params` option appends extra
  parameters to the authorisation request, such as the
  `access_type: offline` Google needs before it issues a refresh
  token, and `allow_api_tokens`, `false` by default, decides
  whether a federated account may own API tokens (#742). The
  `provision_users`, `allowed_email_domains`, `superuser_group`,
  `group_map` and `button_label` options, and switching federated
  login off, take effect on a `SIGHUP` reload, whilst the
  provider connection settings need a restart (#484). The server
  refuses to start with federated login enabled, an `https`
  `redirect_url`, `http.tls.enabled` set to `false` and no
  `http.trusted_proxies`, unless
  `http.auth.oidc.allow_unprefixed_state_cookie` is set to
  `true` (#506). The API, the `-list-users` command and the
  Users page of the Administration console show whether each
  account signs in locally or through the provider, through the
  new `auth_source` and `auth_issuer` fields, an
  `Authentication` column and a `Federated` chip (#483). The
  authentication database schema moves to version
  4 on the first start after upgrading, adding an
  `auth_source` and an `external_subject` column to `users`;
  every existing installation runs that migration, and the
  database cannot afterwards be opened by an older server.
  (#261)

- Add `-link-oidc-user` and `-unlink-oidc-user` commands to
  the server, which attach an existing account to an identity
  provider subject and detach it again. Linking is how an
  account is reached by a federated login where
  `http.auth.oidc.provision_users` is left at its default of
  `false`: the operator reads the issuer and subject from the
  refused login's server log line, which now quotes both and
  spells out the command, and links the pre-created account.
  Moving an account that is already linked requires the
  `-relink` flag, and a service account cannot be linked at
  all. Where `http.auth.oidc.allow_api_tokens` is on, linking
  leaves the account's existing API tokens working at full
  privilege, so an operator tightening an account's
  authentication has to remove them with `-remove-token`
  themselves. Unlinking returns the account to
  local authentication, replaces its password hash with an
  unusable one and revokes its API tokens, so the account is
  reachable by nothing until a password is set with
  `-update-user`; `-restore-password`
  converts the account back to local login instead, keeping
  both the password it held before it was linked and its
  tokens. Neither command ends a browser session the running
  server has already issued, because sessions live in that
  server's memory and the command runs in its own process, so
  offboarding means unlinking and then disabling the account
  with `-disable-user`, which the server honours from the next
  request onward. Note that linking an existing account hands
  its mapped group membership, and its superuser flag wherever
  `superuser_group` is configured, to the identity provider
  from the next federated login onward,
  which is why the local break-glass administrator should not
  be linked. (#261)

- Add a `-group-description` CLI flag that sets a group's
  description when creating it with `-add-group`, matching the
  description support already available in the web console. (#301)

- Add a `-list-members` CLI flag to the server, which lists the
  members of the group named with `-group`, including both member
  users and nested member groups. (#303)

- Add pagination and database filtering to the Top Queries panel on
  the server dashboard. The panel footer now provides a page size
  selector offering 10, 20, 50, or 100 rows, defaulting to 20, along
  with previous and next controls and a "Showing X-Y of Z"
  indicator, so users can page beyond the first rows. The panel
  header shows a database filter when the connection monitors more
  than one database; the filter defaults to "All databases". The
  `GET /api/v1/metrics/top-queries` endpoint gained the `offset` and
  `database_name` query parameters, and now returns an
  `X-Total-Count` response header that reports the total number of
  matching rows; the JSON response body is unchanged. (#335)

- Add a custom time range to the monitoring dashboards and the
  event timeline, alongside the existing `1h`, `6h`, `24h`, `7d`,
  and `30d` presets. The new Custom option opens a picker with
  From and To fields, so that the graphs can be lined up with a
  known incident window rather than a rolling window ending at
  the present moment.
  The `/api/v1/metrics/query` endpoint now accepts
  `time_range=custom` together with RFC 3339 `time_start` and
  `time_end` parameters. The server rejects a span longer than
  366 days and a start at or after the present moment, and it
  clamps an end in the future to the present moment, since a
  picker set to the current day routinely overshoots by a few
  minutes. The `/api/v1/timeline/events` endpoint applies the
  same rules to its `start_time` and `end_time` parameters, and
  the picker applies them too, keeping Apply disabled and naming
  the rule that failed.
  Auto-refresh is suspended whilst a custom window is active,
  because re-fetching a fixed historical window returns identical
  data on every poll; the selector shows a pause indicator, and
  refreshes resume as soon as the user returns to a preset. The
  window is held in memory only, so it is neither persisted nor
  reflected in the page URL, and a reload returns to the last
  preset.
  The time-series charts honour the dashboard window, including
  the charts on the query detail overlay, whilst the event
  timeline honours the independent window set on its own control. (#345)

- Add a Connections section to the server dashboard, which groups
  the server's client connections by database user, client address,
  or database, and breaks each group down into total, active, idle,
  idle in transaction, and other backend states. The counts come
  from the most recent `pg_stat_activity` snapshot within the
  selected time range, and the By Client tab also shows the
  reverse-resolved client hostname where the server recorded one.
  A new `GET /api/v1/metrics/connection-groups` endpoint serves the
  section, returning at most 200 groups alongside a `total_groups`
  count so that a truncated response can be recognised, and it
  honours a custom time range through the same `time_start` and
  `time_end` parameters as the metrics query endpoint. (#346)

- Add an `llm.max_tokens` setting to the alerter, which caps the
  output tokens of a reasoning call. The cap applies to tier 3
  anomaly classification and to acknowledged-alert re-evaluation.
  The setting defaults to `4096` tokens and replaces a hardcoded
  500-token limit. A reasoning model could consume that smaller
  limit entirely on its thinking block, leaving no room for the
  classification verdict. A value of zero or less selects the
  default. (#399)

- Add a `_delta` derived metric to the metrics query API
  (`GET /api/v1/metrics/query`). A metric named `<column>_delta`
  reports the increase of a cumulative counter within each time
  bucket, which suits a bar chart of rare events such as checkpoints;
  a bucket containing no sample reports zero, a connection with no
  samples in the window returns no data points, and the `aggregation`
  parameter does not apply. The `_per_sec` and `_delta` forms compute
  the change of each monitored entity's counter separately before
  adding them together, so a network interface or database that
  appears or disappears between samples no longer produces a spike or
  a stale value, and the sample before the window is only used when
  it is recent enough not to inflate the first bucket. (#400)

- Add per-query detail to the query drill-down on the object
  dashboard. The drill-down now shows minimum and maximum execution
  time as the "Min Time (All Time)" and "Max Time (All Time)" KPI
  tiles, which report lifetime figures because `pg_stat_statements`
  cannot recover an extreme for a narrower window. The drill-down also
  shows the database role that ran the query beside the query text,
  and displays "Unknown" when the role cannot be resolved. The API
  gained a `GET /api/v1/metrics/query-stats` endpoint that returns the
  period-scoped average execution time for a single query, for a
  preset or a custom time window and optionally restricted to one
  database, and the `username`, `min_exec_time`, and `max_exec_time`
  fields on `GET /api/v1/metrics/top-queries` rows. The `queryid`
  parameter of that endpoint and of the new one must now be a 64-bit
  integer; any other value is rejected with a `400` instead of
  matching nothing. (#350)

- Add `_pct` and `_sessions` derived metrics to the metrics query
  API (`GET /api/v1/metrics/query`). A metric named `<column>_pct`
  reports the share of wall-clock time that a cumulative millisecond
  column such as `blk_read_time` advanced by, and `<column>_sessions`
  reports the average number of sessions in a state from the
  `session_time`, `active_time` and `idle_in_transaction_time` columns
  of `pg_stat_database`. Each series in the response now carries a
  `unit` field (`/s`, `ms`, `%`, `sessions` or empty). The collector
  records `pg_stat_statements_info.stats_reset` in a new
  `stats_reset` column of the `pg_stat_statements` probe where the
  extension is version 1.9 or later, as shipped with PostgreSQL 14;
  the column is added by collector schema migration 10. (#402)

- Add client attribution to the query drill-down on the object
  dashboard, which now shows a Last Observed Client value beside
  the Database User value. The value names the client last seen
  running the statement, as "hostname (address)" where the
  monitored server resolved a hostname, and as "local" where
  that client connected over a Unix-domain socket on the
  database host. The client is attributed per database and role
  as well as per query identifier, so a query in one database is
  never credited to a client that only ever connected to
  another. The collector's `pg_stat_activity` probe collects the
  `query_id` column to support this, added to
  `metrics.pg_stat_activity` by schema migration 12, and the rows
  returned by
  `GET /api/v1/metrics/top-queries` gained the nullable
  `client_addr`, `client_hostname`, and `client_observed_at`
  fields. The attribution is best effort, because
  `pg_stat_activity` is sampled periodically: a client is captured
  only for statements that were in flight when a sample was taken,
  and the value names the client seen most recently rather than
  the only one that ran the query; `client_observed_at` is null
  exactly when no sample ever caught the query in flight, which
  is the field to test for that case. Nothing is attributed on
  PostgreSQL releases before 14 or on servers that run with
  `compute_query_id` off, where the drill-down reads "Not
  observed", so operators who want the attribution should enable
  `compute_query_id` on each monitored server. (#384)

- Add an estimated available memory figure to the memory metrics.
  The collector schema migration 13 adds an `available_memory`
  column to `metrics.pg_sys_memory_info`, and the
  `pg_sys_memory_info` probe populates the column with free memory
  plus cached memory, storing NULL whenever either input is
  missing. The Memory Usage chart on the server dashboard plots the
  figure as a fourth series, "Available (est.)", alongside Used,
  Free and Cached, and the memory KPI tile keeps the usage
  percentage as its headline and shows the available figure as a
  secondary line. The value is an estimate rather than the kernel's
  `MemAvailable`, which the `system_stats` extension has never
  exposed; free memory alone reports `MemFree`, which counts only
  memory that is entirely unused, whilst the estimate also counts
  reclaimable page cache, and the estimate runs high on a host with
  a large non-reclaimable slab or a largely dirty page cache. (#429)

- Add Telegram as a notification channel type, alongside the
  existing email, Slack, Mattermost and webhook channels. A
  Telegram channel delivers through the Bot API rather than an
  incoming webhook, so it stores a bot token, encrypted with the
  server secret and never returned by the API, together with a
  chat ID that is either a numeric ID or an `@channelusername`.
  The create and update endpoints accept the `telegram_bot_token`
  and `telegram_chat_id` fields, a response reports
  `telegram_bot_token_set` in place of the token, and
  `POST /api/v1/notification-channels/{id}/test` sends a test
  message to the configured chat. Notifications are sent with the
  `sendMessage` method in HTML parse mode, so a Telegram template
  renders the message text rather than a JSON body. A message beyond
  Telegram's 4096-character limit is truncated without cutting an HTML
  entity or an opening tag in half, and a message Telegram refuses to
  parse is sent once more with no parse mode, so a template with
  broken markup delivers the alert as plain text rather than losing
  it. The admin panel gains a Telegram Channels tab, and collector
  schema migration 14 adds the `telegram_bot_token_encrypted` and
  `telegram_chat_id` columns to `notification_channels`. (#475)

- Add an audit log for RBAC changes (#65). Every create, update,
  delete, enable, disable, grant, revoke and scope change on users,
  tokens, groups and permissions is recorded with the acting user,
  token or CLI user, the client address, and the before and after
  state, together with refused requests. The group, superuser and
  account changes a federated login makes, and the
  `-link-oidc-user` and `-unlink-oidc-user` commands, are recorded
  too (#743, #748). Superusers can read the log from the new Audit
  Log tab in the admin panel, from `GET /api/v1/rbac/audit`, or with
  the `-list-audit` server flag. Repeated denials and failures are
  coalesced into one event per minute carrying a
  `details.repeat_count`, so a client retrying a refused request
  cannot flood the log. The log is a tamper-evident hash chain keyed
  by the server secret, which `-verify-audit-log` checks: it exits
  with status 3 when the secret appears to be wrong or rotated, 2
  when events have been altered or deleted, and 1 for any other
  failure. `-rechain-audit-log` re-anchors a log that no longer
  verifies, such as one written partly under a previous server
  secret. Retention is controlled by the new
  `http.auth.audit_retention_days` setting, which defaults to 90
  days. Every server command-line subcommand now needs the server
  secret file, as described under Changed.

- Add a Top Queries section to the Database Dashboard, listing the
  slowest statements recorded for the database you are viewing,
  ordered by total execution time. The section follows the
  dashboard's time range, pages through the results twenty rows at
  a time by default, and hides the Workbench's own monitoring
  queries unless you switch that off. Selecting a row opens the
  existing query detail overlay. The Server Dashboard's Top
  Queries section is unchanged, and keeps its database filter.
  (#369)

- Add a Replication Slots section to the server dashboard,
  after WAL and Replication (#347). It lists the server's
  replication slots from the collector's latest
  `pg_replication_slots` snapshot with each slot's type,
  whether a consumer is connected (Active or Inactive), its
  WAL status (Reserved, Extended, Unreserved or Lost), the
  WAL it retains and its safe WAL size, with a summary of
  the active, inactive and at-risk slots. Above the table it
  names the servers this one replicates from and the
  standbys and subscribers that replicate from it, as the
  cluster topology records them. The collector does not
  record slots that have never reserved WAL, and usually
  stops recording a slot once it loses its WAL; a dropped or
  lost slot can still be listed with its last recorded state
  for up to an hour.

### Changed

- Breaking: add the `connection_security.ssl_cert_dir` option to the
  server and the collector, which names the absolute directory that the
  SSL certificate, key and root certificate files of monitored
  connections must live in. On the server, the
  `PGEDGE_CONNECTION_SECURITY_SSL_CERT_DIR` environment variable and
  the `-connection-ssl-cert-dir` flag also set it; on the collector,
  the `-connection-ssl-cert-dir` flag sets it, and there is no
  environment variable. The option is empty by default, and while it is
  empty each component refuses every SSL file path except a root
  certificate value of `system`, so an existing connection that names
  an SSL file stops working until the option is set on both components
  and the files are kept inside the directory at the same paths on both
  hosts. A relative path stops the component from starting, and each
  component reads the option at start-up only. See
  [Upgrading to 2.0.0](admin-guide/upgrading-to-2.0.md#connection-ssl-files).

- Breaking: treat the IPv6 unspecified address `::`, the
  IPv4-compatible range `::/96`, the NAT64 prefixes `64:ff9b::/96` and
  `64:ff9b:1::/48`, the 6to4 range `2002::/16`, the SIIT range
  `::ffff:0:0:0/96` and the site-local range `fec0::/10` as internal
  addresses. A deployment that reaches
  monitored servers through NAT64 must set
  `connection_security.allow_internal_networks` to `true` or add the
  NAT64 prefix to `allowed_hosts`. The alerter refuses to deliver a
  notification to these ranges whatever those settings say, so an
  IPv6-only alerter host that reaches IPv4-only notification providers
  through NAT64 stops delivering until the alerter's
  `notifications.allow_internal_networks` option is `true`. That option
  still leaves `::` refused, along with any address in `::/96`,
  `::ffff:0:0:0/96`, `64:ff9b::/96` or `2002::/16` that embeds an
  unspecified, link-local or metadata IPv4 address, and any address in
  `64:ff9b:1::/48` whose IPv4 reading at any RFC 6052 offset is
  link-local or `100.100.100.200`; the option permits every other
  address in `64:ff9b:1::/48`, like the other internal ranges.
  See
  [Upgrading to 2.0.0](admin-guide/upgrading-to-2.0.md#connection-host-addresses).

- Breaking: check the address of every alerter notification delivery,
  for webhook, Slack, Mattermost, Telegram and email (SMTP) channels,
  and refuse private, loopback and other internal addresses by default.
  Release 1.0.0 checked only webhook channels. An email channel that
  uses an internal SMTP relay, or a Mattermost channel that points at
  a self-hosted server on the local network, stops delivering until
  the new `notifications.allow_internal_networks` alerter option is
  set to `true`. Release 1.0.0 already refused a webhook channel whose
  endpoint is an internal address, with no way to permit one; the new
  option now permits such an endpoint. The option defaults to `false`,
  has no flag or environment variable, and is read at start-up only;
  unspecified, link-local and cloud metadata addresses stay refused
  even when the option is `true`.
  A refused delivery records the generic error "host resolves only to
  addresses that connections are not permitted to". See
  [Upgrading to 2.0.0](admin-guide/upgrading-to-2.0.md#notification-delivery-addresses).

- List and serve only the collector's probes from the metrics schema
  (#755). The `list_probes`, `describe_probe`, `query_metrics`,
  `describe_datastore` and `query_datastore` tools and the
  `GET /api/v1/metrics/latest` and `GET /api/v1/metrics/query`
  endpoints now admit only the probe names the collector writes, on
  plain PostgreSQL and ColdFront datastores alike; other tables,
  partitions and views in the `metrics` schema are no longer listed or
  served.

- Build the server, collector and alerter container images on
  `alpine:3` instead of `debian:bookworm-slim`, removing the Debian
  packages that carried most of the images' reported vulnerabilities,
  including many with no fix available. The images keep their user ID
  and group ID (999), so existing volumes remain writable. The client
  image now upgrades every Alpine package when it is built.

- Build anomaly detection baselines for four more metrics (#490):
  `pg_stat_replication.lag_bytes`,
  `pg_stat_checkpointer.checkpoints_req_delta`,
  `pg_stat_statements.slow_query_count` (per server, #640) and
  `pg_stat_activity.max_lock_wait_seconds`, which were previously
  never scored by tier 1. Each historical query computes the same
  statistic as the metric's latest query: the largest lag across
  standbys, requested checkpoints counted within each hour and
  leaving out hours spent in recovery, slow statements counted from
  per-interval mean execution times, and the longest lock wait in
  samples where a backend waits on a lock. The live `lag_bytes`
  value now reads only each server's newest sample, so a standby
  that disconnects whilst another stays attached drops out of it at
  the next sample rather than holding it up for five minutes; when
  the last standby leaves, the probe stores nothing and the previous
  sample still stands for up to five minutes.

- Breaking: the `query_datastore` MCP tool takes structured
  arguments instead of SQL (#566). A client that sent a `sql` or
  `query` argument must now name a `source` and describe the query
  with structured parameters, as described under Security
  (GHSA-2h8m-pf3h-xwpf).

- Add hysteresis to threshold alerts (#614). The alerter now
  raises a threshold alert only after the threshold has been
  breached on `threshold.trigger_count` consecutive metric
  samples (default 2), and clears it only after the metric has
  been back within the threshold on `threshold.clear_count`
  consecutive samples (default 3), so a metric hovering near
  its threshold no longer raises and clears an alert every few
  minutes. A sample is one collection by the collector, so the
  evaluator and cleaner reading the same sample again count it
  once. Setting both options to 1 restores the previous
  behaviour. The counts are held in memory and start again
  when the alerter restarts, and they do not apply to the
  `metric_staleness` and `probe_unavailable` rules or to
  connection error alerts. The `connection_utilization_percent`
  metric now reports the time of its sample rather than the
  time of the query, so that its samples can be counted.

- Retune four built-in alert rules that fired on conditions nobody
  could act on (#616). `cache_hit_ratio_low` now only judges an
  interval that read at least 100 blocks per second from outside
  shared buffers as well as accessing 10,000 blocks, and its defaults
  drop from a warning below 80 percent to information below 50.
  `dead_tuple_ratio` only judges tables with at least 10,000 dead
  tuples, and its default threshold rises from 20 percent, which is
  autovacuum's own default trigger, to 50. `autovacuum_not_running`
  only counts a table that has been past its autovacuum trigger in
  every sample for at least 30 minutes. `checkpoint_warning` skips
  servers whose most recent recovery state shows them in recovery,
  on every supported PostgreSQL version. Collector schema migration
  21 changes each default only while it still holds the old shipped
  value, so a threshold or severity changed through the API is kept,
  and leaves per-server, per-cluster and per-group overrides alone.
  An alert on any of the three gated metrics now clears when the
  metric stops reporting a row for it, for example when the read rate
  falls, the table is vacuumed or a primary becomes a standby.

- Raise the default size of the server's datastore connection pool,
  `database.pool_max_conns`, from 4 to 20 (#478). Every API request
  that reads the datastore shares that pool, and a single dashboard
  page load issues more than twenty metrics requests at once, so four
  connections made a page wait on itself and let a few slow requests
  hold up the whole API. Twenty, alongside the collector's 25 and the
  alerter's 10, stays well inside the PostgreSQL default
  `max_connections` of 100. A configuration that leaves the option
  unset now gets 20 rather than the connection library's own default;
  one copied from the earlier example still sets `pool_max_conns: 4`
  explicitly and keeps four until the line is changed or removed. The
  datastore pool is sized at start-up, so a configuration reload with
  `SIGHUP` does not resize it and the server has to be restarted. An
  explicit `pool_max_conns` also sizes each per-session pool that the
  server opens to a monitored database, including pools opened after
  a `SIGHUP` reload, whilst an unset one leaves those pools at the
  connection library's default; a database configured only through
  the `-db-*` command-line flags now leaves it unset too, where it
  previously set four.

- Decide connection access and connection visibility with one rule, so
  that every listed connection can be opened and every connection that an
  account can open is listed (#592). An `All Connections` grant no longer
  restricts every connection: before this change, a single such grant to
  any group refused every user outside that group every connection,
  shared connections and the user's own included, whilst the connection
  lists still offered them. Only a grant that names a connection now
  restricts it. An `All Connections` grant at `read` therefore no longer
  caps its members: a shared connection that no grant names stays open at
  `read_write` to every account, subject only to an API token's own
  scope, so to keep a group read-only on a connection, grant that
  connection to the group by name. The owner of a
  connection always holds `read_write` access to it, whether or not a
  group restricts it. Holding a grant on one connection no longer hides
  shared connections that no group restricts, which the account could
  already open. Revoking an
  `All Connections` grant never lifts a restriction, so an API token
  needs only `read` to revoke one, whilst revoking a connection's last
  specific grant needs `read_write` even when an `All Connections` grant
  remains. See the
  [permission model](admin-guide/managing-users-and-permissions/permission_model.md).

- Follow the dashboard time range selector in the database summaries
  section of the server dashboard, the Transaction Rate tile of the
  estate dashboard and the comparative charts of the cluster
  dashboard. All three asked for a fixed twenty-four hours and so
  ignored the selector sitting on the header of the Monitoring
  section that holds them. The estate dashboard's other KPI tiles
  report the estate as it stands now, whatever the selector reads,
  because none of those figures is drawn from a window. The
  `/api/v1/metrics/database-summaries` endpoint now resolves
  its window through the same rules as every other windowed endpoint,
  accepting `time_range=custom` with `time_start` and `time_end`
  alongside the existing presets and still defaulting to `24h`. Every
  figure the endpoint returns is bounded by that window, so a window
  ending in the past reports the database sizes, connection counts,
  dead tuple ratios and transaction rates of that moment rather than
  of the present one; a window ending now is unchanged. The
  `active_connections` field of
  `/api/v1/metrics/performance-summary`, which feeds the Connection
  Count chart of the cluster dashboard, follows the same window as
  the rest of that response, so a window holding no collected sample
  reports zero rather than the live backend count, and the chart
  stays empty alongside the three series beside it. The
  performance tiles in the status panel deliberately keep a fixed
  twenty-four hour window, because those tiles render above the
  Monitoring section and a user reading one cannot see the control
  that would be changing the figure, and the database filter on the
  Top Queries panel keeps one too, so that the available choices do
  not vanish as the window narrows. The dashboard pages in the User's
  Guide record which panels follow the selector and which do not.
  (#387)

- Breaking: every server command-line subcommand, including
  `-add-user`, `-add-token`, `-set-superuser` and `-list-audit`, now
  requires the server secret file, because the audit log is keyed by
  the server secret (#544). An installation that has never created
  one will see those commands stop working at this upgrade; create
  the secret file at `/etc/pgedge/ai-dba-server.secret`, or wherever
  `secret_file` names, with the same contents the server and
  collector use. The commands report the paths they searched when
  they cannot find one.

- Change the alerter's default reasoning models: Anthropic's from
  `claude-3-5-haiku-20241022` to `claude-haiku-4-5`, and Gemini's
  from `gemini-2.5-flash` to `gemini-3.8-flash`. Anthropic has
  retired `claude-3-5-haiku-20241022`, and Google no longer offers
  `gemini-2.5-flash` to new API keys, so a deployment that left
  `llm.anthropic.reasoning_model` or `llm.gemini.reasoning_model`
  unset failed every reasoning call with a 404. A deployment that
  leaves either option unset now uses the new model; set it
  explicitly to keep another, and update any configuration that
  names a retired Claude 3 model. The example configuration and the
  walkthrough script are updated to match. (#459)

- Change the server's default Anthropic model from
  `claude-sonnet-4-5` to `claude-sonnet-5`, and the alerter's
  default OpenAI reasoning model from `gpt-4o-mini` to
  `gpt-6-luna`. A deployment that leaves `llm.model` or
  `llm.openai.reasoning_model` unset now uses the new model; set
  either option explicitly to keep the previous one. The example
  configurations and the walkthrough script are updated to match.

- Support models that reject the `temperature` or `max_tokens`
  parameter, such as Claude Sonnet 5 and OpenAI's GPT-6 models,
  which previously failed every request from the server and the
  alerter. The request is adjusted after the first rejection, which
  costs one extra round trip per client. Those models accept only
  their own default temperature, so `llm.temperature` has no effect
  on them.

- Report the queried time window in the `/api/v1/metrics/query`
  response. The endpoint returned a bare array of series and said
  nothing about the window behind the series, so charts derived
  their x-axis from the points that came back and every time range
  rendered identically on an instance holding little history. The
  bucketed response is now an object carrying `probe_name`,
  `connection_ids`, `time_range`, `time_start`, `time_end`,
  `bucket_seconds`, `buckets` and `aggregation` alongside the
  `series` array. A bucket that collected no data, and that has no
  earlier value to carry forward, now reports a null `value`
  instead of dropping the point, and a point carried forward from
  an earlier sample is marked `filled`. The latest-rows mode of
  the same endpoint, which a request selects by passing `limit` or
  `order_by`, is unchanged. The dashboard charts now anchor their
  x-axis to the returned window, draw null buckets as gaps, and
  mark carried-forward stretches distinctly. (#430)

- Enforce an API token's connection scope on connections that
  belong to no group. Both the access check and the visible
  connection list previously admitted an ungrouped connection
  on ownership or the shared flag alone, without consulting
  the caller's token scope, so for those connections a
  token's connection scope was dead configuration on every
  surface. Both paths now intersect the scope, denying an
  out-of-scope connection and applying the scope's access
  ceiling otherwise. This is a real change for anyone handing
  out narrowly scoped tokens: a token that has been reaching
  an ungrouped connection outside its scope, or reaching one
  at `read_write` whilst scoped to `read`, will now be
  refused or capped. Review the scope of every token that
  touches a connection with no group before upgrading. A token
  owned by a superuser was left out at the time, because the
  superuser check returned before the scope was consulted;
  that bypass is closed separately, so such a token is now
  held to its connection scope as well. (#261)

- Serve `GET /api/v1/capabilities` without authentication. The
  endpoint previously required a session or API token, although
  the login screen has to read it before either exists in order
  to learn which sign-in methods to offer, so it now joins the
  public paths alongside login, logout and the health check. It
  reports the AI feature flag, the iteration limit and the new
  `auth` block, which carries only `local_enabled`,
  `oidc_enabled` and the button label; the provider issuer,
  client secret and claim mapping are never included. (#261)

- Log sessions out when the authentication database cannot be
  read. A session whose user record failed to load previously
  produced a context carrying the username with no user ID
  and no superuser flag, which quietly narrowed what the
  session could do whilst still authenticating it. Such a
  session is now rejected outright, so a database blip ends
  sessions rather than silently changing their privileges.
  The failure is logged with the database error, and is told
  apart from a deleted account and from a plainly bad token,
  so a run of refused requests can be traced to its cause.
  (#261)

- Count deadlocks and temporary files per hour in the alerter. The
  `deadlocks_detected` and `temp_files_created` rules compared the
  change in `pg_stat_database` between two consecutive samples
  against their thresholds, so the value they evaluated depended on
  the probe interval, and a counter reset could produce a negative
  delta. Both rules now sum the positive changes recorded in the
  last hour for each database, in line with the checkpoint and
  archive rules, and report their units as `deadlocks/hour` and
  `files/hour`. The thresholds themselves are untouched, and so are
  any operator overrides, but `temp_files_created` now compares its
  threshold of 100 against a much larger number: at the shipped
  `pg_stat_database` sampling interval of 300 seconds, twelve
  samples fall inside the window, so a database that steadily
  creates 300 temporary files an hour reported about 25 before this
  release and reports 300 now. That rule will fire on databases
  where it never fired before. To keep the previous sensitivity,
  multiply the threshold by 3600 divided by the sampling interval
  in seconds, which gives a threshold of 1200 at the default
  interval. The `deadlocks_detected` rule is unaffected, because
  its threshold of 0 fired on any positive change under the old
  comparison as well. (#409)

- Extend the `-show-group-privileges` CLI command to also display a
  group's admin permissions, alongside the MCP and connection
  privileges it already reports. (#303)

- Drop the runtime dependency on a knowledgebase package from the
  `pgedge-ai-dba-server` package in both the Debian and RPM
  packaging. The knowledgebase is now published as co-installable
  `pgedge-ai-kb-<provider>-<model>` packages, one per embedding
  provider and model, and it remains opt-in and disabled by
  default. Operators who want the knowledgebase install the
  package matching their chosen embedding provider and model, and
  set `database_path` themselves. (#316)

- Relabel the token scope options in the API token create and edit
  screens so they now read "All the owner's MCP privileges" and
  "All the owner's admin permissions" rather than "All MCP
  Privileges" and "All Admin Permissions"; the new wording clarifies
  that a token grants the owner's privileges rather than all system
  privileges. (#323)

- Ellie now gives correct, deployment-aware guidance for restarting
  the Workbench's own components (server, collector, alerter, and
  web client), and no longer suggests commands for unrelated
  third-party tooling. (#329)

- Plot rates rather than raw cumulative counters on the dashboard
  charts that are built on `pg_stat_*` counters, so that a chart
  reflects the current workload instead of an ever-rising total. The
  server dashboard now plots commits and rollbacks, blocks hit and
  read, tuple operations, WAL bytes and records, checkpoint buffers
  written, and network throughput per second; the database dashboard
  plots commits and rollbacks per second and reports transactions per
  second; and the object dashboard plots query calls per second. The
  Checkpoints chart is now a stacked bar chart of the timed and
  requested checkpoints in each interval, a Checkpoint Buffers Written
  chart has been added, and the Checkpoints KPI has become Requested
  Checkpoints, the percentage of checkpoints in the selected range
  that were requested rather than timed; a high percentage suggests
  that `max_wal_size` is too low. A chart whose metric a probe does
  not collect now shows the error the server returned instead of a
  generic "No data" message, and a bar or area chart whose values are
  all zero no longer draws a y-axis running below zero. (#400)

- Make the `value` of a data point in the metrics query response
  nullable, and emit every time bucket in every series so that all
  series in a response share the same bucket times. A bucket is
  `null` when two consecutive samples are more than three collection
  intervals apart, when a probe's `stats_reset` marker changed between
  them, or, for a raw column, when the last observed value is more
  than three collection intervals old; a rate or delta series no
  longer repeats a stale value into an empty bucket. The requested
  bucket count is clamped so that no bucket is narrower than the
  probe's collection interval. The `pg_sys_network_info` probe leaves
  the `lo` and `lo0` loopback interfaces out of every query. A
  `_per_sec` request on a column that is not a cumulative counter,
  such as a gauge or `mean_exec_time`, is now rejected with HTTP 400
  and a message naming the column's kind, rather than returning a
  meaningless series. The dashboards draw a `null` bucket as a break
  in a line or a missing bar. The interval a sample is judged against
  is the configured one widened to the spacing the samples in the
  window actually show, so tightening a probe's collection interval
  no longer reads its older, wider-spaced history as one long gap.
  A `_delta` bucket with no sample of its own reports zero only where
  an accepted sample interval spans it: through a collection outage,
  and before a probe's first sample or after its last, it is `null`
  like every other derived form, rather than a run of confident zero
  bars. (#402)

- Scope the top queries leaderboard and the query detail overlay to
  the dashboard time range. The
  `GET /api/v1/metrics/top-queries` endpoint had no time dimension
  and always reported the latest collected sample; it now accepts
  `time_range`, defaulting to `1h`, along with `time_start` and
  `time_end` for a custom window, resolved by the same code as
  `GET /api/v1/metrics/query` so that the rejection messages match
  every other windowed endpoint. Because `pg_stat_statements`
  reports its counters cumulatively, the endpoint sums the
  differences between consecutive samples in the window rather than
  reading one sample: `calls`, `total_exec_time`, `rows`,
  `shared_blks_hit` and `shared_blks_read` now cover the window,
  `mean_exec_time` is derived from those sums, and a sample pair
  whose counters went backwards is discarded as a
  `pg_stat_statements_reset()`. The `min_exec_time` and
  `max_exec_time` fields stay lifetime figures, because a window
  extreme cannot be recovered by differencing two lifetime extremes,
  so ordering on either one sorts a windowed list on a lifetime
  figure. A statement that ran no calls inside the window is left
  out of the response altogether, which is a change in what the
  existing presets return and not only in what a custom window
  returns. On the client, both the leaderboard and the overlay
  follow the dashboard selector, including a custom window, and
  changing the range returns the leaderboard to its first page,
  since a shorter window usually matches fewer rows. The overlay's
  Total Calls, Total Time and Mean Time tiles now cover the selected
  window and name it in their labels, such as "Mean Time (Last 24h)"
  or "Mean Time (Custom Range)", whilst "Min Time (All Time)" and
  "Max Time (All Time)" report their lifetime figures. (#387)

- Speed up the top queries list with a new index on
  `metrics.pg_stat_statements`, added by collector schema migration
  15 (#387). The index costs roughly 17% more storage on that table
  and about 56% more write-ahead log volume on the collector's
  writes, and building it blocks the collector's inserts whilst it
  runs, which took about 15 seconds for 2.6 million rows in testing.

- Stop the server's "send test notification" path using the
  `HTTP_PROXY` and `HTTPS_PROXY` environment variables. A test send to
  a webhook, Slack, Mattermost or Telegram channel now connects to the
  provider directly, as the alerter's deliveries always have, so that
  the server can check the address it connects to. A server that
  reaches a provider only through a proxy now fails the test. See
  [Test Sends](admin-guide/notification-channels/index.md#test-sends).

### Fixed

- Make an unbracketed IPv6 SMTP host, such as `2001:db8::25`, work in
  an email channel. The alerter previously joined the host and port
  with a bare colon, so every delivery to such a host failed with a
  "too many colons" error. A host entered in square brackets, such as
  `[2001:db8::25]`, still works.

- Make the server's test send for an email channel behave as the
  alerter's delivery does. An SMTP server that accepts the connection
  and then stops answering now fails the test after 30 seconds;
  release 1.0.0 limited only the connection attempt, so such a server
  could hold the request open indefinitely. With TLS turned off, the
  test send now upgrades the connection with STARTTLS whenever the
  SMTP server advertises the extension, as the alerter does, instead
  of always sending in plain text, so a test no longer passes or fails
  differently from a real delivery for that reason. The test send
  also accepts an SMTP host entered as an IPv6 address in square
  brackets, such as `[2001:db8::25]`, which it previously refused as
  an invalid SMTP host.

- Connect the collector to a monitored connection's `hostaddr` when one
  is set, as the server already did. The collector previously sent
  `hostaddr` as an unsupported parameter and left out `host`, so the
  driver connected to its default host (`PGHOST` or the local socket),
  and such a connection generally failed.

- Keep a literal `+` in a query parameter value of
  `PGEDGE_POSTGRES_CONNECTION_STRING`, as libpq does, instead of turning
  it into a space; write a space as `%20`.

- Fix SQL generated by Ask Ellie and the chart analysis failing on
  PostgreSQL 17 and later, where the checkpoint columns of
  `pg_stat_bgwriter` moved to `pg_stat_checkpointer` and
  `buffers_backend` was removed. (#286, #292)

- Match the `metric_name` given to the `get_metric_baselines` MCP
  tool partially and without regard to case, and list the available
  metric names when nothing matches. (#287)

- Fall back to the default server secret location in the alerter
  when `secret_file` is unset, as the collector and server already
  did. (#291)

- Show the admin privileges a user inherits through a group on the
  Users tab of the Administration console. (#296)

- Stop showing a database that was dropped during the selected time
  range as a card in the server dashboard's Database Summaries.
  (#363)

- Use Gemini embeddings for knowledgebase search when
  `embedding_provider` is `gemini`. (#337)

- Build a Gemini embedding provider in the alerter, configured with
  the new `llm.gemini.embedding_model` option, which defaults to
  `gemini-embedding-001`, and replace the retired Gemini embedding
  models in the defaults. (#284, #285)

- Populate Top Queries when `pg_stat_statements` is installed in a
  database other than the connection's, as is common on Amazon RDS.
  The collector now detects extensions in each database, logs a
  failed probe as an error, and skips databases it may not connect
  to, such as `rdsadmin`. (#435, #438, #440)

- Roll back a failed metrics insert in the collector rather than
  returning its connection to the pool inside an aborted
  transaction. (#424)

- Label chart y-axis ticks distinctly when the value range is small,
  and show tooltip values at a useful precision (#803). Every
  fractional value was rounded to one decimal place, so ticks at a
  step of 0.05 repeated (0.3, 0.3, 0.2) and a sample of 0.04 showed
  as 0.0; the K, M and B abbreviations had the same problem, so 1.25K
  and 1.3K both read 1.3K. Axis ticks now keep the digits of the step
  the chart chose, and tooltips show two decimal places, or three
  significant figures for values below one; whole numbers lose the
  trailing zero, so 2.0K now reads 2K.

- Stop Ask Ellie and the AI analyses from inspecting the wrong
  database (#800, #801). Asked to list the databases on a connection,
  Ellie sometimes inspected the schema of one database instead and
  reported its tables and views as the server's databases; a server
  analysis could inspect the empty `postgres` database rather than the
  connection's configured database, then report the server as
  misconfigured. The `get_schema_info` tool now names the database it
  inspected at the top of its result, states that the objects listed
  are inside that database, and flags a `database_name` override that
  replaced the configured database; when an overridden database is
  empty, the result gives the override as the reason rather than a
  wrong connection or missing permissions. The recovery hints in
  `get_schema_info` and `similarity_search` now name the
  `pg://system_info` resource correctly. The tool descriptions and Ellie's
  instructions now say how to list the databases on a server, and the
  server and cluster analyses now tell the model each server's
  configured database and that an empty `postgres` database is normal.

- Include alert activity in the recent events the AI Overview reports
  (#807). The overview considered only restarts, configuration changes
  and blackouts, so an estate or server whose Event Timeline showed
  alerts firing and clearing was described as having no recent events.
  The overview now draws on every event type the timeline shows,
  including alert, HBA, ident and extension events, and reports the
  full count of events in the last 24 hours rather than the sample it
  passes to the LLM. Restarts are sampled on their own, so a restart
  still reaches the overview however many other events surround it.
  The timeline also no longer reports an ident mappings change for a
  stored `pg_ident.conf` snapshot whose mappings match the previous
  one. The estate summary is now also regenerated when new events
  have occurred and the current summary is at least five minutes old,
  so alert churn that leaves the active alert counts unchanged no
  longer leaves the summary out of date.

- Label every server in the Comparative Metrics bar charts on the
  Cluster Dashboard (#804). The charts reused the time-series axis,
  which hides labels that collide, so only alternate bars were
  labelled, and a server name that the browser could read as a date,
  such as `replica-12`, was shown as a time. Bar charts of named items
  now label every bar, shortening a long name in the middle so that
  different servers keep different labels, even when they share a long
  prefix (`production-db-node-1` and `production-db-node-2`) or differ
  only in the middle (`cluster-a-node-01` and `cluster-b-node-01`),
  and rotating the labels when there are more than three; the tooltip
  shows the full server name.

- Offer the Cluster scope in the Create Blackout and Schedule Blackout
  dialogs for auto-detected clusters and for the servers in them
  (#809). The option was disabled unless the cluster had been created
  by hand, although the alerter already suppresses alerts for a
  cluster blackout on an auto-detected cluster. The cluster list
  returned by `GET /api/v1/clusters` now includes a `db_cluster_id`
  field holding the numeric ID to send as `cluster_id`. The
  navigator's blackout indicator now shows cluster blackouts on
  auto-detected clusters, and the blackout banner for a selected
  cluster, or for a server in it, now lists its cluster blackouts,
  which it never matched before. This holds for a cluster selected
  from its card on the Estate Dashboard as well as from the
  navigator, and a selected cluster follows its servers to a new
  cluster record after a switchover; a selection that no longer
  matches any cluster offers no Cluster scope. Standalone servers
  still offer no Cluster scope.

- Colour the Dead Ratio column of the Database Dashboard's Vacuum
  Status section by the ratio itself, and leave system catalogs and
  TOAST tables out of the list (#806). The column took its colour from
  how long ago the table was last vacuumed, so a table with a dead
  ratio above 90% showed green when autovacuum had run recently. The
  ratio is now green up to 5%, amber up to 20% and red above that, as
  on the Server Dashboard's database cards, and the list shows only
  the tables that `pg_stat_user_tables` would. The section now lists
  the 20 tables with the highest dead ratio rather than the 20 with
  the most dead tuples, so a small table with a high ratio is no
  longer left out; `GET /api/v1/metrics/latest` accepts
  `order_by=dead_tuple_ratio` for this on probes with `n_live_tup`
  and `n_dead_tup` columns.

- Stop the AI Overview panel waiting on its loading placeholder until
  the page is reloaded (#808). The overview stream now delivers a
  cached or newly generated summary for the selected server or cluster
  straight to the browser that asked for it, or an error notice when
  generation fails. Every stream opens with the cached summary or,
  when none is ready, a generating notice (or, on the estate-wide
  stream, an error notice once its first refresh has failed), and a
  stream for a user who can see no connections opens with an empty
  notice. The panel shows a generic message when generation fails,
  with the details in the server log, and fetches the overview once
  over the REST API if nothing has arrived five seconds after the
  selection changes. The `GET /api/v1/overview` endpoint now returns
  `status: error` with an `error` message, rather than
  `status: generating`, when the first estate overview could not be
  generated.

- Stop a scoped AI Overview revealing resources the user cannot see.
  Both overview endpoints now return `400 Bad Request` when
  `connection_ids` is combined with `scope_type` or `scope_id`. A
  scope's display name is looked up only after the user's access to the
  scope has been confirmed, and the `scope_name` parameter is used only
  with `connection_ids`; it is trimmed, stripped of quotes and control
  characters, capped at 128 characters and kept apart in the cache, so
  two users naming the same connections differently never share a
  summary. The blackouts summarised for a server or cluster overview
  now include only those that apply to its connections, rather than
  every active blackout in the estate.

- Apply probe configuration changes to servers that are already
  monitored (#810, #811). A change in Probe Defaults, or to a cluster
  or group override, now reaches every server without an override of
  its own at the Collector's next configuration reload, where before
  it reached only servers added afterwards. Disabling a probe, at any
  level, now stops its collection, where before the Collector went on
  running it, including after a restart. The
  `PUT /api/v1/probe-configs/{id}` endpoint now marks a server,
  cluster, or group setting it changes as an override, and the
  datastore migration treats a server setting changed through that
  endpoint before the upgrade as an override too, so it keeps its
  value. A server setting changed directly in SQL without setting
  `user_modified` is not detected, and follows its parent after the
  upgrade; set `user_modified = TRUE` on such a row, or re-create the
  override in the Probe Configuration tab.
  The Alerter's `metric_staleness` rule now reads whether a probe is
  enabled, and its interval, from the server's own setting as the
  Collector does, so a probe disabled on one server no longer raises
  a false staleness alert there, and a probe enabled on one server
  against a disabled default is checked for stalls.

- Report a statement that runs in several databases once for each
  database in the Top Queries list (#802). A statement such as
  `BEGIN` has the same query identifier in every database, and the
  unfiltered list showed it on a single row that added up the calls
  of every database and named only one of them, usually the
  Workbench's own datastore. Each database now has a row of its own
  with only its own figures, and the query detail overlay opened
  from a row shows the figures for that row's database, in its
  charts as well as its summary. `GET /api/v1/metrics/query` takes a
  new `statement_database_name` parameter for pg_stat_statements,
  which keeps only the statements that ran in the named database.

- Show the PostgreSQL version, operating system, and Spock version on
  the server information card in the status panel whenever they are
  known (#805). The card read each value only from a sample written in
  the last five minutes, or the last hour for the Spock version, but
  the probes behind them run hourly or every ten minutes and the server
  and extension probes store a sample only when a value changes, so the
  fields were usually missing; the card now shows the newest stored
  value, as the server information dialog does, and shows the Spock
  version for members of manual clusters and for cluster members that
  the latest detection pass did not find. The Spock version comes from
  the newest set of extensions stored for the server, so a server that
  no longer has Spock shows no version; where Spock is installed in
  more than one database, the card shows the version in the
  connection's own database, or otherwise the highest. The same fix
  restores the match between a binary standby and its primary by
  system identifier. The collector also now keeps the newest `pg_extension`
  snapshot for each server past its 30-day retention, so the Spock
  version is not lost on a server whose extensions do not change.

- Keep the user list on the Administration > Users page when an
  action on a row is refused (#788). A failed Superuser or Enabled
  toggle, or a failed delete, replaced the whole page with the error
  until the panel was closed and reopened; the error now appears in a
  dismissable message above the list. A user who is not a superuser,
  and so cannot change the superuser flag, now sees the Superuser
  switch in the list disabled and no Superuser switch in the Create
  User and Edit User dialogs.

- Return the stored baseline rows from `GET
  /api/v1/metrics/baselines` (#348). The endpoint averaged every
  baseline row of a metric across its periods, and filtered on a
  period type that the alerter never writes, so the figures it
  returned were not any baseline the alerter used. It now returns
  one row for each metric, database and period, with new
  `period_type`, `database_name`, `hour_of_day`, `day_of_week`
  and `earliest_sample_at` fields; the `period_type` parameter
  selects `all` (the default), `hourly` or `daily`.

- Apply the custom LLM headers set in the server configuration
  file (#754). The `llm.custom_headers`,
  `llm.custom_headers_files` and four
  `llm.<provider>_custom_headers` options were read from the
  file and then discarded, without a warning, so no configured
  header reached the LLM provider; only the
  `LLM_CUSTOM_HEADERS` and `LLM_<PROVIDER>_CUSTOM_HEADERS`
  environment variables worked. The options are now applied,
  and documented in the server configuration reference.

- List a server's databases when one of them is dropped whilst
  the list is being built (#723). The size lookup for the
  dropped database returned NULL, or failed because the database
  no longer existed, and either failed the whole request; a
  database dropped part way through is now left out of the list,
  and the listing is retried, up to three times in all, when the
  drop has already completed.

- Accept API tokens when creating, updating or deleting a
  connection or a cluster group (#668). These endpoints looked
  the caller up as a browser session, so a token the server had
  already authenticated was answered with `401 Unauthorized`; a
  token now acts as its owner, so a connection or cluster group
  it creates is owned by the token's owner. The token's
  administrative and connection scopes still apply, and creating
  a connection, like any cluster group write, needs a connection
  scope covering every connection at `read_write`.

- Delete a connection with a long metrics history without timing
  out (#669). The delete removed the connection's metrics in the
  request through `ON DELETE CASCADE`, which could take longer
  than the request deadline, so the server answered `500` and
  the connection stayed in place and monitored. The server now
  marks the connection deleted and answers `204` straight away;
  from then on the connection is hidden from every listing, the
  API and the MCP tools, even for a superuser, and the collector
  and alerter stop monitoring and alerting on it. The server then
  removes its metrics in the background, in bounded batches, and
  finally the connection row, retrying a failed batch after 15
  seconds (backing off to five minutes if it keeps failing) and
  resuming after a restart. Collector schema migration 29 adds
  the `deleted_at` column the mark uses.

- Answer `404 Not Found` when updating or deleting a connection
  the caller cannot see, exactly as for a missing one and after
  the same database queries, so neither the answer nor its
  timing reveals whether the connection exists; a
  caller who can see the connection but may not change it still
  gets `403 Forbidden` (part of #677). An update
  whose connection is deleted whilst the request is in flight
  also answers `404` rather than `500`.

- Fix Ask Ellie tool calls failing with the OpenAI provider
  (#686). The web client returns tool results in a user
  message, which the OpenAI provider dropped, so OpenAI
  rejected the next request with a 400 error saying the tool
  calls had no responses. The server now sends tool results to
  every provider as tool messages.

- Store `pg_hba_file_rules` snapshots on PostgreSQL 16 and later
  when `pg_hba.conf` contains a line PostgreSQL cannot parse
  (#680). PostgreSQL reports no rule number for such a line, so
  the insert of the whole snapshot failed and the last good
  snapshot stayed as the latest, with no alert raised. The
  collector now stores the line with a negative `rule_number`
  (-1, -2 and so on, ordered by file name and then line number),
  alongside the valid rules, which keep their own numbers.

- Load every configured alerter API key file when one of them
  cannot be read (#626). The alerter previously stopped at the
  first unreadable file, so a bad OpenAI key file also left the
  Anthropic, Voyage, Gemini and TypeSafe keys unloaded; it now
  loads the rest and logs one warning per file that failed.

- Fix the anomaly detection baselines for
  `pg_stat_database.deadlocks_delta` and
  `pg_stat_database.temp_files_delta`, which counted one more
  sample-to-sample increase in each hour than the live value
  does, because each hour's first sample was compared with the
  previous hour's last (#639). The baseline sat too high, so a
  server doing the same work every hour scored as unusually
  quiet; each hour is now counted on its own, as the live value
  is.

- Fix the `pg_stat_statements.slow_query_count` alert metric
  reporting the whole server's count once for every database
  (#640). `pg_stat_statements` is cluster-wide, and the collector
  stores its rows once for each database it probes, so every
  database reported the same figure and the Slow Query Count rule
  raised one alert per database for a single problem. The metric
  is now reported once per server, counting each statement once
  whichever database it ran in; statements from databases the
  collector does not probe, or that lack the extension, still
  count. The alerter closes active alerts on the metric that name
  a database, without sending a clear notification, and raises a
  single server alert if the condition still holds; acknowledged
  ones are left for retention to delete, and baselines
  stored per database are removed by the next baseline cycle.

- Fix the `list_probes` MCP tool, which hid every probe whose name
  contained a 'p' after its first character (such as
  `pg_stat_replication`) whilst listing the collector's weekly
  partitions as though they were probes (#644). The tool filtered
  partitions by name with a `LIKE` pattern in which `_` matched any
  character; it now leaves out partitions by checking the system
  catalogue, so it lists each probe table, including partitioned
  parents, and no partitions. The row count for a partitioned probe
  is now the total across all of its partitions, where it would
  otherwise always have been zero.

- Fix the `pg_stat_replication.replay_lag_seconds` alert metric,
  which never returned a value because its query read a
  `replay_lsn_timestamp` column that the collector does not store
  (#625). The metric now reports, for each connection, the largest
  `replay_lag` across the standbys in that connection's most recent
  replication sample, which is the replay lag PostgreSQL itself
  reports. It reports nothing once PostgreSQL resets `replay_lag` to
  NULL for an idle standby that has caught up, so an alert on the
  metric clears rather than lingering. The alert rule reference no
  longer lists a built-in time-based replication lag rule, because
  none has ever been seeded; operators can create a custom rule on
  the metric instead.

- Send alert re-evaluation requests to the LLM with a system
  prompt that asks whether to clear or keep the alert. The
  re-evaluation worker sent the tier 3 anomaly system prompt,
  which asks for an alert or suppress decision, so a model that
  followed it gave an answer the alerter could not parse; the
  alerter then kept the alert unless the reasoning happened to
  contain a phrase such as "should be cleared", and asked the
  LLM the same question again on the next cycle. The reasoning
  provider health alert also counted each such answer as a
  failure. Because the system prompt is part of the
  re-evaluation fingerprint, each acknowledged anomaly alert is
  re-evaluated once more after upgrading. (#627)

- Show the start of a long Ask Ellie reply rather than its end
  (#629). The chat panel scrolled to the bottom whenever a
  message arrived, so a reply taller than the panel had to be
  scrolled back up before it could be read. A reply that does
  not fit now scrolls so that its top sits at the top of the
  message list; a message the user sends, or a reply that
  fits, still scrolls to the bottom, and a reply arriving
  whilst the user has scrolled up to read earlier messages
  leaves the view where it is.

- Use the leftmost `X-Forwarded-For` entry from a trusted proxy as
  the client address only when it parses as an IP address, falling
  back to the proxy's own address otherwise, so arbitrary header text
  no longer reaches the login rate limiter. A forwarded address that
  carries a port, as some proxies send it, is now read without the
  port rather than skipped. (#589)

- Refuse a `connection_id` that is not a positive integer, such as
  `3.7`, `2^63` or the string `"5"`, in every MCP tool that takes
  one, rather than truncating it to the connection it would have
  named or ignoring it in favour of the selected connection. A
  `null` `connection_id` is treated as if it had been omitted.
  (#706)

- Require the `store_system_memory` permission to pin or unpin a
  system-scoped memory through `PATCH /api/v1/memories/{id}`;
  previously any signed-in user could change whether a system memory
  was injected into every user's assistant context. The refusal
  answers 403 with
  `Permission denied: requires store_system_memory permission`.
  Another user's memory still answers 404, as a missing one does,
  and no longer runs a delete. The MCP `delete_memory` tool
  previously let the user who created a system memory delete it
  without `store_system_memory`; it now requires the permission as
  the REST route does. (#704)

- Clear an active anomaly alert once its metric recovers. The
  alerter cleared only threshold alerts automatically, so an
  anomaly alert stayed open after its metric returned to normal
  until an operator dealt with it. Each tier 1 evaluation now
  re-scores the metric behind every active anomaly alert against
  the same baseline tier 1 uses, and clears the alert, sending
  the usual clear notification, once the number of consecutive
  samples set by the new `anomaly.tier1.clear_count` option
  (default 3, minimum 1) have scored back inside the sensitivity
  band. Only a newly collected sample counts, so evaluations
  that re-score a sample already counted neither advance nor
  restart the count. Whilst the value stays out of band, the
  alert's metric value, anomaly score and last-updated time are
  refreshed and its severity can rise but never fall; the
  description keeps the original values. An evaluation in which
  the metric does not report holds the alert open and keeps the
  count; an out-of-band sample, an unusable baseline or a
  blackout holds it open and restarts the count, which is kept
  in memory and also restarts when the alerter does. For
  metrics that report only whilst their condition holds, such
  as blocked sessions, each new collection that reports no
  value counts as an in-band sample, provided the probe is
  still collecting for the connection. On upgrade, active
  anomaly alerts that can no longer be re-scored (those on a
  metric anomaly detection no longer covers, and those with no
  database on a per-database metric, as earlier releases raised
  for the cache hit ratio, deadlock and temporary file metrics)
  are closed without a clear notification, and their
  description records why.
  Acknowledged anomaly alerts are left to re-evaluation, and no
  new anomaly alert is raised on the same metric, connection and
  database within five minutes of one clearing. Recovery uses
  tier 1 only and makes no embedding or LLM call. (#611)

- Stop the alerter's retention sweep from blocking vacuum across
  the datastore. The sweep deleted every aged anomaly candidate,
  and with it each candidate's embedding, in a single
  transaction; on a large installation that ran for over 23
  minutes and held back the xmin horizon, so vacuum could clean
  nothing else in the datastore whilst it ran. The alerter now
  deletes aged anomaly candidates and aged alerts in batches of
  1,000 rows, each in its own short transaction, and stops
  between batches when it is shut down. Collector schema
  migration 20 adds the indexes the batched delete and its
  cascades need on `anomaly_candidates` (`processed_at`,
  `embedding_id` and `alert_id`), and drops
  `idx_anomaly_embeddings_candidate`, which duplicated the
  unique index on `anomaly_embeddings.candidate_id`. The new
  indexes are built without `CONCURRENTLY`, so the collector
  blocks writes to `anomaly_candidates` whilst they build when
  it first starts after the upgrade. Stop the alerter before
  upgrading the collector: dropping the duplicate index waits
  for any retention sweep the old alerter is still running, and
  blocks every reader of `anomaly_embeddings` until it can
  proceed. (#615)

- Stop tier 1 anomaly detection raising alerts for values that
  are unusual for a quiet baseline but trivial in absolute
  terms, such as 12 temporary files raised as critical against a
  baseline that had never moved, CPU usage of 17 to 37%, or a
  single session on an idle server. Each standard metric now has
  a built-in `min_value`, below which the metric is never
  anomalous, and a `min_stddev`, the smallest divisor the
  z-score uses in the metric's units; both can be overridden
  per metric under the new `anomaly.tier1.metric_floors`
  option. A value under `min_value` counts as in band when an
  anomaly alert is cleared, and an alert scored against a
  baseline with no spread of its own is raised as a warning at
  most. The alerter logs a warning at startup and on reload for
  any `metric_floors` entry naming a metric that anomaly
  detection does not score. (#617)

- Apply the datastore password read from the server's
  `-db-password-file` flag. The file was read but its contents
  were then dropped, so the server connected with the
  configuration file's password, or none; the file's password
  now overrides the configuration file at start-up and on a
  `SIGHUP` reload, as `-db-password` does, and `-db-password`
  still takes precedence when both are given. The datastore
  password is also now excluded when the server's configuration is
  serialised to JSON, as the OIDC client secret already was. (#591)

- Fix `GET /api/v1/metrics/latest` returning `NUMERIC` columns,
  such as the replication slot `retained_bytes`, as unreadable
  strings like `{123456789 0 false finite true}`; they are now
  JSON numbers, or `null` when the value is not finite. The
  endpoint also no longer treats a replication slot's
  `wal_status` as part of the slot's identity, so a slot whose
  status changed within the hour is reported once with its
  current status rather than once for each status. (#347)

- Keep the server's command-line overrides across a `SIGHUP`
  configuration reload. A reload applied none of the flags given at
  start-up, so the `-db-*` flags were replaced by the configuration
  file's database settings, and a server started with `-tls` was
  validated as though TLS were off. A reload now applies every flag
  given on the command line, as start-up does. (#506)

- Fix the alerter's re-evaluation worker sending each acknowledged
  anomaly alert back to the LLM every time it fell due, by default
  every five minutes, although nothing the prompt shows had changed
  since the last "keep" answer. When the LLM answers "keep", the
  alerter now stores a hash of the prompt inputs (the alert's value
  and baseline, its acknowledgement, past acknowledgements of the
  metric, the other alerts on the server, the cluster context, the
  reasoning provider and model and the system prompt, but not the
  re-evaluation count) in the new `alerts.reevaluation_fingerprint`
  column, and skips the call whilst the hash is unchanged. A new
  acknowledgement, a change in the server's other alerts, a new
  provider or model, or a reworded system prompt sends the alert to
  the LLM again. A failed call, a response that contains no decision, or one
  made when part of the context could not be read stores no hash, so
  the alert is retried when next due. The collector adds the column
  in schema migration 18, so upgrade the collector before the
  alerter. (#575)

- Fix a connection created without a description breaking the
  connection list for every user. The server stored the missing
  description as `NULL` and then failed to read the row back, so the
  create request returned an error although the connection had been
  saved, and every later request to list connections failed until
  the row was corrected by hand. The server now stores an empty
  description and reads an existing `NULL` as an empty one, and
  collector schema migration 17 replaces any `NULL` description with
  an empty string and makes the column `NOT NULL`. (#540)

- Exclude `pg_settings.max_connections` and
  `pg_replication_slots.inactive_count` from the alerter's anomaly
  baselines and anomaly detection. The first is a configuration value
  that exists for the `high_max_connections` threshold rule, and its
  baseline was built from a single sample, so it could never pass
  warm-up; the second is a presence count that is almost always zero,
  and the `replication_slot_inactive` threshold rule on
  `pg_replication_slots.inactive` already alerts on the condition it
  counts. Threshold rules that read either metric are unchanged, the
  alerter deletes their existing baseline rows on its next baseline
  cycle, and it suppresses any anomaly candidate for them recorded
  before the upgrade rather than raising an alert from it. (#576)

- Fix the database summaries reporting a failed query as an empty
  success. Each sub-query logged its error and returned no rows, so a
  statement timeout or a broken metrics table produced a blank or
  partial summary with status 200. The endpoint now returns status 500
  for any failure other than a missing metrics table, which still
  returns an empty list. A row holding a NULL database name, size or
  connection count is now skipped rather than ending the scan early
  and hiding every database after it. (#519)

- Fix the Table Leaderboard and Index Leaderboard on the database
  dashboard listing `pg_catalog` and `information_schema` objects,
  each shown with zero rows or zero reads. Both leaderboards ranked
  every schema the collector records, and PostgreSQL reports zero
  counters for a catalog table it holds no statistics for, so on a
  database where every counter is zero, such as a standby or a
  server whose statistics were reset, catalog objects filled the top
  ten. Both leaderboards now leave out the system schemas that
  PostgreSQL leaves out of `pg_stat_user_tables` and
  `pg_stat_user_indexes`: `pg_catalog`, `information_schema` and the
  TOAST schemas. The `/api/v1/metrics/latest` endpoint gains an
  `exclude_system_schemas` query parameter for this purpose, and its
  existing `exclude_schemas` parameter is now documented in the API
  reference. The Vacuum Status section still includes the system
  schemas. (#499)

- Fix the collector opening more connections to a monitored server
  than `pool.max_connections_per_server` allows. The limit counted
  only connections in use, whilst each database on the server had its
  own pool that kept its connections open for
  `monitored_max_idle_seconds`, so a server with many databases held
  an idle connection for each of them. The limit now counts every
  connection the collector has open to the server, idle or in use,
  and idle connections to other databases are closed before a new one
  is opened. Every configuration reload also closed and reopened all
  of a server's connections even when nothing had changed, because
  the hash that detects a changed connection was computed over
  parameters in random order; the hash is now stable. (#539)

- Fix the server ignoring `llm.temperature: 0`. The configuration
  merge treated a temperature of 0 as unset, so the 0.7 default won
  and an operator could not ask for deterministic output. An explicit
  0 is now passed to the provider, whilst an omitted or negative value
  still falls back to 0.7. (#551)

- Fix the alerter paying for Tier 2 and Tier 3 anomaly analysis on
  candidates that could never raise an alert. Every candidate went
  through an embedding call and an LLM call before the alerter
  checked for an active blackout, an open anomaly alert on the same
  metric, connection and database, or re-evaluation and
  false-positive suppression, so a persistent condition bought both
  calls on every evaluation cycle only for the result to be
  discarded. Those checks now run before Tier 2, and a candidate
  that matches one is marked as processed without either call,
  linked to the open alert where there is one. The checks run again
  just before an alert is created, since a blackout or an
  acknowledgement can arrive during a slow Tier 3 call. (#568)

- Fix the alerter writing an anomaly candidate on every evaluation
  cycle for a condition that could not raise an alert. Tier 1 stored
  a candidate for each anomalous value even whilst an open anomaly
  alert, a database-scoped blackout or a suppression applied, so a
  persistent condition added a row per metric, connection and
  database every cycle, each later marked as processed and deleted.
  Tier 1 now runs the pre-tier checks first and stores no candidate
  when one applies. (#577)

- Fix anomaly candidates accumulating for ever after a configuration
  reload that left no tier after Tier 1 able to process them. At startup
  the alerter already disables anomaly detection when no Tier 2 or Tier
  3 provider is available, because Tier 1 alone is too noisy to alert
  on, but a reload did not repeat the check: the running detector kept
  storing Tier 1 candidates that nothing processed, and the retention
  cleanup only deletes processed candidates. A reload now applies the
  startup rule, Tier 1 stores no candidate unless Tier 2 or Tier 3 can
  process it, a processing run under way when the reload lands stops
  rather than alerting on the rest of its batch, and a candidate left
  unprocessed for longer than three times 100 Tier 3 timeouts (two and a
  half hours by default, and never less than one hour) is marked as
  processed with no final decision and counted in the log, so the
  backlog raises no stale alerts and ages out through the normal
  retention cleanup. (#581)

- Fix the alerter's anomaly baselines for
  `connection_utilization_percent` and the
  `pg_stat_activity.blocked_count`, `idle_in_transaction_seconds`,
  `max_query_duration_seconds` and `max_xact_duration_seconds` metrics
  counting background processes such as autovacuum workers,
  walsenders and the checkpointer, whilst the live values counted
  client backends only. The skewed baselines produced a steady stream
  of spurious anomaly candidates, each of which could incur paid Tier 2
  and Tier 3 calls. The baselines now count client backends only, and
  the `connection_utilization_percent` baseline divides each sample by
  the `max_connections` value in force when that sample was collected
  rather than by the current value. Each baseline cycle now also
  deletes the rows of a metric that it did not rewrite, such as an
  hourly bucket that no longer has enough samples, so rows built from
  the old values do not survive the upgrade. (#567)

- Fix the alerter's live `connection_utilization_percent` value
  dividing the newest activity sample by the newest `max_connections`
  setting even when that setting was recorded after the sample, for
  example just after a restart that changed `max_connections`. The live
  value now uses the setting in force when the sample was collected, as
  the baseline does, so the two agree for the same snapshot. (#596)

- Fix alerts staying active for ever on a server an operator has
  stopped monitoring. The probes of an unmonitored connection leave
  the staleness view, so every alert on it was judged to have a probe
  that is not reporting and was held open, whilst retention only
  reaps a cleared or acknowledged alert, so nothing removed them and
  nothing said why they were stuck. The alerter's cleanup pass now
  clears every active alert on a connection whose monitoring has been
  turned off, whatever the type of the alert, and rewrites its
  description to record that it was closed because monitoring of the
  server stopped rather than because the condition ended. No clear
  notifications are sent for those alerts, since nothing resolved the
  conditions they report. An alert on a stalled or unavailable probe
  is still held open as before. Alert retention also reaps
  acknowledged alerts again: it measured the age of a retired alert
  by its clear time, which an acknowledged alert never has, so an
  acknowledged alert was kept for the life of the installation. It
  now falls back to the time the alert was raised. (#500)

- Fix the top queries list reporting a query under every monitored
  database when it is filtered by database. The server named a
  query's database from the backends the collector happened to
  sample in the previous hour, and when none had been sampled it
  used the database the statistics were collected through instead;
  since those statistics are collected once through every database
  with `pg_stat_statements` installed, a filtered list then showed
  the same query, with the same calls, under each of them. The name
  now comes from the per-database statistics the collector records
  for every database it monitors, so the query appears under the
  database it actually ran in. A query in a database the collector
  cannot see still falls back to one of the collecting databases,
  but only to one, so the filtered and unfiltered lists agree. The
  query drill-down charts now read their data through the database
  the statistics were collected in, so they no longer come up empty
  for a query whose own database lacks the extension, and the
  `/api/v1/metrics/query-stats` endpoint resolves the database the
  same way as the list and no longer counts a query's calls once for
  every database it was collected through. (#508)

- Fix the AI analysis offering a Run button on generated SQL that
  could not be executed, so that a query naming a hallucinated column,
  a mistyped catalog reference or a role that does not exist failed
  only once the user had run it. Every SQL block in an analysis report
  is now checked as the report renders, through a new read-only
  endpoint, `POST /api/v1/connections/{id}/query/validate`, that plans
  each statement with `EXPLAIN` inside a read-only transaction and
  rolls that transaction back; the endpoint never executes the
  statement itself. Run is unavailable whilst the check is in flight.
  A statement PostgreSQL rejects shows the error beneath the block and
  keeps Run disabled behind a Run anyway button, and a statement
  outside the kinds the check plans, which are `SELECT`, `WITH`,
  `INSERT`, `UPDATE`, `DELETE`, `MERGE`, `VALUES`, `TABLE` and
  `EXPLAIN` without `ANALYZE`, stays runnable under a "Not validated"
  notice giving the reason; `EXPLAIN ANALYZE`, the DDL statements,
  `ALTER SYSTEM`, `VACUUM`, `SET`, `SHOW`, `GRANT`, `REINDEX`,
  `CLUSTER` and `ANALYZE` all fall into that group. A block carrying
  `$1`-style parameter placeholders is labelled a query template and
  offers no Run button at all, because such a query cannot run as
  written. The analysis prompts now require the model to call
  `get_schema_info` before naming a user object or a catalog column
  outside the built-in crib sheet, and forbid parameter placeholders
  in runnable blocks; alert analysis gained the `get_schema_info`
  tool, which it previously lacked. Where a finished report still
  contains a statement that fails validation, the analysis runs one
  repair round, feeding the validation errors back to the model before
  the report is shown. (#532)

- Fix the `test_query` MCP tool rejecting valid parameterised
  queries and reporting every statement of a multiple-statement
  query as invalid. The tool now plans a parameterised query with
  `EXPLAIN (GENERIC_PLAN)` on PostgreSQL 16 and later, rather than
  failing it for the missing parameter values, and it rolls the
  transaction back before retrying each statement individually, so
  that the per-statement results are no longer produced by an
  already aborted transaction. (#532)

- Fix the transaction throughput chart on the Performance Summary
  page counting a database's whole lifetime transaction count into
  one interval. The commits and rollbacks per second were derived by
  differencing the cluster-wide sum of the `pg_stat_database`
  counters, so a database created between two collector samples
  added its entire counter to that interval as a spike, whilst a
  database dropped between two samples turned the difference
  negative and flattened the interval to zero. The counters are now
  differenced for each database separately and only then summed, and
  an interval is discarded for a single database when its statistics
  were reset, when it was missing from the preceding sample, or when
  the sample has no predecessor in the selected range. Charts over a
  window in which databases were created or dropped therefore report
  lower, accurate rates where they previously showed a spike or a
  gap. (#469)

- Fix six of the nineteen `builtins.tools` switches on the server
  having no effect, because the configuration merge read their
  values from the configuration file and then discarded them: setting
  `list_connections`, `get_alert_history`, `get_alert_rules`,
  `get_metric_baselines`, `query_datastore` or `get_timeline_events`
  to `false` left the tool enabled. That mattered most for
  `query_datastore`, which then ran arbitrary read-only SQL against
  the datastore and could not be switched off at all. Every switch now
  takes effect. The `get_blackouts` tool, which the documentation and
  the example configuration both advertised as switchable, had no
  backing configuration field at all; the tool now has one and
  behaves like the rest. The `test_query` tool was advertised the
  same way, and is now permanently enabled alongside `read_resource`
  instead: the tool only validates SQL without executing the
  statement, and the server asks Ellie to check every statement
  through that tool before showing the statement to a user, so an
  operator who disabled the tool would leave the assistant calling a
  tool that is not registered. An existing `test_query: true` setting
  is harmless, but the key is no longer recognised and has been
  removed from the documented example and from
  `examples/ai-dba-server.yaml`. (#521)

- Fix the `pg_stat_statements` collector probe discarding the block
  timing columns on every modern server. The probe chose its query
  shape by looking for the version-specific columns in
  `information_schema.columns` with `table_schema = 'pg_catalog'`, but
  `CREATE EXTENSION` installs the view into the current schema, normally
  `public`, so both checks failed and the probe fell back to the
  PostgreSQL 12 query. Rows arrived with `shared_blk_read_time`,
  `shared_blk_write_time`, `local_blk_read_time` and
  `local_blk_write_time` stored as NULL and `toplevel` fixed at `TRUE`.
  The checks now resolve the view through the search path, exactly as
  the probe's own query does, so a relocated extension is detected in
  whichever schema it was installed, provided that schema is on the
  collector role's search path. (#439)

- Fix Ask Ellie failing with `Function call is missing a
  thought_signature in functionCall parts` on every question that
  needs a tool call when the LLM provider is Gemini. The server now
  echoes the signature Gemini attaches to each function call back on
  the next request, reports tool failures to Gemini instead of
  letting the model retry the identical call, and hides Gemini
  models that cannot hold a text conversation from the model list.
  (#425)

- Fix every cache hit ratio in the web client (the Cache Hit
  performance tile, the server dashboard's KPI sparkline and
  per-database cards, the database dashboard's KPI tile and Cache
  Hit Ratio Over Time chart, and the cluster dashboard's comparative
  chart) reporting a lifetime average since the last statistics
  reset, which could not move when a current problem appeared. The
  ratio is now computed from the change in `blks_hit` and
  `blks_read` between consecutive samples within each time bucket.
  Intervals with no block access render as a gap in the chart and
  '--' for the headline value instead of 0%, samples following a
  statistics reset are discarded rather than producing a bogus
  ratio, and the tooltips note that `blks_hit` counts only
  `shared_buffers` hits, so a lower ratio does not by itself
  indicate slow I/O. (#401)

- Enforce the `required_extension` field on alert rules. The alerter
  stored the field but never checked it, so rules that depend on
  `pg_stat_statements`, `system_stats` or Spock were evaluated against
  every connection. The alerter now reads the newest
  `metrics.pg_extension` snapshot for each connection and skips
  connections that lack the extension. An existing alert on a
  connection that lacks the extension is left active rather than
  resolved, so uninstalling an extension no longer reports the
  underlying condition as cleared. (#409)

- Fix the `metric_staleness` alert rule firing and clearing in a
  loop, which sent a notification pair every cycle for as long as a
  probe remained stale. The alert cleaner resolved the rule's metric
  through the metric registry, where the bespoke staleness metric
  has no entry, and treated the resulting lookup error as proof that
  the condition had gone away. The cleaner now distinguishes a
  metric it cannot evaluate, or a query that failed, from a metric
  that ran and reported nothing; only the latter clears an alert.
  Staleness alerts resolve through their own check against probe
  availability, the staleness evaluator applies the same cooldown
  guard as every other rule, and each stale probe on a connection
  now raises its own alert rather than overwriting a shared one.
  (#405)

- Fix five built-in alert rules that could never fire. The
  `wal_archive_failed` rule queried `metrics.pg_stat_archiver`, a
  table the collector never creates, and now reads the archiver
  columns of `metrics.pg_stat_wal`. The `transaction_wraparound`
  rule evaluated a hardcoded 50.0 and now reports the transaction
  ID age of the oldest database as a percentage of the
  wraparound limit, template databases included; `template0`
  does not allow connections, so autovacuum only reaches it on
  the anti-wraparound path, which makes it the database most
  likely to age while every user database stays fresh, and
  excluding templates left the rule silent in exactly that
  case. The dashboard's XID Age tile now counts templates for
  the same reason. The `high_max_connections` and
  `connection_utilization` rules required a `pg_settings` snapshot
  from the last hour, which a change-tracked probe stops
  producing on a stable server, and now read the newest stored
  snapshot. The `cpu_usage_high` rule keyed on a Windows-only
  column that is NULL on Linux and now derives the busy
  percentage on both platforms. The `checkpoint_warning` rule
  compared a per-probe-interval delta against an unreachable
  threshold and now counts requested checkpoints per hour, with a
  default threshold of 12. Tuned autovacuum settings are also
  honoured again by `autovacuum_not_running`, which previously
  always assumed the shipped defaults. (#406)

- Fix alerts flapping, latching, or clearing falsely when a metric
  stops reporting. The alert cleaner treated a latest-metric query
  that returned no row for an alert's connection and database, or no
  rows at all, as proof that the condition had resolved, so any gap
  in collection cleared the alert and the next sample raised it
  again. The metric registry now records, for each metric, whether a
  missing row means recovery. Metrics that emit a row for every
  healthy connection leave their alert active until fresh data shows
  the condition has ended, and the `metric_staleness` rule reports
  the probe that stopped; metrics that report only whilst the
  condition holds, or that describe an object an operator can
  legitimately drop, such as a replication slot or a standby, still
  clear on absence, but only when the collector probe behind the
  metric last collected inside the window that metric's query reads.
  Every metric bounds the age of the samples it reads, so a stopped
  collector empties a query exactly as a recovered condition does; the
  cleaner now checks that window first, and a probe that has stalled,
  that an operator has disabled, or that belongs to a connection which
  is no longer monitored leaves the alert active until somebody clears
  or acknowledges it. The check is made against the metric's own
  window rather than against a multiple of the probe's collection
  interval, so raising `collection_interval_seconds`, for every
  connection or for one, no longer leaves the cleaner quiet whilst
  ordinary collection empties the query. (#407)

- Fix the `slow_query_count` rule latching until a manual
  `pg_stat_statements_reset()`. The rule counted the queries whose
  `mean_exec_time` exceeded 1000 ms, a lifetime average since the
  last statistics reset that never decays, so a query that ran
  slowly once kept the count elevated whether or not it ran again.
  The count now covers only the queries that ran during the most
  recent probe interval, using an interval mean derived from the
  change in total execution time divided by the change in call
  count. The samples in the window are sorted once rather than
  twice, which cut the query's execution time by roughly a third on
  a fixture of 24,000 statement samples. (#407)

- Fix the `cache_hit_ratio_low` rule firing and clearing on
  identical data. The metric returned every delta row in its
  fifteen minute window with no ordering, and the threshold
  evaluator fired when any row violated the threshold whilst the
  alert cleaner stopped at the first row it saw, so one set of
  samples could produce a fire and a clear in the same cycle, or
  latch the alert when the oldest interval was the violating one.
  The metric now reduces to the newest qualifying delta for each
  connection and database, so both sides read the same value.
  (#407)

- Add a fifteen minute freshness cutoff to the
  `pg_replication_slots.inactive_count` and
  `pg_replication_slots.max_retained_bytes` metrics, which
  previously had none, so `replication_slot_retention_warn` and
  `replication_slot_retention_high` no longer keep firing on
  days-old samples after a collector stops or a connection stops
  being monitored. The windows on `pg_replication_slots.inactive` and
  `pg_node_role.subscription_worker_down` widened from five to
  fifteen minutes, because five minutes equalled the probe interval
  and a single late collection emptied the window, clearing the
  critical `replication_slot_inactive` and `subscription_worker_down`
  alerts. Unit tests now require every metric in the registry to
  bound `collected_at`, or to be allowlisted with a reason, and
  require every metric that clears on absent data to look back over
  at least three of its probe's seeded collection intervals;
  `pg_settings.max_connections` is the one allowlisted exception,
  since its change-tracked probe stores nothing whilst the
  configuration is unchanged. (#407)

- Split the server dashboard "Connections Over Time" chart into a
  Connections chart and a Sessions Established chart. The old chart
  plotted `numbackends`, a gauge bounded by `max_connections`,
  alongside `sessions`, a counter that climbs until the statistics
  are reset, so the counter set the scale and flattened the backend
  count into a featureless line. The Connections chart now shows
  backends against a `max_connections` reference line, and both
  titles state that the figures cover the monitored database, since
  the `pg_stat_database` probe reports on `current_database()` only.
  (#403)

- Fix the collector's partition dropper never enforcing
  `retention_days`, which could fill the metrics datastore's disk
  and take the Workbench down with it. Garbage collection was
  scheduled five minutes after process start and every 24 hours
  thereafter, with no record of when it last ran, so retention was
  coupled to unbroken process uptime; a collector that restarted
  more often than the startup delay never collected garbage even
  once, and each restart returned it to the beginning of the five
  minutes. A reporter saw partitions persist nine days past a
  seven-day window across more than a hundred restarts, with no
  dropper activity in the logs at all. The collector now records
  each completed pass in a new `maintenance_runs` table and times
  the next pass from that record rather than from process start, so
  an overdue collection runs shortly after startup however many
  times the process has restarted. This also closes the same gap
  for rolling deployments and node drains, which failed
  identically. A failed pass now backs off rather than retrying
  immediately. (#437)

- Fix the Query Plan panel in the Query Detail view of the web
  client showing a raw database error, such as `syntax error at or
  near "VACUUM"`, for statements that PostgreSQL cannot explain.
  Because `pg_stat_statements` records utility and maintenance
  statements alongside `SELECT` and DML, a Top Queries row can hold
  text such as a bare `VACUUM`, `ANALYZE`, or `REINDEX`. The panel
  now reports that query plans are not available for that type of
  statement, and no longer attempts a request that cannot succeed.
  Statements that PostgreSQL can plan, including a bare `TABLE`, are
  unaffected and still show their plans. Where PostgreSQL accepts a
  statement but returns no plan, as with
  `REFRESH MATERIALIZED VIEW`, the panel now says so plainly instead
  of showing the database's internal notice. (#368)

- Fix the "Connection Count" bar chart in the cluster dashboard's
  comparative section, which plotted a hardcoded value of one for
  every server rather than a real measurement. The performance
  summary endpoint (`GET /api/v1/metrics/performance-summary`) now
  reports an `active_connections` count per connection, taken from
  the sum of `numbackends` across the databases in the server's
  most recent `pg_stat_database` snapshot, and the chart plots that
  value. (#404)

- Fix both charts on the query drill-down page, "Execution Time
  Over Time" and "Calls Over Time", aggregating across every
  statement in the database instead of the query the user selected.
  The metrics time-series API (`GET /api/v1/metrics/query`) now
  accepts a `queryid` filter, and the query detail page passes the
  identifier of the selected query so that both series describe
  that query alone. (#404)

- Fix the collector and the alerter overriding a configuration file
  value whenever that value happened to match a command-line flag's
  built-in default, and ignoring a flag that an operator passed
  explicitly with its default value. Both services decided whether a
  flag had been supplied by comparing the flag's value against its
  own default, which cannot tell the two cases apart; for example,
  a collector configuration file setting `datastore.port: 6000`
  ignored `-pg-port 5432` on the command line. Both services now
  detect the flags that were actually present on the command line,
  so the documented precedence of defaults, then configuration file,
  then flags holds in every case. (#389)

- Stop a client that disconnects mid-request costing the server,
  collector or alerter a pooled database connection, and stop a
  rollback to a hung server holding a pool slot indefinitely; every
  transaction is now rolled back with its own five-second limit.
  (#381)

- Connection-privilege chips in the Admin Groups and Users panels
  now show the connection name instead of the internal numeric
  connection id. (#309)

- Fix the metrics time-series API (`GET /api/v1/metrics/query`)
  silently returning an empty HTTP 200 response, which the web UI
  rendered as a generic "No data available" message, whenever a
  monitored server's metric sample contained a NaN or Infinity value.
  Go's JSON encoder cannot serialize non-finite floats, so the encode
  failed silently after the response status had already been sent. The
  query path now treats a non-finite sample the same way it already
  treats a missing value from an underlying LEFT JOIN gap; the code
  carries the last known good value forward when one exists and skips
  the sample when none does, so a single bad reading degrades
  gracefully instead of blanking the whole chart. A JSON-encoding
  failure on this path is now logged loudly rather than silently
  swallowed, so any future occurrence surfaces in the server logs.

- Fix blank overview tiles and a Maintenance Info panel stuck on
  "Never" in the Table and Index object-detail dashboards of the
  web client. These panels requested the single most recent row of
  stats through the `limit`, `order_by`, and `order` query
  parameters, but the metrics API ignored those parameters and
  returned time-bucketed chart data instead. The API now honours
  these parameters and returns the most recent raw stat rows as
  real column values, validating `order_by` against the table's
  known columns before use.

- Fix the Table Size and Index Size fields rendering permanently as
  "--" on the Table and Index object-detail dashboards of the web
  client. No collector probe ever gathered relation size, so the value
  genuinely never reached the datastore rather than failing at query
  time as the two prior dashboard fixes did. The `pg_stat_all_tables`
  probe now collects `table_size` via `pg_table_size`, which covers
  heap, TOAST, free space map, and visibility map storage whilst
  excluding indexes. The `pg_stat_all_indexes` probe now collects
  `index_size` via `pg_relation_size` for each index. Both values are
  stored as raw byte counts that the web client formats for display.
  Collector schema migration Version 7 adds the two new columns to the
  `metrics.pg_stat_all_tables` and `metrics.pg_stat_all_indexes`
  partitioned parent tables, and PostgreSQL propagates them to every
  existing and future partition automatically. The web client's
  existing latest-row request reads the new columns with no further
  server or client changes.

- Fix the Activity Charts on the Table and Index object-detail
  dashboards rendering permanently blank, with the messages "No tuple
  operation data available", "No scan data available", and "No dead
  tuple data available" appearing even when the monitored server had
  completely normal, healthy activity. Those charts request computed
  metrics, including per-second rates such as sequential scans, index
  scans, and inserted, updated, or deleted rows, together with a
  dead-tuple percentage. The metrics API understood only literal, raw
  stored columns and could not compute a rate or a ratio, so it
  rejected these requests with an error that the web client silently
  rendered as missing data. The metrics API now computes a per-second
  rate for any counter column a dashboard requests by name; a request
  for `seq_scan_per_sec` computes the rate of change of the underlying
  `seq_scan` counter between samples. The API also computes a
  dead-tuple ratio metric for tables, reusing the rate and ratio
  calculations already applied elsewhere in the product. (#342)

- Fix embedding storage rejecting non-OpenAI providers with a
  dimension-mismatch error. The chat memory and anomaly detection
  embedding columns were hardcoded to `vector(1536)`, OpenAI's
  dimension, which broke Gemini (3072), Voyage (1024 or 512), and
  Ollama (384, 768, or 1024). The columns are now `halfvec(4000)`,
  and the workbench zero-pads every embedding to 4000 dimensions, so
  embeddings from any supported provider store and compare correctly.
  This widening introduces a hard ceiling: an embedding model that
  produces vectors with more than 4000 dimensions is not supported,
  because 4000 is pgvector's HNSW index limit for the `halfvec` type.
  The workbench rejects such a model with a clear error rather than
  truncating the vector. (#294)

- Fix the Estate Overview dashboard's KPI tiles (XID Age, Cache Hit
  Ratio, Transactions, and Checkpoints) and Event Timeline getting
  stuck on "No data" indefinitely after a brief backend restart or
  any transient API failure. Recovering required the user to click the
  sidebar's Refresh button or reload the page, because nothing retried
  on its own. The client uses no React Query or SWR; every panel hook
  refetched only when a single shared `lastRefresh` timestamp changed,
  and that timestamp advanced only when the sidebar's
  `GET /api/v1/clusters` call succeeded. A transient failure in an
  individual panel's fetch, or in the shared refresh call itself, left
  the affected panels blank with no automatic recovery. A shared
  `useRetryingFetch` hook now provides capped exponential backoff (3s,
  6s, 12s, 24s, capped at 45s) for the Event Timeline, the
  performance-summary tiles, the Estate KPI tiles, and the alerts
  panel. A manual refresh always pre-empts any pending retry, and the
  Estate KPI tiles show a subtle "Reconnecting..." indicator while a
  retry is pending, distinguishing that state from genuinely empty
  data.

- Granting "All Connections" access no longer deletes a group's
  specific per-connection grants. Previously, adding an All
  Connections READ grant destructively removed existing
  per-connection grants, silently reducing a connection's
  READ/WRITE access to READ; specific and wildcard grants now
  coexist, and the effective access for each connection is the
  higher of the two. (#302)

- Fix the Table and Index object-detail dashboards showing stale,
  pre-maintenance values in their overview tiles and Maintenance Info
  panel indefinitely, even after the collector recorded fresh, correct
  data. Running ANALYZE on a table corrected its live-tuple-count
  estimate downward, yet the dashboard kept showing the old, larger
  count and a stale or missing Last Analyze value. The latest-row mode
  of the metrics API (`GET /api/v1/metrics/query` with `limit` and
  `order_by`) ranked the table's entire history by the requested
  `order_by` column and used `collected_at` only to break exact ties,
  so it returned whichever historical sample had the highest column
  value rather than the most recent sample. Any column that can
  decrease over time, such as a tuple count after ANALYZE, VACUUM, or
  DELETE, or a dead-tuple count after VACUUM, could therefore return a
  permanently stale historical row. The query now reduces to each
  monitored entity's newest sample by `collected_at` first, then ranks
  those already-latest rows by the requested `order_by` column, so a
  request filtered to one table or index always returns that entity's
  true latest sample regardless of the sort column.

- Fix the Index object-detail dashboard's Scan Activity chart always
  showing "No index scan data available" for every index. The web
  client sent the index's own name as the `table_name` query
  parameter, but the metrics time-series query filtered on `relname`,
  so no table ever matched an index name and the request returned no
  rows. The time-series query path also had no way to filter by index
  name, so a table with several indexes would have blended all of
  their scan activity together. The metrics API
  (`GET /api/v1/metrics/query`) now filters on `indexrelname`, the
  client's metrics-fetching hook accepts a new `indexName` parameter,
  and the Scan Activity chart sends it instead of misusing the
  table-name parameter.

- Fix several dashboard charts rendering blank whenever their time
  series was perfectly flat, most visibly the Cache Hit Ratio Over
  Time chart for a new, essentially read-only sample database whose
  ratio held steady at 100% for its whole history. A flat series gave
  the value axis a zero-height range, with `min` equal to `max`, so
  the line or area had nothing to draw against and the chart appeared
  empty. The value axis now pads a small visible range around a flat
  value so the series renders, and it does so in a baseline-aware way
  for zero-anchored charts, such as bars and stacked or area fills, so
  their fill still renders from zero. (#336)

- Fix the Cluster Group settings dialog so it shows and preserves a
  group's description and its "Share with all users" setting, which
  previously appeared empty or unchecked and were lost when editing;
  the share flag is now persisted by the API. (#304)

- Harden the collector against clean-exit restart loops that could
  stop the Dashboard from showing Top Queries. The collector now
  logs which signal triggered its shutdown, rather than exiting
  silently, and the default monitored probe and pool wait timeout
  (`monitored_max_wait_seconds`) was raised from 60 to 120 seconds
  to give slow probes such as `pg_stat_statements` on large
  monitored databases more headroom before timing out. (#308)

- Harden the shipped Docker Compose collector service by running an
  init process as PID 1, adding a stop grace period for graceful
  shutdown, and raising the memory limit modestly from 256M to
  512M; the collector connection-pool and timeout options are now
  documented in the sample configuration. (#308)

- Fix the "Hide monitoring queries" toggle on the Server dashboard's
  Top Queries panel failing to hide the collector's and alerter's
  datastore query overhead. Only the collector's probe queries against
  monitored databases carried a marker, so its bulk `metrics.*`
  inserts, partition maintenance, and change-detection reads, together
  with the alerter's metric-evaluation queries, stayed in the panel
  whenever the metadata datastore shared a PostgreSQL instance with
  the monitored databases, which is the usual deployment. The toggle
  now hides those statements as well. Each statement is tagged
  individually rather than excluding the metadata database wholesale,
  so queries that other tools run against that same database remain
  visible. The server's own datastore traffic for
  sessions, RBAC, conversations and the timeline, and some of the
  collector's and alerter's configuration reads, still appear in the
  panel.

  On an existing installation the toggle only hides statements that
  PostgreSQL first recorded after the upgrade. `pg_stat_statements`
  identifies a statement by its parse tree, which ignores comments, so
  an entry already present keeps the untagged text it was first seen
  with and the filter never matches it; those entries run every
  collection cycle, so they are never evicted either. Run `SELECT
  pg_stat_statements_reset();` once on each monitored instance after
  upgrading for the toggle to take effect on statements already in the
  view. (#364)

- Fix the AI Overview and the server-info AI database analysis
  rendering blank with no error. The failure appeared when a local
  reasoning model served the request. Both paths capped their
  responses at a hardcoded 512 output tokens and ignored the
  configured `llm.max_tokens` value. A reasoning model counts its
  thinking tokens against that budget. The model therefore spent
  the whole budget before emitting any answer text. Both paths now
  honour `llm.max_tokens`, which defaults to `4096` tokens and
  previously governed only the streaming chat proxy. A response
  that carries no text is now reported rather than cached as an
  empty result. The `GET /api/v1/server-info/{id}/ai-analysis`
  endpoint returns `502` with a message that names the likely
  cause. (#399)

- Fix the collector testing the error from a failed configuration
  file load with `os.IsNotExist`, which does not unwrap the wrapped
  error and so never matched, leaving two branches unreachable. Both
  checks now use `errors.Is`, so a configuration file named with
  `-config` that does not exist reports "specified config file not
  found" along with the path rather than a generic load failure, and
  an auto-discovered configuration file removed between discovery
  and load falls back to the compiled-in defaults as intended
  instead of aborting startup. (#421)

- Fix the Disk Space chart and the Disk Usage KPI tile on the server
  dashboard averaging `used_space` and `free_space` across every
  mounted filesystem, including pseudo filesystems such as `tmpfs` and
  `devtmpfs`, so that the figures described no real filesystem. Both
  now describe a single real filesystem, chosen with a new Filesystem
  selector above the chart and defaulting to the filesystem closest to
  full, with the mount point shown in the tile label and the chart
  title; pseudo filesystems are excluded. The usage percentage is now
  derived from the filesystem's reported total size rather than from
  used plus free space, which differ on any filesystem with reserved
  blocks. The `GET /api/v1/metrics/query` endpoint gained a
  `mount_point` query parameter, which filters both the time-series
  and the latest-row responses. The alerter's disk usage threshold
  metric took the highest usage across all mounts and so was pinned at
  100% on any host with a squashfs mount, because a squashfs image is
  by construction fully used; the metric now ignores pseudo
  filesystems, matching the dashboard. (#428)

- Fix the collector running every past-due probe immediately at
  startup, with no stagger and no limit on how many ran at once. On a
  restart, every probe whose interval is shorter than the outage is
  past due, so concurrency scaled with the number of monitored
  connections multiplied by their probes; that burst exhausted a
  modest memory limit, and because the resulting restart put every
  probe back in the past-due state, the collector never recovered on
  its own. A probe that is past due or has never run now waits out a
  random delay, drawn from zero up to the smaller of its collection
  interval and the new `scheduler.startup_jitter_seconds` setting
  (60 seconds by default, with 0 disabling the stagger), and its timer
  is realigned afterwards so the offset also spreads out steady-state
  collection. Every probe execution now holds a slot in a global
  semaphore bounded by the new `scheduler.max_concurrent_probes`
  setting (8 by default), so the memory and connection demand of
  active probe execution is capped by that setting rather than
  growing with the number of monitored connections multiplied by
  their probes; the scheduler still runs one goroutine per
  connection and probe pair, so that baseline continues to scale
  with the number of monitored connections. A probe holds its slot
  until the execution finishes or reaches
  `pool.monitored_max_wait_seconds`, so the new
  `scheduler.max_concurrent_probes_per_connection` setting (2 by
  default, and clamped to `scheduler.max_concurrent_probes`) caps how
  many of those slots a single monitored connection may hold at once;
  without the ceiling, one server that accepts connections but answers
  slowly demands more slots than the cap provides and queues the
  probes of healthy connections behind its own. (#441)

- Fix anomaly detection ignoring the hourly and daily baselines the
  alerter had been writing. Baseline selection took the first row
  returned by a query ordered alphabetically by `period_type`, which
  was always the global `all` row, so seasonality was never applied
  and the per-period warmup thresholds were unreachable. The engine
  now prefers the hourly baseline for the current hour, then the
  daily baseline for the current weekday, then the global baseline,
  and uses the first of those that passes its warmup gate; when none
  is warm, detection is suppressed for that value. Hour and weekday
  are derived in UTC both when baselines are written and when one is
  selected. The default `baselines.lookback_days` rises from 7 to 15:
  a baseline's span can never exceed the lookback, so at 7 days the
  daily tier's 336 hour warmup span could never be met and the daily
  step was silently skipped. The alerter now logs a warning on each
  baseline cycle for any warmup tier whose `min_span_hours` exceeds
  the lookback. Operators who set `lookback_days` explicitly should
  raise it to at least 15, or shorten `warmup.daily.min_span_hours`
  to match. (#408)

- Fix anomaly detection being permanently disabled for the 13 of 31
  registry metrics that have no historical query. The alerter built a
  fallback baseline for those metrics from a single current sample,
  which could never pass the warmup gate, and rewrote it every
  baseline cycle. The fallback path is removed; such metrics are now
  skipped by baseline calculation and detection, and leftover
  baseline rows for them are deleted on each baseline cycle. (#408)

- Fix anomaly detection mixing up databases on multi-database
  connections. Baseline lookup ignored the database name, the current
  value was taken from whichever database happened to be listed
  first, and the anomaly candidate was written without a database
  name, so alert deduplication collapsed every database on the
  connection. Baseline lookup, value selection and candidate creation
  are now all scoped to the database, so per-database metrics such
  as `cache_hit_ratio`, `deadlocks_delta` and `temp_files_delta` are
  scored against their own database's baseline and deduplicated per
  database. Each metric's latest values are also fetched once per
  rule rather than once per rule per connection. Active anomaly
  alerts for these three metrics raised before the upgrade carry no
  database name and so no longer match the per-database
  deduplication; the first detection after upgrading may add a
  second alert alongside such a row, which should be cleared by
  hand as anomaly alerts are not resolved automatically. (#408)

- Fix a probe staleness alert clearing itself at the moment collection
  on that probe stopped, which left an operator with no active alert
  for a server that had gone quiet. The alerter's cleanup pass read a
  staleness view that omits any probe which is unavailable, disabled,
  attached to a connection that is no longer monitored, or has never
  collected, and it treated absence from that view as proof that
  nothing was left to be stale about, so a probe that went unavailable
  (a monitored server losing an extension, or a probe run timing out)
  cleared the `metric_staleness` alert silently at debug log level. A
  probe that has gone unavailable now keeps any staleness alert that
  has already fired for it, and the alert's description is rewritten
  to say that collection has stopped and to give the recorded reason;
  the title is unchanged, so the alert stays recognisable in
  notification history. The rewritten description reverts to the
  evaluator's own wording once the probe collects again, and also on
  the way out when a held alert clears because an operator disabled
  the probe or because its connection is no longer monitored, so
  neither the clear notification nor the stored alert history
  announces the resolution in the words "Collection has stopped ...".
  On that clearing path the wording is rebuilt from the connection and
  probe configuration rows the staleness view joins against, so a held
  alert whose connection has gone altogether, or whose lookup fails,
  still clears carrying the held text. The line
  reporting the hold is logged once, when the decision or the recorded
  reason changes, rather than on each 30 second cleanup cycle. A probe
  that is absent because an operator disabled it, or because its
  connection is no longer monitored, still clears the alert, since
  both are deliberate actions, and both outcomes are now logged at the
  normal log level rather than at debug level. The staleness evaluator
  is unchanged and still skips unavailable probes, because an
  unavailable probe is a normal steady state for a server without the
  extension a probe needs, and raising a new alert for one would leave
  a permanent alert on every such probe; a probe that goes unavailable
  before its staleness alert has fired is reported by the new
  `probe_unavailable` rule instead. (#465)

- Make `ai-dba-server -delete-user` ask for confirmation in every case.
  When the username was typed at the prompt rather than given with
  `-username`, the command read the confirmation through a second input
  buffer that never saw it, and deleted the account without asking;
  it did the same whenever the confirmation could not be read at all.
  The prompts now share one input buffer, and any answer other than
  `y` or `yes`, including none, cancels the deletion. The
  `-update-user` prompts had the same split buffer and now share one
  too. (#588)

- Drop a connection's topology relationships from its old cluster
  when it moves to another one. `PUT /api/v1/connections/{id}/cluster`
  and `POST /api/v1/clusters/{id}/servers` changed the connection's
  cluster but left the relationships naming it, so the old cluster
  kept showing edges to a server that was no longer a member. Both
  now delete those relationships, whichever end the connection is
  on, in the same transaction as the move, and keep any it already
  has in its new cluster. Saving a server's relationships now
  rechecks, under a row lock, that the server and every target are
  still members of the cluster, so a move made whilst the save is in
  progress can no longer leave a relationship behind; the save
  answers 400 instead. Topology auto-detection applies the same
  rule when it moves a connection to another cluster (#719).
  Relationships left behind by earlier moves are not removed
  retrospectively. (#707)

### Removed

- Drop support for PostgreSQL 14, which reached end of life on 12
  November 2026; PostgreSQL 15 is now the oldest supported version, for
  both monitored servers and the datastore.

- Drop support for building the web client with Node.js 20. The
  `engines` field in the client's `package.json` now requires Node.js
  22.12 or later, where release 1.0.0 also accepted Node.js 20.19 or
  later on the 20.x line, and the Vitest 5 test runner that the client
  now uses requires Node.js 22.12 or later as well. Continuous
  integration tests the client on Node.js 22, 24 and 26.

- Remove the hard-coded allow-list of embedding model names, which
  rejected any model the OpenAI, Voyage AI, or Gemini provider had
  not been told about, whether the model was newly published by the
  provider or served under its own name by a local model server. The
  configured model name is now passed to the provider unchanged, so
  any model the provider accepts can be used, including models served
  by an OpenAI-protocol-compatible local server such as llama.cpp or
  vLLM. The per-provider defaults still apply when the configuration
  leaves the model empty, and an embedding wider than 4000 dimensions
  is still rejected with a dimension error when it is stored or used
  as a query vector. The alerter previously cut every embedding to
  1536 dimensions before that check could run, silently truncating
  any wider model; it now keeps the model's native width, matching
  the server. Anomaly embeddings stored before this change by a model
  wider than 1536 dimensions remain at the truncated width, so their
  similarity to new embeddings is lower than it would otherwise be
  until they age out of the retention window. (#427)

- Retire the `table_bloat_ratio` alert rule, which duplicated the
  `dead_tuple_ratio` rule with a different denominator and fired on
  the same tables at a different threshold. The built-in rule is now
  disabled by default and its metric is no longer collected by the
  alerter; the rule definition remains so that historical alerts stay
  attributable, and any of its alerts that were active at upgrade
  time are cleared. Use `dead_tuple_ratio` to monitor table
  maintenance. (#409)

### Security

- [GHSA-q38q-fvcv-jx25](https://github.com/pgEdge/ai-dba-workbench/security/advisories/GHSA-q38q-fvcv-jx25)
  (Critical): stop a database name override redirecting a monitored
  connection and exposing its stored credentials. The override
  accepted by `POST /api/v1/connections/{id}/query`, by the MCP
  tools that take a `database_name` argument and by a saved MCP
  session was inserted into the connection string without escaping,
  so any user with read access to one connection could have the
  server connect to another host with that connection's stored
  username and password, or override other driver settings. The
  connection string is now built with the name escaped, and a name
  that cannot name a real database, being empty, longer than 63
  bytes or containing a control character, is refused. (#530; PR
  #538)

- Breaking: [GHSA-68mj-c35x-m57h](https://github.com/pgEdge/ai-dba-workbench/security/advisories/GHSA-68mj-c35x-m57h)
  (High): enforce the scope of an API token owned by a superuser.
  The authorisation checks returned early on the owner's superuser
  status before consulting the token's scope, so a token scoped to
  one connection, MCP tool or admin permission carried full
  superuser access, and publicly available MCP tools ignored a
  token's tool scope whoever owned it. Each check now intersects the
  owner's rights with the token's scope. A `read` connection scope
  still lets a token acknowledge alerts and manage blackouts on that
  connection, whilst a blackout covering a cluster, a group or the
  estate needs the all-connections entry. A connection scope that
  mixes the `All Connections` entry with particular connections, or
  names a connection twice or a negative ID, and an admin permission
  scope naming an unknown permission, are refused with
  `400 Bad Request`, and any change that would leave no enabled
  superuser is refused with `409 Conflict`. Existing integrations
  may break: a token that carries an explicit scope, most often one
  owned by a superuser, will receive `403 Forbidden` where it
  previously succeeded, and no configuration option restores the
  old behaviour. Review every scoped token before upgrading; where
  one is refused afterwards, clear its scope, add the relevant
  wildcard, or narrow what the token is asked to do. (#471, #482;
  PR #528)

- [GHSA-j7xf-vm5c-vwcf](https://github.com/pgEdge/ai-dba-workbench/security/advisories/GHSA-j7xf-vm5c-vwcf)
  (High): stop read-only users running writes on monitored
  databases. The query endpoint and the MCP query tools judged a
  statement read-only from its first keyword, so a crafted
  `EXPLAIN ANALYZE` of a data-modifying statement could pass the
  write-access check and run outside the read-only transaction, and
  a `SELECT` that calls a side-effecting function such as
  `pg_terminate_backend()` or `pg_reload_conf()` ran as a read. An
  `EXPLAIN` is now classified by the statement it explains;
  `SELECT INTO`, a row-locking `SELECT`, a `WITH` query containing
  `MERGE`, and a `SELECT` that calls a documented PostgreSQL or
  common extension function that signals or changes server state
  now count as writes, needing write access and the confirmation
  prompt. Functions called through a user-defined wrapper or view
  are not detected. The MCP tools apply the same check:
  `query_database` refuses such a `SELECT`, `execute_explain`
  refuses to run `EXPLAIN ANALYZE` on it, and `test_query` and
  `count_rows` refuse it. The statements of a confirmed write now
  run on a single connection, so a `BEGIN` and `COMMIT` in the same
  request take effect together, and a request that leaves a
  transaction open is rolled back and reports an error. (#530, #646;
  PRs #538, #659)

- [GHSA-fc39-23x3-g3v4](https://github.com/pgEdge/ai-dba-workbench/security/advisories/GHSA-fc39-23x3-g3v4)
  (High): stop the `manage_users` permission granting superuser
  status. The create and update user endpoints accepted
  `is_superuser` from any caller holding `manage_users`, which a
  group can be granted, so such a user could make themselves or
  another account a superuser, reset a superuser's password and sign
  in as them, or delete superuser accounts.
  `POST /api/v1/rbac/users` and `PUT /api/v1/rbac/users/{id}` now
  refuse a request carrying `is_superuser` with `403 Forbidden`
  unless the caller is already a superuser, and editing or deleting
  an account that is a superuser now needs a superuser too, checked
  inside the change's own transaction. (#497, #588; PRs #553, #604)

- [GHSA-xj7f-8wf7-q543](https://github.com/pgEdge/ai-dba-workbench/security/advisories/GHSA-xj7f-8wf7-q543)
  (High): stop the `manage_token_scopes` permission working as a
  route to superuser. A holder could create a token for any user,
  superusers included, and widen or clear the scope of any token a
  superuser did not own, and so act as that account. A caller who
  is not a superuser can now create a token only for themselves, and
  widen or clear the scope only of their own tokens; any holder can
  still narrow or delete any token, but a scope change to someone
  else's token must narrow it in every scope type. The refusal is
  `403 Forbidden`, and the owner's superuser status is checked inside
  the change's own transaction. A scope change naming an unknown MCP
  privilege is refused with `400 Bad Request`, a token caller's scope
  change is refused with `409 Conflict` if the target token's scope
  changes in the meantime, and a scope update that sets several scope
  kinds is written in one transaction. In the web client, a user who
  is not a superuser sees the token owner fixed to themselves, is
  offered only narrowing choices when editing someone else's token,
  and no longer sees edit or delete actions on a superuser's token.
  (#522, #607; PRs #661, #610)

- [GHSA-w678-xh7h-7gvc](https://github.com/pgEdge/ai-dba-workbench/security/advisories/GHSA-w678-xh7h-7gvc)
  (High): stop a connection's `hostaddr` bypassing the host and port checks,
  which allowed server-side request forgery (SSRF) and disclosure of
  the connection's stored credentials to an arbitrary target. The
  connection string prefers `hostaddr` to `host`, but only `host`
  passed the `connection_security` checks, so a permitted host name
  could front any internal address, and a crafted `hostaddr` could add
  a second target and a port that no check examined. Release 1.0.0 is
  affected. A `hostaddr` must now be a literal IP address and passes
  the same blocklist, allowlist and internal network checks as `host`,
  and a `host` containing `,`, `/`, `?`, `@`, `#`, `%` or whitespace
  is refused, as is a `host` with a `[` or `]` that does not enclose a
  single IPv6 literal. The server and the collector also refuse a
  stored connection with such a `host` or a `hostaddr` that is not an
  IP address before connecting, and connection string errors returned
  by the API and the MCP tools are now generic, so they no longer echo
  SSL file paths or passwords.

- [GHSA-82cj-f67f-fc5x](https://github.com/pgEdge/ai-dba-workbench/security/advisories/GHSA-82cj-f67f-fc5x)
  (High): stop a quote in a database name, user name or password
  injecting settings into the collector's connection strings. The
  collector escaped a single quote in a connection string value by
  doubling it, but libpq and pgx expect a backslash, so the quote ended
  the value early and the rest was read as further settings. A user
  who can only create a database on a monitored server could name it so
  that the collector connected to a host of their choosing and sent it
  the monitoring role's credentials, or read SSL files outside
  `connection_security.ssl_cert_dir`. Release 1.0.0 is affected.
  Connection string values are now escaped as libpq specifies.

- Breaking: [GHSA-2h8m-pf3h-xwpf](https://github.com/pgEdge/ai-dba-workbench/security/advisories/GHSA-2h8m-pf3h-xwpf)
  (Medium): limit the `query_datastore` MCP tool to the connections
  the caller can read. The tool ran read-only SQL over the whole
  datastore, so any caller holding the tool privilege, including an
  API token scoped to one connection, could read the collected
  metrics, configuration and connection records of every monitored
  server. The tool is now structured: it rejects a `sql` or `query`
  argument, and a client must name a `source` and describe the query
  with `columns`, `connection_ids`, a time range, `filters`, a
  `shape` (`rows`, `latest` or `aggregate`), `group_by`,
  `aggregation`, `buckets`, `order_by` and paging instead.
  Connection-specific rows cover only the connections the caller can
  see, further limited to an API token's connection scope;
  estate-wide configuration rows, such as alert rules, alerter
  settings, blackouts and probe settings, remain readable through an
  explicit list of columns, and stored connection passwords and
  certificates are never available. Settings, HBA options, statement
  text, connection errors and alert text that can hold a credential
  are masked on a best-effort basis. Metric sources default to the
  last hour for every shape, `page_size` defaults to 100 and is
  capped at 1000, and `explain` returns the plan without executing
  the query, for callers who can access every connection. A group
  grant or token scope that includes `query_datastore` also gives
  access to the new `describe_datastore` tool, and counter rates and
  deltas remain the job of `query_metrics`. (#566; PR #638)

- [GHSA-rxm6-9223-c78c](https://github.com/pgEdge/ai-dba-workbench/security/advisories/GHSA-rxm6-9223-c78c)
  (Medium): mask credentials in collected settings, HBA rules and
  statement text. The collector stored, and the server returned
  unmasked to any user with read access to the connection, values
  that can carry secrets: the replication password in
  `primary_conninfo`, secrets embedded in `archive_command`,
  `archive_cleanup_command`, `restore_command` or
  `recovery_end_command`, the `ldapbindpasswd` and `radiussecrets`
  options in `pg_hba.conf`, and passwords in captured statement text
  such as `ALTER ROLE` with a `PASSWORD` clause. The `pg_settings`,
  `pg_hba_file_rules`, `pg_stat_activity`, `pg_stat_statements` and
  `spock_exception_log` probes now store these values as `********`,
  keeping a shell command's program name, and collector schema
  migrations 24 to 26 mask the rows already stored; migration 26
  reads the whole of each statement table, so it can take a while on
  a large datastore. The server masks the same values again in
  `GET /api/v1/metrics/latest`, the latest-row mode of
  `GET /api/v1/metrics/query`, `GET /api/v1/metrics/top-queries` and
  the configuration change events from `GET /api/v1/timeline/events`.
  The alerter masks passwords in the descriptions of connection
  error alerts, collector schema migration 27 masks those already
  stored, and the server masks alert descriptions and AI analyses in
  `GET /api/v1/alerts` on a best-effort basis. A change to a password
  or to a command's arguments alone is no longer recorded as a
  configuration change. Masking cannot recall a value that has
  already been read, and old values can survive in dead tuples, the
  WAL, earlier backups of the datastore and notifications already
  sent, so rotate any password or secret that these settings or
  statements held whilst an earlier version was collecting. (#643,
  #670, #676, #679, #680; PRs #658, #671, #685, #693)

- [GHSA-c57h-cq9p-fpqq](https://github.com/pgEdge/ai-dba-workbench/security/advisories/GHSA-c57h-cq9p-fpqq)
  (Medium): stop the `query_database` MCP tool connecting to hosts
  named in the query text. Called without a `connection_id`, the
  tool connected to a `postgres://` connection string found in the
  query, without checking that it was a registered connection the
  caller could access. The tool now runs only on the given
  `connection_id`, after the usual access check, or on the caller's
  selected connection, and any connection string in the query text
  reaches PostgreSQL as part of the SQL; to query another database on
  a stored connection, pass `connection_id` with `database_name`. The
  tool is also now read-only for every caller: writes, DDL, a
  `SELECT` that calls a side-effecting function and a query holding
  more than one statement are refused, even for a superuser. It stops
  a statement once it has read `limit` rows, a trailing `--` comment
  no longer hides the `LIMIT` and `OFFSET` it adds, so asking for the
  next page now advances, and a query ending in a semicolon no longer
  fails with a syntax error. (#662, #663; PR #692)

- [GHSA-cwr7-xx93-fqjv](https://github.com/pgEdge/ai-dba-workbench/security/advisories/GHSA-cwr7-xx93-fqjv)
  (Medium): stop a holder of the `manage_connections` permission
  updating, deleting or sharing a private connection they cannot
  read. `PUT` and `DELETE` on `/api/v1/connections/{id}` skipped the
  connection access check for such a caller, who could edit or
  delete another user's private connection, mark it shared, or point
  it at a different host whilst keeping the stored password. Both
  now answer `404 Not Found` for a connection the caller cannot see,
  exactly as for a missing one; a superuser is unaffected. (#710; PR
  #720)

- [GHSA-34h3-vcf9-7f7f](https://github.com/pgEdge/ai-dba-workbench/security/advisories/GHSA-34h3-vcf9-7f7f)
  (Medium): stop a monitored connection or a notification channel reaching an
  internal address that the `connection_security` checks should have
  refused. The internal ranges left out the IPv6 unspecified address
  `::`, which reaches the local host, and the IPv6 ranges that embed an
  IPv4 address, so a connection host, `hostaddr` or webhook URL could
  name them. The connection checks also ran only when a connection was
  saved, so a host name could pass and later resolve to an internal
  address (DNS rebinding). The alerter likewise checked a webhook
  channel's host before delivery and then resolved the host again to
  connect, and checked Slack, Mattermost and email (SMTP) channels not
  at all. The server's "send test notification" path
  checked a webhook, Slack, Mattermost or email channel's host and then
  resolved the host again to connect. Release 1.0.0 is affected. The
  server now refuses unspecified, link-local and cloud metadata
  addresses for a monitored connection whatever its
  `connection_security` settings, applies those settings to every other
  address the connection resolves to each time it connects, and
  connects only to the addresses that pass; the collector refuses unspecified,
  link-local and cloud metadata addresses each time it connects; the
  alerter resolves the host of every notification delivery, on every
  channel, and connects only to an address that its delivery policy
  permits; the server's test send, on every channel, refuses
  unspecified, link-local and cloud metadata addresses and then applies
  the server's `connection_security` rules to every address that the
  send connects to, answering a refusal with a generic 400 error (a 502
  for Telegram); and the internal ranges now include `::`, `::/96`,
  `::ffff:0:0:0/96`, `64:ff9b::/96`, `64:ff9b:1::/48`, `2002::/16` and
  `fec0::/10`. The always-refused cloud metadata addresses are
  `fd00:ec2::254`, `fd00:ec2::23`, `fd20:ce::254` and
  `100.100.100.200`, and an address in `64:ff9b:1::/48` is also refused
  when the IPv4 address at any RFC 6052 offset within the prefix is in
  `169.254.0.0/16` or is `100.100.100.200`. A test send uses the server's `connection_security` settings and a delivery
  uses the alerter's `notifications.allow_internal_networks` option, so
  one can succeed where the other is refused; see
  [Test Sends](admin-guide/notification-channels/index.md#test-sends).

- [GHSA-cj7p-8h5w-c4xr](https://github.com/pgEdge/ai-dba-workbench/security/advisories/GHSA-cj7p-8h5w-c4xr)
  (Medium): stop a user who can create a connection making the server open any
  file it can read. The server reads a connection's SSL certificate,
  key and root certificate files when it parses the connection string,
  even under `sslmode=disable`, and the error revealed whether a file
  existed. These paths must now be absolute and resolve, following
  symbolic links, to a location inside the directory named by the new
  `connection_security.ssl_cert_dir` option; the server checks them
  when a connection is created or updated and again before connecting.
  The collector, which also reads these files when it connects, checks
  each stored connection against its own
  `connection_security.ssl_cert_dir` option before connecting, and
  does not monitor a connection that fails the check. A root
  certificate value of `system` is always allowed. Release 1.0.0 is
  affected.

- [GHSA-7jmj-836r-3w4r](https://github.com/pgEdge/ai-dba-workbench/security/advisories/GHSA-7jmj-836r-3w4r)
  (Medium): stop the server writing database passwords to its log and returning
  them in errors. The server masked only the password in the user
  information of a URI connection string, so a password in a
  keyword/value connection string, such as one set through
  `PGEDGE_POSTGRES_CONNECTION_STRING`, or in a `password` or
  `sslpassword` parameter appeared in the `[DATABASE]` log when
  `PGEDGE_DB_LOG_LEVEL` was `info` or higher, and in MCP tool output
  that names the default connection. A metadata load for a connection
  that the server did not hold also returned the unmasked connection
  string in its error. Release 1.0.0 is affected. The server now
  masks `password` and `sslpassword` parameters in both connection
  string forms, and the metadata load and query connection errors no
  longer quote the connection string.
  Rotate any password that may have reached a log.

- Update `github.com/jackc/pgx/v5` from 5.9.2, as used in release
  1.0.0, to 5.12.0 (High), fixing two driver vulnerabilities.
  [GHSA-j38q-h3ph-jjpq](https://github.com/advisories/GHSA-j38q-h3ph-jjpq)
  allowed SQL injection in simple-protocol batches when a queued
  query ended in a `--` comment, and
  [GHSA-95fj-3fxw-g62g](https://github.com/advisories/GHSA-95fj-3fxw-g62g)
  skipped the `require_auth` and `channel_binding` checks when a
  server omitted `AuthenticationOk`, so a rogue or
  man-in-the-middle PostgreSQL server could be accepted. Neither is
  reachable from the code in release 1.0.0, which sends no query
  batches and never sets `require_auth` or `channel_binding`; the
  second could affect only a connection string that an operator
  wrote with either option, such as one in
  `PGEDGE_POSTGRES_CONNECTION_STRING`.

- Update `golang.org/x/text` from 0.33.0, as used in release 1.0.0,
  to 0.44.0, fixing an infinite loop on invalid input
  (CVE-2026-56852) and a panic when parsing crafted input in the
  `secure/precis` package (CVE-2026-56851).

- Build with, and require, Go 1.26.11 in place of the Go 1.26.2 used
  for release 1.0.0, fixing the following standard-library
  vulnerabilities reachable from the code in that release:

    - in `net/http`, covering HTTP/1 and HTTP/2, CVE-2026-97054
      (HTTP/1 server crash from a `MaxBytesReader` header race),
      CVE-2026-97032 (HTTP/2 server crash from an HPACK encoder
      race), CVE-2026-78659 (HTTP/2 server memory exhaustion through
      `Trailer` headers), CVE-2026-78669 (excessive CPU from repeated
      window changes), CVE-2026-78663 (double flow-control refund on
      HTTP/2 server streams), CVE-2026-78660 (HTTP/2 transport
      accepting malformed framing headers), CVE-2026-33814 (HTTP/2
      transport infinite loop on a bad `SETTINGS_MAX_FRAME_SIZE`),
      CVE-2026-94439 (HTTP/1 server desynchronisation after a 2xx
      `CONNECT` response), CVE-2026-56866 (HTTP/1 client
      desynchronisation after a `CONNECT` rejection) and
      CVE-2026-56853 (`ReadHeaderTimeout` not applied to the
      unencrypted HTTP/2 check).
    - in `crypto/tls` and `crypto/x509`, CVE-2026-111943 (distrust of
      compromised intermediate certificates), CVE-2026-56862
      (unbounded post-handshake messages), CVE-2026-97031 (malformed
      Encrypted Client Hello outer extension references),
      CVE-2026-42505 (Encrypted Client Hello privacy leak) and
      CVE-2026-27145 (inefficient hostname parsing in `crypto/x509`).
    - in `html/template`, CVE-2026-39826 and CVE-2026-39823 (escaper
      bypasses leading to cross-site scripting) and CVE-2026-56858,
      CVE-2026-94448 and CVE-2026-97030 (JavaScript context tracking
      errors).
    - in parsing and encoding, CVE-2026-33818 (`encoding/asn1`
      recursion depth), CVE-2026-56859 (`encoding/xml` recursion
      depth), CVE-2026-94440 (MIME header memory limit bypass in
      `net/textproto` and `mime/multipart`), CVE-2026-42507
      (unescaped input in `net/textproto` errors), CVE-2026-42499 and
      CVE-2026-39820 (quadratic parsing in `net/mail`),
      CVE-2026-56860 (quadratic complexity in `net/url`) and
      CVE-2026-39821 (Punycode label validation in `idna`).
    - in `net`, CVE-2026-39836 (panic in `Dial` and `LookupPort` on a
      NUL byte, on Windows only).

- Update `golang.org/x/crypto` to v0.58.0 in every Go module, fixing
  the advisories against its `ssh`, `ssh/agent` and `ssh/knownhosts`
  packages, along with `golang.org/x/text` v0.44.0 and, in the server,
  `github.com/go-jose/go-jose/v4` v4.1.9.

- Drop trust in eight compromised eMudhra intermediate CAs
  (CVE-2026-111943). Go 1.26.10 and later, and Go 1.27.3 and later on
  the 1.27 line, add them to the `crypto/x509` denylist, and the
  collector, server and alerter now build with Go 1.26.11; Go 1.27.0
  to 1.27.2 remain vulnerable. The documentation build's `certifi`
  pin moves to 2026.10.23, which removes them.

- Refuse a probe, alert or notification channel override written
  at cluster or group scope unless the caller can see every
  connection in that cluster or group (#716). Seeing one member
  was previously enough to change the overrides that apply to
  all of them, including connections the caller cannot see. Such
  a write, through the override endpoints or through
  `PUT /api/v1/probe-configs/{id}` on a cluster or group
  configuration, now answers 403 with the same message
  as a caller without the permission, so the refusal does
  not reveal which members are hidden or how many. The same rule now
  applies to deleting a cluster or cluster group and to moving a
  cluster to another group, including the auto-detected
  `server-{id}` and `cluster-spock-{prefix}` clusters, since each
  changes the overrides reaching every member. Removing a
  connection the caller cannot see from a cluster, through
  `DELETE /api/v1/clusters/{id}/servers/{connectionId}`, now
  answers 404 as for a connection that is not a member, rather
  than detaching it and revealing that it belonged to the
  cluster. Superusers and users with a grant on all connections
  are unaffected, and reading cluster and group overrides is
  unchanged.

- Refuse a blackout or blackout schedule created, updated,
  stopped or deleted at cluster or group scope unless the caller
  can see every connection in that cluster or group (#732). A
  user with `manage_blackouts` could previously silence alerts on
  connections they cannot see, by naming a cluster or group that
  holds them. Such a write now answers 403 with the same message
  as a caller without the permission, as for
  overrides (#716). A blackout or schedule whose connection,
  cluster or group the caller cannot see at all now answers 404
  as though it did not exist; for an API token, that includes
  creating one on a server outside the token's connection scope,
  or moving a schedule onto one, which previously answered 403.
  Creating, updating, stopping or deleting an estate-wide
  blackout or schedule, or moving a schedule onto or off the
  estate, now needs the caller to see every connection, and
  answers the same 403 otherwise. Creating a blackout or
  schedule, or moving a schedule, onto a connection, cluster or
  group that does not exist now answers 404 rather than 500.
  Superusers and users with a grant on all connections are
  unaffected, and reading blackouts is unchanged.

- Refuse a change to an alert rule, a global probe
  configuration, or a notification channel or its email
  recipients unless the caller can see every connection (#744).
  Each of these applies to the whole estate, so a user with
  `manage_alert_rules`, `manage_probes` or
  `manage_notification_channels` and a grant on only some
  connections could previously change thresholds, collection or
  alert delivery for connections they cannot see. Such a write,
  including creating or deleting a channel or recipient, now
  answers 403 with the same message as a caller without the
  permission, as for estate-wide blackouts (#732).
  Superusers and users with a grant on all connections are
  unaffected, reading these objects is unchanged, and a probe
  configuration on a single connection, cluster or group still
  follows the rule for overrides (#716).

- Require a connection on every server-scope blackout and
  blackout schedule in the datastore (#732). The collector's
  schema migration 30 converts any server-scope row stored
  without a connection to an estate row, which is how the
  alerter already treated it, and clears any group or cluster
  stored on a server-scope row, which the alerter ignored. A
  row without a connection that names a database matched only
  that database, so before it becomes an estate row the
  migration deletes such a blackout if it has not started,
  ends it now if it is active, and disables such a schedule.

- Reset the session on each pooled connection to a monitored
  database when a tool call releases it (#709). A tool call could
  previously leave settings such as `search_path`, temporary
  tables, prepared statements or advisory locks on a shared
  connection, where the next caller to borrow it would see them.
  The server now runs `DISCARD ALL` as each connection returns to
  the pool, and closes the connection instead if the reset fails.

- Answer a write to a hidden override scope or alert exactly as a
  write to a missing one (#672). The probe, alert and channel
  override `PUT` and `DELETE` routes checked the admin permission,
  the token scope and the request body before checking that the
  caller could see the server, cluster or group named, so a hidden
  target answered 403 or 400, or was changed, where a missing one
  answered 404. They now answer 404 for any target the caller cannot
  see, and an API token writing to a server outside its connection
  scope gets 404 rather than 403. Acknowledging, clearing the
  acknowledgement of, or saving the analysis of an alert on a
  connection the caller cannot see, or a system alert they may not
  see, likewise answers 404 rather than 403.

- Check connection visibility on the cluster relationship routes
  (#678). `GET /api/v1/clusters/{id}/relationships` now returns 404
  for a cluster with no member the caller can see, and lists only the
  relationships whose source and target connections are both visible;
  previously it returned every relationship in the cluster to any
  authenticated caller. The relationship writes still require the
  `manage_connections` permission, and a caller without unrestricted
  visibility must now also see the source connection, every requested
  target, and the target of any manual relationship that a rewrite or
  clear would delete. That last check is made by the delete itself, so
  a relationship to a hidden connection written whilst the request is
  in flight is not lost. Deleting a relationship by id needs
  both of its connections to be visible and the relationship to belong
  to the addressed cluster. Saving a `replicates_with` relationship no longer
  discards the target connection's other manual relationships when it
  adds the reverse row. `GET /api/v1/connections/{id}/cluster` likewise
  now omits relationships to connections the caller cannot see, and
  lists only the clusters with a visible member, as
  `GET /api/v1/clusters/list` already did.

- Check what a cluster write points at (#673, #708). A caller
  holding `manage_connections` could create a cluster in, or move
  one into, a cluster group they cannot see, and could rename, move
  or dismiss an auto-detected cluster they cannot see by its
  `server-{id}` or `cluster-spock-{prefix}` ID.
  `POST /api/v1/clusters`, `POST /api/v1/cluster-groups/{id}/clusters`
  and `PUT /api/v1/clusters/{id}` now answer a hidden group with the
  same 404 as a missing one, where a missing group previously gave
  a 500; a group with no member connections stays writable by its
  owner, and the default group stays writable to every caller
  holding `manage_connections`, since a cluster created without a
  group lands there. `PUT` and `DELETE` on an auto-detected cluster
  ID answer 404 unless the caller can see the cluster, and a
  supplied `auto_cluster_key` must name the same cluster.
  Superusers, and callers who can see every connection, are
  unaffected.

- Apply one visibility rule to cluster groups with no member
  connections (#705). Such a group is now visible to its owner and
  to callers who can see every connection, and answered with the
  same 404 as a missing group for everyone else, on
  `GET /api/v1/cluster-groups`, `GET /api/v1/cluster-groups/{id}`,
  `GET /api/v1/cluster-groups/{id}/clusters`, and `PUT` and
  `DELETE` on `/api/v1/cluster-groups/{id}`. Previously any caller
  holding `manage_connections` could rename another user's empty
  group that the `GET` hid from them, whilst the group's own owner
  could neither see nor delete it. An API token whose connection
  scope does not cover every connection is not treated as its
  owner's. `GET /api/v1/cluster-groups/{id}/clusters` now also
  answers 404 for a group that does not exist, where callers who
  can see every connection previously got an empty list.

- Quote untrusted text in the alerter's tier 3 classification and
  re-evaluation prompts. Database, metric and connection names,
  alert titles, node roles, acknowledgement notes and user names,
  and the stored tier 3 result were written into the prompts
  verbatim, so anyone able to create a database or acknowledge an
  alert could add a line such as `## Instructions` and steer
  whether an anomaly is suppressed or an acknowledged alert is
  cleared. Each such value is now written as a double-quoted
  string with line breaks and other non-printable characters
  escaped, both prompts tell the model that quoted values are data
  rather than instructions, and the tier 3 prompt lists each past
  acknowledgement as named fields, as re-evaluation already did.
  The re-evaluation fingerprint covers the prompt text, so after
  upgrading, every acknowledged alert with a stored "keep" verdict
  is sent back to the reasoning model once, the next time it falls
  due. (#682)

- Check connection visibility on the probe configuration read
  endpoints. `GET /api/v1/probe-configs?connection_id=N` and
  `GET /api/v1/probe-configs/{id}` returned a connection's probe
  settings to any signed-in user, including one with no grants. The
  list now answers 404 for a connection the caller cannot see, and
  the single-item endpoint answers 404 for a configuration whose
  server, cluster or group the caller cannot see, in both cases
  exactly as for one that does not exist; an API token sees only the
  connections in its scope. Global defaults stay visible to every
  caller. `PUT /api/v1/probe-configs/{id}` applies the same check
  before reading the request body, so a user with `manage_probes`
  can no longer read or confirm a configuration they cannot see. The
  unfiltered list now returns only the global defaults, as
  documented; it previously also returned the cluster and group
  overrides, whatever cluster or group they belonged to. The alerter
  made the same mistake when computing probe staleness: a cluster or
  group override duplicated each staleness row, and could supply the
  interval for a stalled probe's alert in place of the global
  default. (#647)

- Stop the cluster-group update and delete endpoints confirming that a
  group the caller cannot see exists. `PUT` and `DELETE` on
  `/api/v1/cluster-groups/{id}` checked ownership before visibility, so
  a caller who neither owned nor could see a group got 403 where a
  missing id got 404. Both now check visibility first and answer an
  unseen group with the same 404 as a missing one; a visible group
  the caller does not own still gets 403, and the owner of a group
  with no member connections can still rename it. An API token whose
  connection scope does not cover every connection is now refused
  before the lookup, so its 403 is the same whether or not the group
  exists. The get, update and
  delete endpoints for `/api/v1/cluster-groups/{id}`, and `GET
  /api/v1/cluster-groups/{id}/clusters`, now also run the same
  database queries for a missing group as for one the caller cannot
  see. `PUT /api/v1/conversations/{id}` likewise answered another
  user's conversation with 403, and now answers 404 as the get, rename
  and delete endpoints already did. (#649)

- Mask passwords in the connection error that the `list_connections`
  MCP tool and the cluster topology from `GET /api/v1/clusters`
  return (#683). Both returned the collector's last connection error
  for each server as it was stored, so a libpq error quoting a
  connection string or URI with its password reached the web client
  and, through `list_connections`, the chat model. The error is now cut
  and masked in the same way as in `query_datastore`, on a best-effort
  basis.

- Delete a user with `ai-dba-server -delete-user` only when the
  confirmation is an explicit `y` or `yes`. The answer was checked
  only when a whole line could be read, so input that ended without
  a newline skipped the check and deleted the user: `printf n |`
  deleted on an explicit "n", as did running the command with stdin
  redirected from `/dev/null`. The answer is now read even when the
  input ends without a newline, so `printf y |` still confirms whilst
  anything else declines, and a read error other than end of input
  stops the command with an error rather than deleting. (#608)

- Escape alert text for the chat service's markup in Slack and
  Mattermost notifications. The alerter previously escaped template
  values only for JSON, so an alert title, description, server name or
  database name containing `<!channel>` or `<https://example.com|click>`
  became a channel-wide mention or a disguised link in Slack, and one
  containing `@channel`, `[text](url)` or emphasis markers took effect
  in Mattermost. Slack values now have `&`, `<` and `>` replaced with
  HTML entities; Mattermost values have each Markdown character
  escaped with a backslash and a zero-width space inserted after each
  `@`. Only the values are escaped, so the links, mentions and
  formatting an administrator writes into a custom template still
  work. The fire, clear and reminder templates are all covered. (#585)

- Stop the alert history, blackout, metric baseline and timeline tools
  revealing connections the caller cannot see. Asked for an unknown
  connection ID, the first three listed the IDs and names of up to 20
  connections regardless of the caller's access, and all four answered a
  forbidden ID differently from a missing one, so a caller could probe
  which IDs exist. The tools now check access before looking the
  connection up, give the same "connection not found or not accessible"
  answer for a missing ID, a forbidden one and a failed access check, and
  suggest only connections the caller can see. (#571)

- Treat a missing RBAC checker as denying access rather than granting
  it. The alert history, blackout, metric baseline, alert rule, metric
  query, timeline and connection list tools, the timeline and overview
  endpoints, and the shared connection visibility helper each skipped
  their access check when handed no checker, and so returned every
  connection's data; they now return nothing, or a not-found or
  permission error, and the admin handlers for alert rules, overrides,
  blackouts, notification channels and probes answer 403 instead of
  panicking. The production server always builds a checker, so this
  closes a latent hole rather than a live one. The overview stream
  also stops subscribing a signed-in user who can see no connections
  to the estate-wide feed, which had sent them the overview of every
  connection, and the connection list tool now answers with an error
  when the caller's visible connections cannot be resolved, where it
  used to return every connection unfiltered. (#561)

- Stop the Slack, Mattermost and generic webhook channels putting their
  endpoint URL into the alerter log, into
  `notification_history.error_message` and into the server log when a
  delivery or a test send fails. For Slack and Mattermost the whole
  webhook URL is the credential, and a generic webhook endpoint may
  carry one in its path or query string, yet a routine transport
  failure produced an error that quoted the URL in full. Such errors
  now name only the operation, the host and the cause. A failing
  endpoint's response body has its control characters removed, has the
  channel's own URL path, query string and userinfo removed wherever
  they appear (with or without a scheme in front), and is capped at 256
  bytes before it is echoed; the Telegram channel's echoes lose their
  control characters in the same way. The server now also rejects a
  webhook `http_method` other than `GET`, `POST`, `PUT` or `PATCH` when
  a channel is created or updated. (#498)

- Bound the rows held in memory when a statement runs over the simple
  query protocol, which is the path taken by an `EXPLAIN` containing a
  `$1` placeholder. That path could not add a `LIMIT` clause, because it
  sends the statement text unaltered, and it kept every row the server
  returned, so a large result could exhaust the server's memory. Rows
  past the same 500-row limit the ordinary path applies are now read but
  not kept, and the response reports the result as truncated in the way
  it already does elsewhere. The rest of the result is still read, so
  the connection remains usable for the following statements in the
  request. (#530)

- Fix a configuration file that omits
  `http.auth.max_failed_attempts_before_lockout` silently disabling
  account lockout. The setting was a plain integer, so an omitted key
  arrived at the merge step as `0`, which passed the `>= 0` test and
  overwrote the default of `10`; every installation whose configuration
  did not name the key was therefore running with lockout turned off,
  leaving `POST /api/v1/auth/login`, which is unauthenticated by
  design, defended against password guessing only by rate limiting
  keyed on the client address: the failed-attempt allowance is cleared
  by any successful login, a cap of 20 login requests a minute for the
  address remains, and neither count is shared between server
  instances. The setting is now held as a pointer, in the same way as
  `http.auth.audit_retention_days`, so that an omitted key keeps the
  default of `10` whilst an explicit `0` still disables lockout
  deliberately. Restart the server to apply the fix: the threshold is
  read once at start-up, so a `SIGHUP` reload leaves the running server
  with the value it started with, and a reload that changes the setting
  now says so. A server that starts with lockout switched off warns at
  every start. (#473)

- Stop following HTTP redirects when the alerter delivers a
  notification. This changes the behaviour of every existing Slack,
  Mattermost, Telegram and generic webhook channel: a provider that
  answers a delivery with a 3xx response now fails that delivery,
  where the redirect was previously followed without comment. Such a
  delivery is retried on the usual backoff schedule and then recorded
  as `failed`, with the 3xx status code named in the stored error.
  The credential these channels use sits in the request URL, because
  the Slack and Mattermost webhook URLs are secrets in themselves and
  the Telegram URL carries the bot token in its path. Go copies the
  previous request's full URL into the `Referer` header of a
  redirected request, so following a redirect handed the credential to
  the host named in the `Location` header. A generic webhook channel
  gains a second protection: the alerter checked the endpoint host
  before sending, and a redirect could previously carry the request
  past that check to a private or metadata host; the alerter now also
  checks every address that it connects to. The change is preventive:
  reaching the behaviour required a hostile or compromised endpoint
  answering a delivery with a redirect, and no credential is known to
  have been disclosed. The server's test-send path has always refused
  redirects, so delivery now matches it. Where an endpoint relies on a
  redirect, configure its final URL in the channel; email channels are
  unaffected, because they deliver over SMTP. (#475)

- Set a server-side `statement_timeout` on the server's datastore
  connection pool, defaulting to 30 seconds and configurable with the
  new `database.statement_timeout` option. The pool previously relied
  entirely on the handlers cancelling their own queries, which is a
  request sent over the connection: if it is lost, or the backend is
  not at an interruptible point, the query keeps running and keeps
  holding one of the pool's connections, so a handful of those could
  starve the whole API. The default
  matches the longest deadline any handler grants a datastore query, so
  nothing that completed before now fails; the collector owns the
  schema migrations, including the partitioned-index build that can run
  for much longer than this, and they run on the collector's own pool,
  which is unaffected. (#387)

- Ignore a blank password when updating a database connection, so an
  empty or whitespace-only password can no longer overwrite the stored
  credential. The datastore now enforces the "leave blank to keep
  unchanged" rule server-side as defence-in-depth, rather than relying
  on the web client alone. The create path, which still requires a
  non-empty password, is unaffected. (#332)

- Refuse a metrics request naming more than 100 `connection_ids`
  with `400 Bad Request`; the web client batches its requests to
  stay within the limit. (#520)

- Update the web client's ECharts dependency to v6.1.0, which resolves a
  cross-site scripting advisory, and move the `vitest` development
  dependencies to v5.1.0, which refreshes the transitive `postcss`,
  `js-yaml`, `nanoid`, `brace-expansion`, `fflate`, and `vite` packages.
  Before these changes `npm audit` reported eleven findings (six
  moderate, five high), of which only the ECharts advisory affected the
  shipped client bundle; the rest sat in the development dependency
  tree.

## [1.0.0] - 2026-06-08

This release is the first general-availability release of the
pgEdge AI DBA Workbench, graduating the project from beta to a
stable, supported 1.0 line.

### Added

- Add a `password_file` option to the server's `database:` YAML
  block, allowing the server to read the datastore password from
  a file. The server uses this file only when no inline
  `password` value and no CLI password flag are set, bringing the
  server in line with the collector and alerter. (#267)

### Changed

- Unify how the server, collector, and alerter read secrets from
  files onto a single hardened helper. The change covers database
  and user passwords, service tokens, LLM and embedding API keys,
  server and notification secrets, proxy header values, and binary
  encryption keys. Several behaviours below are
  backward-incompatible, so operators upgrading the collector or
  alerter should review them before rolling out the new binaries.
  (#267)

- Trim only the trailing newline from a secret file, rather than
  stripping all surrounding whitespace. This applies to passwords,
  tokens, API keys, server and notification secrets, and proxy
  header values. Secrets that legitimately contain leading,
  trailing, or interior spaces are now preserved verbatim.
  Operational: operators who relied on the old
  whitespace-stripping behaviour may need to re-create affected
  secret files so the stored value matches the intended secret.
  (#267)

- Treat a configured-but-empty secret or password file as a hard
  startup error, instead of silently treating the file as "no
  value". Previously an empty file fell through to `.pgpass` or a
  passwordless connection, which could mask a misconfigured
  deployment. Operators must ensure every
  configured secret file contains a value before starting the new
  binaries. (#267)

- Accept any owner-only permission mode, such as `0400` or `0600`,
  for the binary key loaders that read the server encryption key
  and the alerter notification secret key, instead of requiring
  exactly `0600`. Group- or world-accessible modes such as `0640`
  and `0644` are still rejected. (#267)

- Expand a leading `~` in a secret or server-secret file path to
  the user's home directory consistently across all components.
  (#267)

- Allow the server's `-db-password-file` flag to accept paths
  containing `..`, so legitimate relative paths now work. The flag
  previously rejected any path containing `..`. (#267)

- Raise the web client's minimum Node.js version to 20.19 and
  enforce it through an `engines` field in the client
  `package.json` (`^20.19.0 || >=22.12.0`), with a matching
  `.nvmrc`. The client's build tooling, including Vite 8 and the
  `@csstools` packages, requires Node.js 20.19 or later, so older
  releases such as Node.js 18 failed the build with a cryptic
  error. The documented prerequisite now states the supported
  range (Node.js 20.19 or later on the 20.x line, or 22.12 or
  later) everywhere it appears. (#272)

### Fixed

- Fix the AI assistant "Ellie" and the client-side analysis prompts
  generating SQL against the old combined `pg_stat_bgwriter` columns
  such as `checkpoints_timed`, `checkpoints_req`, and
  `buffers_checkpoint`, which fail on PostgreSQL 17 and later. Those
  checkpoint statistics moved into the new `pg_stat_checkpointer` view
  in PostgreSQL 17. The system prompts now instruct the model to query
  `pg_stat_checkpointer` on PostgreSQL 17 and later and the combined
  `pg_stat_bgwriter` view on PostgreSQL 16 and earlier, choosing the
  view based on the target server's version. (#286)

- Fix the `get_metric_baselines` MCP tool returning no baselines
  when the `metric_name` filter used an unqualified shorthand such
  as `cache_hit_ratio`, because the tool matched the stored
  fully-qualified name such as `pg_stat_database.cache_hit_ratio`
  only on an exact match. The filter now applies a parameterised,
  case-insensitive containment match, with literal `%` and `_`
  matched literally, and a filter that matches nothing returns the
  available fully-qualified metric names within the caller's RBAC
  scope so the model can retry. (#287)

- Fix the alerter failing to load its server secret when
  `secret_file` was unset, with no fallback search. The alerter now
  resolves a default secret file the way the collector and server
  already do; when `secret_file` is not set, it searches the
  per-user config directory first and then `/etc/pgedge`. This
  brings the three services to parity and makes the search order
  documented in `examples/ai-dba-alerter.yaml` accurate. (#291)

- Fix the alerter's Gemini provider lacking a configurable embedding
  model. The `llm.gemini` section now exposes an `embedding_model`
  option that defaults to `gemini-embedding-001`; the alerter
  previously offered no embedding model field for Gemini. When Gemini
  is the embedding provider, the configured model must match the model
  that the KB Builder used to produce the knowledgebase. (#284)

- Fix the documented Gemini embedding model list, which referenced the
  deprecated `text-embedding-004` and `embedding-001` models that
  Google has retired. The supported models are now
  `gemini-embedding-001` (the default), `gemini-embedding-2`, and
  `gemini-embedding-2-preview`, all of which output 3072 dimensions
  rather than the previously documented 768. The server's
  knowledgebase status log now reports the Gemini API key as loaded.
  (#285)

- Fix the Admin Panel's Create Group, Edit Group, and Create
  Token dialogs accepting unsupported special characters and
  over-long Name values. RBAC group and token names now reuse the
  app's shared name validator on both the client and the server:
  after trimming, a name must be non-empty, at most 255
  characters, and may contain only letters, numbers, spaces, and
  the characters `. _ - ( )`. Creating a group with a name that
  already exists now returns a clear "A group with this name
  already exists" conflict (HTTP 409) instead of a generic server
  error. (#273)

- Fix the Admin Panel's Create User and Edit User dialogs
  accepting invalid usernames and email addresses and surfacing
  unhelpful errors. A username with special characters, an
  invalid email such as `notanemail` or `test@`, or a duplicate
  username previously returned a generic server error or stored
  silently. The client and server now apply matching rules: the
  server validates the username, validates the email format, and
  returns HTTP 400 with the specific rule, or HTTP 409 "Username
  already taken" for a duplicate. The dialogs show inline,
  field-level errors and block the save until the input is
  valid. (#271)

- Resolve two moderate-severity npm vulnerabilities reported in
  the web client's dependency tree by updating the affected
  transitive dependencies. (#272)

- Fix the server silently swallowing read errors for configured
  LLM, embedding, and knowledgebase API-key files. The server
  previously proceeded with no key when such a file was unreadable
  or empty; an unreadable or empty configured key file now fails
  loudly at startup. Leaving a key-file path unset remains valid
  and is not an error. (#267)

- Fix name fields for server groups, clusters, and servers
  accepting special characters such as `<>!@#$%`. Validation
  previously rejected only empty input, so disallowed
  characters were stored unchanged. The server and client now
  apply the same rule: after trimming, a name must be
  non-empty, at most 255 characters, and may contain only
  letters, numbers, spaces, and the characters `. _ - ( )`.
  The server returns HTTP 400 for invalid names across all
  cluster-group, cluster, and server-connection create and
  update endpoints, and the client shows an inline validation
  error and blocks the save. (#269)

- Fix the alerter intermittently and silently suppressing
  anomaly alerts that should have fired. The Tier 3
  LLM-based classifier parsed model responses
  non-deterministically, so the same response could resolve
  to either "alert" or "suppress" from one run to the next.
  The parser now strips markdown code fences and extracts an
  embedded JSON object before falling back to keyword
  matching, and the keyword fallback applies a deterministic,
  fail-safe precedence (alert before suppress, keep before
  clear) instead of iterating a randomly ordered map. An
  over-broad suppress keyword that matched phrases such as
  "deviation from normal behavior" was also tightened. The
  same anomaly condition now produces the same decision every
  time, so genuine alerts fire reliably. (#264)

- Fix the Add Cluster Group, Add Cluster, and Add Server
  dialogs accepting Name, Host, Maintenance Database, and
  Username values longer than 255 characters, which the
  database rejected through its `VARCHAR(255)` columns and
  surfaced as a generic, unhelpful server error. The web
  client now caps those fields at 255 characters so
  over-length input cannot be submitted, and the server
  validates their length and returns a clear 400 response (for
  example "Name must be 255 characters or less") instead of a
  generic 500. The server counts characters rather than bytes
  to match the `VARCHAR(255)` limit. (#270)
- Fix Ellie, the AI chat assistant, hanging in an effectively
  infinite tool-validation loop for regular, non-superuser
  users. When a regular user selected a connection shared with
  them and asked Ellie to describe it, the query-validation
  tool kept succeeding while the tools that execute the query
  failed with an access error. The assistant retried slightly
  different queries indefinitely, repeatedly showing
  `Validating query` and never responding. The chat loop now
  applies a repeated-failure circuit breaker: when the same
  tool fails with the same error three times, the assistant
  stops retrying and returns a clear message. The message names
  the failing tool, shows the underlying error, and suggests a
  likely permissions or connection-access problem to raise with
  an administrator. (#268)

### Security

- Log a warning recommending `chmod 600` when reading any secret
  file from a group- or world-readable path. The read still
  succeeds, so existing deployments continue to work while
  operators tighten the affected file permissions. (#267)

## [1.0.0-beta3] - 2026-05-26

### Added

- Add a hybrid variance floor and a per-`period_type` warmup
  gate to the alerter's Tier 1 anomaly detector, plus a
  symmetric z-score cap as defence in depth. Three new YAML
  blocks under `anomaly.tier1` expose the controls:
  `max_z_score` (default `100.0`, set to `0` to disable the
  clamp), `variance_floor` with `relative_pct` (default
  `0.05`) and `absolute_floor` (default `0.001`), and `warmup`
  with `min_samples` and `min_span_hours` pairs for `all`,
  `hourly`, and `daily` baselines. A new
  `metric_baselines.earliest_sample_at` column is added by an
  idempotent `ALTER TABLE` in the consolidated collector
  schema migration; the column is populated automatically by
  the alerter's baseline builder at the next refresh, and the
  warmup gate fails closed on NULL values until the column is
  populated. The `anomaly_candidates` and `alerts` tables are
  deliberately left untouched to preserve audit history.
  **Operational:** operators upgrading an existing deployment
  must `TRUNCATE TABLE metric_baselines` after stopping the
  alerter and before starting the new binary, so the detector
  rebuilds baselines under the new logic from a clean slate.

- Add a startup datastore schema health check to the MCP
  server. The server now reads the collector-owned
  `schema_version` table and probes a small set of critical
  dashboard tables before wiring any handlers; a missing or
  pre-v4 collector schema, or a partial drop of any probed
  relation, surfaces an operator-actionable error that
  names the affected datastore and the recommended action,
  then exits non-zero. This replaces the previous silent
  failure mode where the server would come up against an
  empty database and 500 on every dashboard endpoint.

- Add the `get_timeline_events` MCP tool, which exposes
  the unified incident-investigation timeline that was
  previously only reachable through the
  `/api/v1/timeline/events` REST endpoint. The tool
  returns configuration changes, HBA and ident edits,
  server restarts, extension changes, alert
  fired/cleared/acknowledged events, and blackout
  start/end markers in a single TSV result ordered most
  recent first. Ellie and other MCP clients can now
  correlate alerts with the underlying changes that may
  have caused them without falling back to direct REST
  calls. The tool gates results through the same RBAC
  checks as `get_alert_history`. (#250)

### Security

- Fix the server creating the SQLite `auth.db` file with
  world-readable mode `0644` on first start, exposing bcrypt
  password hashes and token hashes to other local users on
  the host. The previous `os.Chmod(0600)` call ran before the
  `modernc.org/sqlite` driver had created the file on disk,
  so the chmod silently failed with ENOENT and the file was
  left at the operating system's umask default. The fix moves
  the chmod after the `PRAGMA foreign_keys` query, which
  forces the driver to round-trip and create the file, and
  adds a post-chmod `os.Stat` verification that logs a
  warning if the resulting mode is not `0600`. The server
  applies the chmod unconditionally on every startup, so an
  existing `auth.db` left at `0644` by an earlier release is
  re-narrowed automatically and no manual operator action is
  required. On filesystems that silently ignore chmod (for
  example FAT or some FUSE mounts), the server now refuses to
  start and operators should consult the WARNING log line that
  reports the observed mode. (#249)

### Added

- Add Gemini as a supported embedding provider in the
  `embedding` and `knowledgebase` server configurations;
  the provider supports `text-embedding-004` (default)
  and `embedding-001`, both at 768 dimensions. (#246)

### Changed

- Update the default Gemini chat model in the alerter
  and server configurations from `gemini-2.0-flash`,
  which is no longer available to new API users, to
  `gemini-2.5-flash`. (#246)

### Fixed

- Fix the `get_timeline_events` MCP tool emitting a
  flat "Alert condition no longer active" summary on
  `alert_cleared` rows, which left a reviewer
  scanning the timeline to read the vivid
  `alert_fired` summary (carrying the alert's frozen
  `description` text) and risk misreading an already
  resolved alert as still active. Cleared rows now
  carry a self-contained summary of the form
  `Resolved after <duration>. Fired: <original alert
  description>`, where `<duration>` renders as
  `Ns`, `Nm Ms`, or `Nh Mm`; the underlying
  `alerts.description` column is preserved unchanged,
  so this is a presentation change in the timeline
  tool rather than a rewrite of historical alert
  text. The tool description visible to MCP clients
  now also states that `alert_fired.summary`
  describes the firing condition and not the current
  state, and instructs clients to pair each
  `alert_fired` row with its corresponding
  `alert_cleared` row (matching title prefix
  `'Alert Cleared: '`) before treating an alert as
  ongoing.

- Fix the collector entering a restart loop when its
  consolidated schema migration ran against a partially
  populated datastore. PostgreSQL has no
  `ALTER TABLE ... ADD CONSTRAINT IF NOT EXISTS`, so a
  re-run that found a pre-existing foreign key (such as
  `fk_anomaly_candidates_embedding` on
  `anomaly_candidates`) raised `duplicate_object`, aborted
  the surrounding `pgx.Tx`, and the next statement
  returned SQLSTATE 25P02 ("current transaction is
  aborted, commands ignored until end of transaction
  block") with a misleading error pointing at an
  unrelated table. The migration now guards every
  `ADD CONSTRAINT` with a catalog check against
  `pg_constraint`, runs the optional pgvector blocks
  inside SAVEPOINTs so a missing extension or schema
  drift cannot poison the parent transaction, and
  surfaces real failures with a `return` instead of
  swallowing them through `logger.Infof`. Fresh installs
  are unaffected; the change matters only for recovery
  cases.

- Fix the web client crashing into the "Something
  went wrong" error boundary after the user deleted
  an empty cluster. The server marshaled an empty
  `clusters` list (and the nested `servers` list
  inside each cluster) as JSON `null` rather than
  `[]`, and `MainLayout`'s selection `useMemo` then
  called `.some` on the null value without a guard.
  The server's `GetClusterTopology` now normalises
  both lists to a non-nil empty array, and the
  client's selection logic guards every read of
  `group.clusters` through a new `buildSelection`
  helper. The `ClusterGroup.clusters` TypeScript
  type is also tightened to `ClusterEntry[] | null`
  so this regression class is caught by the type
  system. (#242)

## [1.0.0-beta2] - 2026-05-14

### Added

- Document the TLS and reverse-proxy requirements for
  any network-accessible deployment in a new
  Administrator's Guide page at
  `docs/admin-guide/tls-and-reverse-proxy.md`; the
  page states explicitly that TLS termination, HTTP
  to HTTPS redirection, and HSTS are operator
  responsibilities at the reverse proxy layer, calls
  out the Vite dev server on port 5173 as
  localhost-only and unsupported for any
  network-accessible use, notes that the server's
  built-in TLS support remains available for
  operators who choose to terminate at the
  application, and enumerates the credential-exposure
  risks of running the workbench over plain HTTP.
  Cross-reference callouts now appear in the
  installation, quick-start, Docker, and web-client
  configuration pages. (#234)
- Add a Playwright-based end-to-end smoke-test suite
  that drives the production client bundle in a real
  browser against a real server and Postgres on every
  pull request; the suite runs across a
  Chromium/Firefox/WebKit matrix and is invoked
  locally with `make test-e2e`. See
  `docs/developer-guide/e2e/index.md` for details.
  (#236)
- Capture Go integration coverage from the running
  server during the end-to-end suite and merge it into
  the existing Codacy partial-upload pipeline, so unit
  and integration coverage combine into a single
  reported figure. (#236)
- Add the `spock_exception_log` and `spock_resolutions`
  collector probes; both probes capture a rolling
  15-minute window of the Spock extension's
  exception and conflict-resolution catalogs and
  no-op cleanly on databases without Spock installed.
  (#200)
- Add six built-in alert rules in the `replication`
  category: `spock_recent_exceptions_present`,
  `spock_recent_exceptions_high`,
  `spock_recent_resolutions_present`,
  `spock_recent_resolutions_high`,
  `replication_slot_retention_warn`, and
  `replication_slot_retention_high`; the Spock rules
  require the `spock` extension and the slot
  retention rules apply to every PostgreSQL
  deployment. (#200)

### Changed

- **Breaking change:** the web client container now
  runs as a non-root user and listens on port
  **8080** instead of port 80. The base image in
  `client/Dockerfile` switched from
  `nginx:stable-alpine` to
  `nginxinc/nginx-unprivileged:stable-alpine`, with
  an explicit `USER nginx` directive. Host-side port
  mappings in `docker-compose.yml`,
  `docker-compose.prod.yml`, and the walkthrough
  compose file are unchanged, so
  `http://localhost:3000` continues to work with the
  default `CLIENT_PORT`. Operators running custom
  reverse-proxy configurations, Kubernetes
  manifests, or external `proxy_pass` upstreams that
  target container port 80 must update those
  references to 8080; this includes Service
  `targetPort` values, health probes, and any
  direct container-to-container references.
- **Breaking change:** the collector, alerter, and
  server no longer auto-discover configuration or
  secret files in the binary directory or the current
  working directory; review the migration steps below
  before upgrading. (#195)

    - The new lookup order is the `--config` flag, the
      per-user config directory, and `/etc/pgedge/`;
      the first match wins, and missing files fall
      through to compiled-in defaults.
    - The per-user path resolves to
      `~/.config/pgedge/<binary>.yaml` on Linux
      (honouring `$XDG_CONFIG_HOME`),
      `~/Library/Application Support/pgedge/<binary>.yaml`
      on macOS, and `%AppData%\pgedge\<binary>.yaml`
      on Windows.
    - The same precedence applies to the collector and
      server secret files (`ai-dba-collector.secret`
      and `ai-dba-server.secret`); the alerter does not
      use a secret file.
    - Production deployments that already use
      `/etc/pgedge/` are unaffected.
    - Development setups that drop a YAML file next to
      the binary or in the current working directory
      will silently fall through to compiled-in
      defaults; move the file to `/etc/pgedge/` or the
      per-user directory, or pass `--config` with an
      explicit path.
    - The alerter's `SIGHUP` handler re-runs discovery
      on each reload, so installing a config at a
      default location after startup is picked up on
      the next signal.
- Replace the composition-rule password validator
  with a policy aligned to NIST SP 800-63B; the
  server now requires a minimum of 12 characters,
  enforces the 72-byte bcrypt upper bound, drops
  uppercase, lowercase, digit, and special-character
  requirements, and rejects passwords found in a
  built-in dictionary of approximately 10,000 common
  and breached entries. The web client shows live
  password-strength feedback as the user types, and
  the server remains the authoritative validator.
  (#177)
- Document installation paths for each deployment
  method (GitHub release, Docker, RPM/DEB) in the
  installation guide with a reference table. Add
  cross-reference notes to the quick start, Docker,
  and sub-project README files. Align manual-install
  systemd service names to `pgedge-ai-dba-*` to
  match RPM/DEB package conventions. (#173)
- Reject `cors_origin: "*"` at server startup when
  authentication is enabled. Browsers discard
  credentialed responses that combine
  `Access-Control-Allow-Origin: *` with
  `Access-Control-Allow-Credentials: true` per the
  Fetch spec. Operators should configure an explicit
  origin or leave the option empty for same-origin
  deployments. (#81)
- Migrate the `collector`, `alerter`, and `server`
  `.golangci.yml` configurations to the golangci-lint v2
  format, and update the CI workflows to install
  `golangci-lint/v2`; `make test-all` now works again on
  developer machines that have golangci-lint v2
  installed locally. (#66)
- Apply a Biome and ESLint auto-fix pass across
  `client/src/`, clearing roughly 600 Codacy findings
  across 294 files; the change is a mechanical refactor
  with no behavior changes, and existing lint and test
  baselines remain unchanged.
- Clear all `@typescript-eslint/no-confusing-void-expression`
  findings in `client/src/` across 80 files; ESLint's
  auto-fixer resolved 279 sites and 19 remaining cases were
  rewritten manually by expanding
  `() => cond && voidFn()` into explicit `if` blocks. No
  behavior changes, and all 2,604 Vitest tests pass.
- Raise line coverage of `server/internal/crypto` from
  86.8% to 100%. New tests cover four previously uncovered
  error branches. The branches are random source failure,
  `ReadFile` failure, `WriteFile` failure, and the GCM
  encrypt failure path. (#78)
- Add integration tests for `server/internal/memory.Store`
  against PostgreSQL. The tests cover all nine public
  methods: `NewStore`, `Store`, `Search`, `GetPinned`,
  `ListByUser`, `GetByID`, `Delete`, `DeleteByID`, and
  `UpdatePinned`. They also exercise pgvector similarity
  ordering, scope visibility, and ownership checks.
  Package line coverage for the memory store now reaches
  92.5%. (#78)
- Add the `-race` flag to the `test` and `coverage`
  Makefile targets in the `server`, `collector`, and
  `alerter` sub-projects. The race detector now runs in
  CI and on developer machines. (#78)
- Auto-collapse the Server Dashboard's "System
  Resources" section when its data is unavailable,
  typically because the `system_stats` PostgreSQL
  extension is not installed on the connected server;
  the section previously stayed expanded and rendered
  five empty CPU, Memory, Disk, Load, and Network IO
  panels that pushed the "PostgreSQL Overview"
  section far down the page. The collapsed header now
  shows the italic message "No data available. Is the
  system_stats extension installed?" next to the
  title, and the user can still expand the section
  manually to inspect the empty panels. The manual
  override is intentionally not persisted to
  `localStorage`, so the section returns to the
  user's previous expand or collapse preference once
  the extension is installed. The shared
  `CollapsibleSection` component gained two new
  props, `forceCollapsed` and `forceCollapsedMessage`,
  which temporarily override the persisted state
  without mutating storage and render the italic
  header message; an anti-flicker guard delays the
  force-collapsed state until the initial KPI fetch
  completes, so the section does not briefly collapse
  during loading.
- Bump the Go toolchain from 1.26.1 to 1.26.2
  across the server, collector, alerter, and `pkg`
  modules and the dev-container image; the upgrade
  picks up upstream fixes for seven Go security
  advisories listed in the Security section.
- Bump `github.com/jackc/pgx/v5` from 5.7.6 to
  5.9.2 in the server, collector, and alerter; the
  upgrade picks up the memory-safety and
  dollar-quoted-string fixes listed in the Security
  section.
- Add a `.codacy.yaml` configuration that suppresses
  confirmed false-positive findings from Codacy's
  Semgrep and ESLint8 engines; suppressions are
  scoped to specific files or to `__tests__/**`
  globs, were independently reviewed by the
  security-auditor agent, and mask no real
  vulnerabilities.
- Reduce the web client's default `body1` and `body2`
  typography sizes to the MUI standards of 16px and 14px,
  and remove the roughly 80 inline `fontSize` overrides
  that previously compensated for the oversized defaults;
  body text across the application now renders smaller and
  more consistently, while headings and subtitles are
  unchanged.
- Add a `CHART_AXIS_LABEL_FONTSIZE` token in
  `client/src/theme/tokens.ts` so chart axis labels render
  at a consistent 14px, and add a `MONO_CAPTION_SX` token
  that deduplicates the monospace caption styling shared
  by alert thresholds, Spock node info, and cron
  schedules.
- Consolidate four duplicated patterns in `server/src` as
  part of the codebase cleanup tracked in #77. The
  copy-pasted `getClient()` helper in
  `internal/tools/context_aware_provider.go` and
  `internal/resources/context_aware_registry.go` now
  delegates to a new
  `(*database.ClientResolver).ResolveOrError` method that
  returns the canonical "no database connection
  configured" error. The 14-field
  `chat.NewClientFromConfig` invocation repeated in
  `internal/llmproxy/proxy.go` (`HandleModels` and
  `HandleChat`) and `internal/overview/generator.go`
  (`createLLMClient`) collapses into a new
  `chat.NewClientFromLLMConfig` factory that takes an
  `LLMOptions` parameter for per-call overrides such as
  `Model`, `MaxTokens`, `Temperature`, `Debug`, and
  `Headers`, removing roughly 40 lines of boilerplate per
  call site. The two `auth.ConnectionVisibilityLister`
  adapters in `internal/api/helpers.go` and
  `internal/database/visibility_lister.go` share a single
  projection; the slice-based adapter moves into the
  `database` package as `database.NewSliceVisibilityLister`
  and the projection is exported as
  `database.ConnectionsToVisibilityInfo`. The five-line
  closure that wired
  `(*database.Datastore).GetConnectionSharingInfo` into an
  `auth.RBACChecker` from
  `internal/tools/context_aware_provider.go`,
  `internal/resources/context_aware_registry.go`, and
  `cmd/mcp-server/handlers.go` now flows through a new
  `auth.NewRBACCheckerForDatastore` constructor that
  accepts the datastore through a small
  `DatastoreSharingLookup` interface and handles nil and
  typed-nil cases internally. The change is internal-only
  and behavior-preserving; no public HTTP API, MCP tool,
  or configuration surface changes. (#77)

### Security

- Pick up upstream fixes for seven Go security
  advisories by bumping the toolchain to 1.26.2;
  the advisories are CVE-2026-32280 (certificate
  chain validation denial of service), CVE-2026-33810
  (DNS-constraint certificate validation bypass),
  CVE-2026-32281 (certificate chain validation denial
  of service), CVE-2026-32283 (TLS 1.3 key-update
  denial of service), CVE-2026-32289 (`html/template`
  cross-site scripting), CVE-2026-32288
  (`archive/tar` denial of service), and
  CVE-2026-32282 (`Root.Chmod` symlink escape).
- Pick up upstream fixes in `github.com/jackc/pgx/v5`
  by bumping to 5.9.2; the advisories are
  CVE-2026-33816 (Critical, memory safety) and
  GHSA-j88v-2chj-qfwx (Low, SQL injection through
  dollar-quoted-string and `$N` placeholder
  confusion). A code audit confirmed that no query
  in this project mixes `$$...$$` literals with `$N`
  placeholders, so the second advisory was
  theoretical for our code base; the bump is still
  warranted as a defence-in-depth measure.
- Bump the web client container's base images to
  pick up upstream fixes for high-severity CVEs
  flagged by Docker Scout. The builder stage moves
  from `node:22-slim` to `node:22-trixie-slim`
  (Debian 13), which closes CVE-2026-33845 and
  CVE-2026-33846 in `gnutls28`. The runtime stage
  moves from `nginxinc/nginx-unprivileged:stable-alpine`
  to `nginxinc/nginx-unprivileged:stable-alpine-slim`,
  which closes CVE-2026-3805 in `curl` on Alpine
  3.23; the slim variant omits `curl`, which the
  runtime does not need. One residual high finding,
  CVE-2026-33671 in the `picomatch` package bundled
  inside npm, persists across all Node 22 and 24
  tags pending an npm release; the residual lives
  only in the builder stage and never reaches the
  shipped image. The non-root UID 101 nginx user,
  port 8080, and other hardening from the earlier
  base-image change are preserved, and
  `docker scout cves` reports no vulnerable
  packages in the final image.
- Redact notification channel secrets from API responses;
  `GET /api/v1/notification-channels` and
  `GET /api/v1/notification-channels/{id}` no longer return
  `smtp_username`, `smtp_password`, `webhook_url`, or
  `auth_credentials`, all of which were previously emitted in
  plaintext after server-side decryption. Each response now
  includes the boolean indicators `smtp_username_set`,
  `smtp_password_set`, `webhook_url_set`, and
  `auth_credentials_set` so clients can show whether a secret
  is configured without ever reading the value. The
  `PUT /api/v1/notification-channels/{id}` endpoint applies a
  three-way merge to the four secret fields; omit a field to
  preserve the stored value, send an empty string to clear
  it, or send a new value to replace it. The web admin UI for
  the Email, Slack and Mattermost, and Webhook channel
  editors now leaves secret form fields blank when editing an
  existing channel and preserves the stored value unless the
  user types a replacement. (#187)

- Fix log, SQL, and SMTP injection findings surfaced by
  the golangci-lint v2 upgrade; the knowledgebase search
  now binds its filter values through `?` placeholders
  instead of string concatenation, the email test sender
  sanitizes envelope and header fields before writing
  them to the SMTP connection, and user-tainted values
  are escaped through a new `logging.SanitizeForLog`
  helper at log sites across the api, auth, and config
  packages. (#66)

- Hoist RBAC access-control checks above all
  datastore calls in the alert-counts, alert
  acknowledgement, alert unacknowledgement, alert
  analysis, and cluster-topology handlers; zero-grant
  callers now short-circuit to an empty response
  without touching the database, and HTTP-level
  regression tests cover every affected handler.
  (#67)

- Extend the `manage_connections` gate to the remaining
  connection paths missed by the earlier sweep under
  #207; the server's `createConnection` handler now
  requires the permission for every new connection
  rather than only for shared connections, the
  `handleUpdateConnectionCluster` handler behind
  `PUT /api/v1/connections/{id}/cluster` now also
  requires the permission so that a user with only
  read-visibility on a connection can no longer re-home
  it between clusters, and the web client's Add menu
  hides the "Add Server" entry from users who lack the
  permission. The new server-side gate sits after the
  existing visibility check and before any body decode
  or datastore mutation. Unauthorized callers receive a
  `403 Forbidden` response with a clear authorization
  error, and the OpenAPI specification and the static
  `docs/admin-guide/api/openapi.json` document the new
  response on the affected paths; the previously
  undocumented `/connections/{id}/cluster` path is now
  present in the specification with both its GET and
  PUT methods. (#233)

- Require the `manage_connections` permission on all
  cluster and cluster-group mutating endpoints; users
  without the permission previously could create
  cluster groups and clusters through the REST API,
  and the server silently committed the rows and
  returned a success status even though the resulting
  records were invisible to the creator while remaining
  visible to administrators. A follow-up audit found
  the same gap on additional mutating routes, so the
  fix now gates eleven endpoints in total: creating
  and deleting cluster groups, adding clusters to a
  group, creating, updating, and deleting clusters,
  adding and removing cluster servers, and creating,
  updating, and deleting cluster relationships.
  Unauthorized callers now receive a `403 Forbidden`
  response with a clear authorization error instead of
  a misleading success, and the group owner can still
  delete a group they own even without the permission.
  The web client's Add menu now hides the "Add Cluster
  Group" and "Add Cluster" entries from users who lack
  `manage_connections`, and the OpenAPI specification
  and static `docs/admin-guide/api/openapi.json`
  document the `403 Forbidden` response on the
  affected paths. Administrators see no functional
  change. (#207)

### Fixed

- Fix the Replication Type select in the Cluster Settings
  dialog rendering blank for auto-detected clusters whose
  `replication_type` column is NULL; the dialog now derives
  the value from the cluster's `auto_cluster_key` prefix when
  no explicit replication type is set, mirroring the existing
  behaviour of the Topology panel. (#235)
- Fix auto-detected clusters lingering in the cluster
  autocomplete dropdown after their last member connection
  was deleted; `DeleteConnection` now runs in a single
  transaction that marks the parent cluster `dismissed=TRUE`
  when the cluster was auto-detected (`auto_cluster_key IS
  NOT NULL`) and no connections still reference it. The
  delete itself uses `DELETE ... RETURNING cluster_id` to
  close a TOCTOU window between the lookup and the delete,
  and the rollback path uses `context.Background()` to avoid
  a pgx v5 close-of-closed-channel panic when the request
  context is canceled mid-transaction. User-created clusters
  and connections without a cluster assignment are
  unaffected. (#245)
- Fix anomaly alerts displaying raw dotted metric names such
  as `pg_replication_slots.max_retained_bytes` in the Status
  Panel, and six alert rules seeded by collector migration v3
  rendering as auto-title-cased fallbacks in the Admin Alert
  Rules panel; the `FRIENDLY_ALERT_TITLES` map now includes
  curated labels for 15 dotted anomaly metric names and the 6
  v3 rule names, with full test coverage of the map. (#244)
- Fix long, non-wrapping SQL queries flowing underneath the
  copy and run icons in the Remediation Steps panel of the
  alert AI analysis view; the shared markdown styles now
  reserve right-side padding on each code block sized to the
  number of overlaid action buttons, so the SQL text never
  collides with the icons. (#221)
- Fix the Active Alerts Restore button returning HTTP 500
  "Failed to unacknowledge alert" for alerts that were
  already non-acknowledged (for example after the alerter
  reactivated them following a severity change); the server
  now maps a missing alert to 404, an alert that is not
  currently acknowledged to 409 Conflict, and wraps every
  failure path with the alert ID for actionable logs. The
  alerter's auto-reactivation path is also hardened against
  panicking on alerts with a NULL `metric_value` column and
  captures the previous severity before the database write
  so the in-memory comparison cannot drift from the
  acknowledged state. (#227)

- Fix the alerter's `replication_slot_inactive` critical
  alert never firing because its metric query selected
  from a non-existent `metrics.pg_stat_replication_slots`
  table; the `pg_replication_slots.inactive` metric now
  reads directly from `metrics.pg_replication_slots` (the
  table the collector probe writes to) and derives the
  inactive state from the `active` column. New integration
  tests cover the happy path, the no-row case when every
  slot is active, slot deduplication per connection, and
  the 5-minute freshness cutoff. (#224)

- Fix Ask Ellie incorrectly reporting missing Spock
  replication slots on healthy Spock 6.x clusters; the
  assistant previously generated
  `WHERE plugin = 'spock'` against
  `pg_replication_slots`, but current Spock releases name
  the output plugin `spock_output`. The chat system prompt
  in `server/src/internal/chat/llm.go` now instructs Ellie
  to use `plugin LIKE 'spock%'` for cross-version
  compatibility. (#220)

- Fix three datastore schema and probe inefficiencies
  identified during a production performance review.
  Collector migration v4 adds a partial index on
  `anomaly_candidates(detected_at)` filtered to
  `processed_at IS NULL AND tier1_pass = TRUE` so the
  alerter sweeper stops sequential-scanning the full
  table on every poll, and drops the redundant
  `idx_pg_stat_all_indexes_conn_db_time` and
  `idx_pg_stat_statements_conn_db_time` indexes (along
  with their attached child indexes on every existing
  weekly partition) which were duplicated by the more
  specific `_object` indexes. The change-detection probes
  (`pg_settings`, `pg_extension`, `pg_hba_file_rules`,
  `pg_ident_file_mappings`) now strip the
  `ai_dba_wb_probe` marker column injected by
  `WrapQuery` before hashing, so the live snapshot hash
  matches the stored snapshot hash; previously the marker
  caused every hourly collection to look "changed" and
  write a fresh snapshot, inflating the `pg_settings`
  partitions by roughly an order of magnitude. (#219)

- Fix the Admin panels showing a success toast alongside a
  page-level refresh error when a save succeeded but the
  follow-on reload failed; the shared `useCrudPanel` hook
  now suppresses the success toast when the post-mutation
  refresh fails, so the user sees only the actionable
  refresh error. (#215)

- Fix the `AdminMessagingChannels` panel flipping the
  `deleteLoading` busy flag when a user toggled a
  channel's enabled state; the shared
  `useCrudPanel.runMutation` helper gained an
  independent `busyTarget` option
  (`'save' | 'delete' | 'inline'`) that decouples the
  busy-state flag from the `errorTarget`, and a new
  `'inline'` error target routes errors only to the
  caller through the returned result rather than to
  `crud.error` or `crud.dialogError`. Defaults preserve
  the previous behavior so existing call sites are
  unchanged, and `handleToggleEnabled` now uses
  `busyTarget: 'inline'`. (#216)
- Fix the divergent error fallback wording shown by the
  Admin panels when a thrown value is not an `Error`
  instance. The `AdminUsers`, `AdminMemories`,
  `AdminTokenScopes`, `AdminPermissions`, `AdminProbes`,
  `AdminEmailChannels`, `AdminWebhookChannels`,
  `AdminMessagingChannels`, and `AdminGroups` panels, along
  with the `useChannelCRUD` hook, now route non-`Error`
  throws through the shared `extractErrorMessage` helper in
  [`client/src/components/AdminPanel/_shared/errors.ts`](https://github.com/pgEdge/ai-dba-workbench/blob/main/client/src/components/AdminPanel/_shared/errors.ts).
  The helper returns the generic `'An unexpected error
  occurred'` message instead of leaking output such as
  `[object Object]` produced by `String(err)`. Panels that
  pass a contextual fallback (for example, "Failed to add
  recipient") to the helper's second argument retain that
  context-specific wording. (#212)
- Fix the `Chart.test.tsx` regression introduced in
  commit `aa28aa8` that has been failing the CI -
  Client workflow on every commit since; the
  vitest mock specifier `echarts-for-react/lib/core`
  was not updated to `echarts-for-react/esm/core`
  when production code switched to the ESM path,
  leaving the real `ReactEChartsCore` running in
  tests and tripping the deliberately-narrow
  `echarts/core` mock. The change updates only the
  test mock specifier; no production source code
  was modified.
- Fix the npm-install branch in
  `start_dev_web_client.sh` never firing because an
  intervening `echo` clobbered `$?` before the
  `if [ $? -eq 0 ]` check; the script now uses a
  direct `&&`/`||` pattern that tests the previous
  command's exit status without an intermediate
  command.
- Fix Ask Ellie entering a long retry loop ("Joining the
  relations..." / "Validating query") when the signed-in
  user has no MCP privileges; the chat now surfaces a
  clear permission-denied message immediately instead of
  cycling through planning steps. (#188)
- Fix wide markdown tables overflowing and clipping the
  right-side columns inside the Ask Ellie chat panel;
  tables returned by MCP tools such as
  `get_alert_history`, `get_alert_rules`, and
  `query_datastore` now sit inside a horizontally
  scrollable wrapper, so narrow tables still fill the
  bubble while wide tables scroll within it instead of
  spilling outside. The shared `MarkdownContent`
  helper used by other dialogs received the same
  treatment. (#185)
- Fix the web client rendering a blank screen on every
  navigation when the LLM proxy was enabled with a
  reasoning model that returns a structured `summary`
  object; `AIOverview` now coerces non-string summaries
  to text before rendering, removing the React error
  that triggered the blank screen. The top-level
  `<ErrorBoundary>` has also been rewritten to always
  show the error message and component stack in a
  collapsible details block and to expose a "Reload"
  button, so users can recover from a crash and file
  actionable bug reports without rebuilding the
  container. (#182)
- Fix stale auto-detected edges remaining in
  `cluster_node_relationships` after the cluster
  topology changed through failover, subscriber
  removal, or a new parent in a binary chain;
  `SyncAutoDetectedRelationships` now replaces the
  auto-detected set transactionally, deleting all
  existing `is_auto_detected = TRUE` rows for the
  cluster before inserting the freshly detected set,
  and the `syncRelationshipsFromTopology` caller no
  longer short-circuits on an empty detected slice.
  Manual relationships and auto-detected rows for
  other clusters are preserved, and a failure during
  the delete or insert rolls the transaction back to
  the prior state. (#152)
- Fix the cluster Topology tab dropping cascading
  standbys and marking empty auto-detected nodes as
  expandable; persisted and manual chains such as
  primary -> standby -> cascading standby now render
  every level regardless of input order, and nodes
  whose children are filtered out no longer display a
  disclosure arrow. (#153)
- Fix the collector probe config loader ignoring scope
  and silently re-enabling disabled parent overrides;
  `LoadProbeConfigs` now restricts its query to
  `scope IN ('global', 'server')` so cluster- and
  group-scoped rows no longer collapse into the
  `connection_id = 0` bucket and get misapplied as
  global defaults, and `EnsureProbeConfig` now inherits
  the parent config's `is_enabled` value when
  materializing a server-level row instead of
  hard-coding it to true. The SQL is extracted into a
  `loadProbeConfigsQuery` constant and the value
  resolution moves into a pure
  `resolveProbeConfigDefaults` helper, both covered by
  new unit tests. (#151)

- Fix MCP and admin scope privileges granted through a
  wildcard group grant (`"*"`) being silently dropped
  during token scope intersection; the intersection
  logic now recognises wildcard grants and preserves
  the scoped privileges. The fix also introduces an
  explicit `AccessLevelNone` constant to replace raw
  empty strings for "no access" semantics, improving
  code clarity and reducing error-prone comparisons.
  (#96)

- Fix the ClusterNavigator group-editing flow
  round-tripping string group ids (`"group-{x}"`)
  through numeric parses; the string id now travels
  unchanged through `handleConfigureGroup`,
  `handleSaveGroup`, and the cluster actions context,
  and the one `strconv.Atoi`-compatible conversion
  happens at the `GroupDialog` override-panel
  boundary. Auto-detected groups without a numeric
  backing row now display an info alert explaining
  that alert, probe, and channel overrides are
  unavailable instead of silently passing `NaN` to
  the override panels. This removes the root cause
  patched symptomatically in #59. (#63)

## [1.0.0-beta1] - 2026-04-21

### Added

- Add the `llm.timeout_seconds` server configuration
  option to control the HTTP client timeout for
  requests to the configured LLM provider; the
  default remains 120 seconds. (#60)
- Add a guided walkthrough example with pre-seeded
  demo data and an in-browser Driver.js tour covering
  the workbench's major features.

### Changed

- Default the knowledgebase `database_path` to the
  pgEdge package install path at
  `/usr/share/pgedge/postgres-mcp-kb/kb.db`. (#52)

### Fixed

- Remove misleading raw API key options from the
  example server configuration files; the server
  only accepts API keys through the corresponding
  `*_file` variants. (#54)
- Fix spurious "partition would overlap" errors from
  the collector on non-UTC hosts when the weekly
  partition rolled over. (#55)
- Fix foreign key violations during alerter baseline
  calculation when metric rows outlive their
  connection; historical metric queries now filter
  through the connections table. (#56)
- Fix MCP tool invocations failing with TLS
  certificate verification errors against servers
  that require a custom `sslrootcert`, `sslcert`, or
  `sslkey`; the server now forwards these fields on
  the database connection string. (#57)
- Fix reactivated alerts continuing to appear as
  acknowledged in the GUI by clearing stale
  `alert_acknowledgments` rows when an alert leaves
  the acknowledged state; the alerts API now also
  exposes a nullable `last_updated` RFC3339 timestamp
  and the StatusPanel surfaces it alongside
  "Triggered" when the two differ. (#64)
- Fix the cluster Topology tab "Add server" dropdown
  silently excluding servers that had been re-claimed
  by an auto-detected Spock cluster; the connections
  API now returns the `membership_source` field the
  client filter requires. (#25, #46)
- Fix dismissed auto-detected clusters reappearing
  after the collector's next auto-detection run;
  `UpsertAutoDetectedCluster` no longer clears the
  `dismissed` flag on rediscovery, and `GetCluster`
  now filters dismissed rows from single-cluster
  lookups. (#36)
- Fix dismissed auto-detected clusters reappearing in
  the Server creation dialog's cluster dropdown after
  alert or connection context was fetched; the
  connection hierarchy resolver now skips dismissed
  rows and no longer resurrects them through its
  upsert fallback. (#36)
- Fix partitions not being dropped at the appropriate
  time by the collector. (#62)
- Fix the copy-to-clipboard button in the Admin Tokens
  "Token created" dialog; the button now shows a check
  mark and "Copied!" tooltip on success and surfaces
  clipboard failures through the error alert. (#71)
- Fix the StatusPanel "Restore to active" action
  silently failing on error; the alert now leaves the
  acknowledged list optimistically, rolls back and
  surfaces a Snackbar error on API failure, and
  guards against double-click submissions. (#72)
- Fix servers assigned to a manually created cluster
  continuing to appear under a re-created
  auto-detected cluster after the next topology
  refresh; auto-detected Spock, binary-replication,
  and logical-replication grouping now skip
  connections with `membership_source = 'manual'`.
  (#74)
- Fix `GET /api/v1/connections` returning an empty
  array for scoped API tokens when the token owner's
  read access came from a wildcard group grant; the
  scoped connections are now returned as expected,
  and token scopes continue to restrict but not
  elevate the owner's privileges. (#83)

### Security

- Fix several REST endpoints and MCP tools leaking
  unshared connections owned by other users; the
  connection detail, database listing, connection
  context, cluster topology, alerts, alert
  acknowledgement, alert analysis, timeline, and
  current-connection endpoints now apply the same
  ownership, sharing, group, and token-scope checks
  as `GET /api/v1/connections`, returning
  `403 Forbidden` for single-resource requests and
  filtering list responses to the caller's visible
  connections. The `get_alert_history`,
  `get_metric_baselines`, and `get_blackouts` MCP
  tools applied no connection filter for callers
  with zero explicit grants; all three now restrict
  results to connections the caller is permitted to
  see. The OpenAPI specification and the static
  `docs/admin-guide/api/openapi.json` now document
  the `403 Forbidden` response on the affected
  single-resource endpoints. (#35)
- Fix server and cluster visibility leaks through the
  cluster list, cluster group, and cluster-membership
  REST endpoints; `GET /api/v1/clusters/list`,
  `GET /api/v1/clusters/{id}`,
  `GET /api/v1/clusters/{id}/servers`,
  `GET /api/v1/cluster-groups`, and
  `GET /api/v1/cluster-groups/{id}` now filter clusters,
  groups, and member servers to the caller's visible
  connections and return `404 Not Found` for clusters or
  groups that contain no visible members. (#35)
- Fix additional RBAC leaks surfaced by the follow-up
  security audit; the overview REST and SSE endpoints
  (`GET /api/v1/overview` and `GET /api/v1/overview/stream`)
  now verify scope visibility for scoped requests and
  filter `connection_ids` lists to the caller's visible
  set; the blackout list and get endpoints
  (`GET /api/v1/blackouts` and
  `GET /api/v1/blackouts/{id}`) hide blackouts whose
  referenced connection, cluster, or group is not
  visible to the caller; the alert, probe, and channel
  override list endpoints
  (`GET /api/v1/alert-overrides/{scope}/{scopeId}`,
  `GET /api/v1/probe-overrides/{scope}/{scopeId}`, and
  `GET /api/v1/channel-overrides/{scope}/{scopeId}`)
  return `404 Not Found` when the caller cannot see the
  requested scope; and the MCP connection resolver now
  checks RBAC before loading credentials and returns a
  generic "connection not found or not accessible"
  message for both missing and denied cases. (#35)
- Fix remaining RBAC leaks flagged by the third-round
  security audit; the `query_metrics` and `get_alert_rules`
  MCP tools now check `CanAccessConnection` before any
  datastore read and return a generic "connection not
  found or not accessible" error for both missing and
  denied connections, closing the ID/name enumeration
  that the previous error path exposed. The overview
  scoped-snapshot path
  (`GET /api/v1/overview?scope_type=cluster|group`) now
  intersects the scope's member connection IDs with the
  caller's visible set and generates the summary from
  the intersection through the existing connections-
  summary path, so two callers with different visibility
  never share a cache entry; scope denial now returns
  `404 Not Found` to match sibling handlers. The blackout
  schedule list and get endpoints
  (`GET /api/v1/blackout-schedules` and
  `GET /api/v1/blackout-schedules/{id}`) apply the same
  visibility filter as the blackout endpoints, and the
  alert override context endpoint
  (`GET /api/v1/alert-overrides/context/{connectionId}/{ruleId}`)
  now gates on `scopeVisibleToCaller` before reading
  override hierarchy. The MCP connection resolver logs
  RBAC denials so operators can correlate without
  widening the caller-visible surface. (#35)

## [1.0.0-alpha3] - 2026-04-08

### Added

- Add a Docker publish workflow that builds and pushes
  multi-platform images to GitHub Container Registry
  on version tags and main branch pushes.
- Add a production Docker Compose configuration using
  pre-built images with resource limits and log
  rotation.
- Add a Docker deployment guide to the documentation.
- Add a favicon to the web client.
- Replace the SQLite driver with a pure-Go
  implementation to support CGO-free builds.

### Changed

- Improve blackout status indicators and require
  confirmation before deleting a blackout. (#34)
- Limit blackout scope options to relevant entries
  only. (#33)
- Allow servers from auto-detected clusters to be
  reassigned to manual clusters. (#46)
- Hide alert threshold links for users who lack the
  required permission. (#40)
- Display errors to users when fetching unassigned
  servers fails.

### Fixed

- Fix the blackout dialog refreshing unnecessarily
  when underlying components update. (#47)
- Fix missing browser refresh after certain
  navigation actions and prevent title wrapping. (#45)
- Fix the replication type not carrying through to
  the edit dialog. (#44)
- Fix multiple potential crashes after a network
  failure and recovery. (#43)
- Fix a serialization error when updating server
  details. (#42)
- Fix a crash when clicking an empty cluster. (#39)
- Fix inconsistent alert operator values. (#38)
- Fix auto-detected clusters reappearing after
  deletion. (#36)
- Fix the is_shared flag for servers not being
  respected in all cases. (#35)
- Fix connection error alerts ignoring active
  blackouts. (#32)
- Fix MCP write access to databases. (#29)
- Fix SSL settings being silently dropped when
  creating or updating a server.
- Fix various issues with the database summary popup.
- Fix various TypeScript type safety issues in the
  web client.

### Security

- Fix MCP memory tools bypassing RBAC checks; all
  authenticated users could access the datastore
  without proper authorization.

## [1.0.0-alpha2] - 2026-03-04

### Fixed

- Fix a crash in the Add Server dialog when no clusters
  exist in the database.

## [1.0.0-alpha1] - 2026-03-02

Initial release.
