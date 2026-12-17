# API Reference

The AI DBA Workbench server provides a RESTful API for
client applications. This page provides interactive
documentation for exploring and testing the API.

## API Discovery

The API implements RFC 8631 for API discovery. All JSON
responses include a Link header pointing to the OpenAPI
specification:

```
Link: </api/v1/openapi.json>; rel="service-desc"
```

This enables API discovery tools like `restish` to
automatically understand the API structure.

## OpenAPI Specification

The OpenAPI 3.0.3 specification is available at the
following locations:

- At runtime via `GET /api/v1/openapi.json`.
- As a static file at `docs/admin-guide/api/openapi.json`.

You can use this specification with tools like Postman,
Insomnia, or any OpenAPI-compatible client.

## API Versioning

All REST API endpoints use version prefixes:

- The current version is `/api/v1/`.
- The MCP protocol uses `/mcp/v1` with separate
  versioning.

Version changes follow semantic versioning principles.
Breaking changes result in a new major version.

## Authentication

Most API endpoints require authentication. Include a
Bearer token in the Authorization header.

In the following example, the `curl` command uses a
Bearer token to authenticate:

```bash
curl -H "Authorization: Bearer YOUR_TOKEN" \
     https://localhost:8080/api/v1/connections
```

Tokens can be one of two types:

- Session tokens are obtained via
  `/api/v1/auth/login`.
- Service tokens are created via the server command
  line for programmatic access.

The web client authenticates with the session cookie
that login sets instead. The server refuses a request
that carries the cookie and changes state (any method
other than `GET`, `HEAD` or `OPTIONS`), and any login
request, with HTTP 403 when the browser reports it as
coming from another origin than the server's own or
the configured `http.cors_origin`, and with HTTP 415
when it has a body whose `Content-Type` is not
`application/json`. Other requests that use a Bearer
token are not checked.

For detailed authentication information, see
[Managing Users and Permissions](../managing-users-and-permissions/permission_model.md).

## Interactive API Browser

The interactive API browser renders the OpenAPI
specification in a searchable, navigable format.

[Open the API Browser](browser.md)

## Endpoint Summary

The API provides endpoints in the following categories.

### Authentication

| Method | Endpoint | Description |
|--------|----------|-------------|
| POST | `/api/v1/auth/login` | Authenticate and obtain a session token. |
| POST | `/api/v1/auth/logout` | Log out and clear the session cookie. |
| GET | `/api/v1/auth/oidc/start` | Start a federated (OIDC) login. |
| GET | `/api/v1/auth/oidc/callback` | Complete a federated (OIDC) login. |
| GET | `/api/v1/user/info` | Get the current user information. |
| GET | `/api/v1/capabilities` | Get server capability flags. |

### Connections

| Method | Endpoint | Description |
|--------|----------|-------------|
| GET | `/api/v1/connections` | List all connections. |
| POST | `/api/v1/connections` | Create a new connection. |
| GET | `/api/v1/connections/{id}` | Get a connection by ID. |
| PUT | `/api/v1/connections/{id}` | Update a connection. |
| DELETE | `/api/v1/connections/{id}` | Delete a connection; its metrics are removed in the background. |
| GET | `/api/v1/connections/{id}/databases` | List databases for a connection. |
| POST | `/api/v1/connections/{id}/query/validate` | Validate SQL against a connection without executing it. |
| GET | `/api/v1/connections/current` | Get the current connection. |
| POST | `/api/v1/connections/current` | Set the current connection. |
| DELETE | `/api/v1/connections/current` | Clear the current connection. |

### Clusters and Groups

| Method | Endpoint | Description |
|--------|----------|-------------|
| GET | `/api/v1/clusters` | Get the cluster topology hierarchy. |
| POST | `/api/v1/clusters` | Create a new cluster. |
| GET | `/api/v1/clusters/list` | List all clusters as a flat list. |
| GET | `/api/v1/clusters/{id}` | Get a cluster by ID. |
| PUT | `/api/v1/clusters/{id}` | Update a cluster. |
| DELETE | `/api/v1/clusters/{id}` | Delete a cluster; accepts numeric, server-{id}, or cluster-spock-{prefix} IDs. |
| GET | `/api/v1/clusters/{id}/servers` | List servers in a cluster. |
| POST | `/api/v1/clusters/{id}/servers` | Add a server to a cluster. |
| DELETE | `/api/v1/clusters/{id}/servers/{connectionId}` | Remove a server from a cluster. |
| GET | `/api/v1/clusters/{id}/relationships` | List cluster relationships. |
| DELETE | `/api/v1/clusters/{id}/relationships/{relationshipId}` | Delete a cluster relationship. |
| GET | `/api/v1/cluster-groups` | List the cluster groups visible to the caller. |
| POST | `/api/v1/cluster-groups` | Create a cluster group. |
| GET | `/api/v1/cluster-groups/{id}` | Get a cluster group by ID. |
| PUT | `/api/v1/cluster-groups/{id}` | Update a cluster group. |
| DELETE | `/api/v1/cluster-groups/{id}` | Delete a cluster group. |
| GET | `/api/v1/cluster-groups/{id}/clusters` | List the visible clusters in a group. |
| POST | `/api/v1/cluster-groups/{id}/clusters` | Create a cluster in a group. |

### Alerts

| Method | Endpoint | Description |
|--------|----------|-------------|
| GET | `/api/v1/alerts` | List alerts with filters. |
| GET | `/api/v1/alerts/counts` | Get alert counts by server and severity. |
| POST | `/api/v1/alerts/acknowledge` | Acknowledge an alert. |
| DELETE | `/api/v1/alerts/acknowledge` | Remove an alert acknowledgement. |
| PUT | `/api/v1/alerts/analysis` | Save an AI analysis for an alert. |
| GET | `/api/v1/alerts/reasoning` | Get why Tier 3 raised an anomaly alert. |

### Alert Rules

| Method | Endpoint | Description |
|--------|----------|-------------|
| GET | `/api/v1/alert-rules` | List all alert rules. |
| GET | `/api/v1/alert-rules/{id}` | Get an alert rule by ID. |
| PUT | `/api/v1/alert-rules/{id}` | Update an alert rule (caller must see every connection). |

### Alert Overrides

| Method | Endpoint | Description |
|--------|----------|-------------|
| GET | `/api/v1/alert-overrides/{scope}/{scopeId}` | List alert overrides for a scope. |
| PUT | `/api/v1/alert-overrides/{scope}/{scopeId}/{ruleId}` | Create or update an override. |
| DELETE | `/api/v1/alert-overrides/{scope}/{scopeId}/{ruleId}` | Delete an override. |
| GET | `/api/v1/alert-overrides/context/{connectionId}/{ruleId}` | Get the override editing context. |

### Blackouts

| Method | Endpoint | Description |
|--------|----------|-------------|
| GET | `/api/v1/blackouts` | List blackout windows. |
| POST | `/api/v1/blackouts` | Create a blackout window. |
| GET | `/api/v1/blackouts/{id}` | Get a blackout by ID. |
| PUT | `/api/v1/blackouts/{id}` | Update a blackout. |
| DELETE | `/api/v1/blackouts/{id}` | Delete a blackout. |
| POST | `/api/v1/blackouts/{id}/stop` | Stop an active blackout early. |
| GET | `/api/v1/blackout-schedules` | List blackout schedules. |
| POST | `/api/v1/blackout-schedules` | Create a blackout schedule. |
| GET | `/api/v1/blackout-schedules/{id}` | Get a blackout schedule by ID. |
| PUT | `/api/v1/blackout-schedules/{id}` | Update a blackout schedule. |
| DELETE | `/api/v1/blackout-schedules/{id}` | Delete a blackout schedule. |

### Notification Channels

| Method | Endpoint | Description |
|--------|----------|-------------|
| GET | `/api/v1/notification-channels` | List all notification channels. |
| POST | `/api/v1/notification-channels` | Create a notification channel (caller must see every connection). |
| GET | `/api/v1/notification-channels/{id}` | Get a channel by ID. |
| PUT | `/api/v1/notification-channels/{id}` | Update a channel (caller must see every connection). |
| DELETE | `/api/v1/notification-channels/{id}` | Delete a channel (caller must see every connection). |
| POST | `/api/v1/notification-channels/{id}/test` | Send a test notification. |
| GET | `/api/v1/notification-channels/{id}/recipients` | List email recipients. |
| POST | `/api/v1/notification-channels/{id}/recipients` | Add an email recipient (caller must see every connection). |
| PUT | `/api/v1/notification-channels/{id}/recipients/{recipientId}` | Update a recipient (caller must see every connection). |
| DELETE | `/api/v1/notification-channels/{id}/recipients/{recipientId}` | Delete a recipient (caller must see every connection). |

### Channel Overrides

| Method | Endpoint | Description |
|--------|----------|-------------|
| GET | `/api/v1/channel-overrides/{scope}/{scopeId}` | List channel overrides for a scope. |
| PUT | `/api/v1/channel-overrides/{scope}/{scopeId}/{channelId}` | Create or update an override. |
| DELETE | `/api/v1/channel-overrides/{scope}/{scopeId}/{channelId}` | Delete an override. |

### Probe Configuration

| Method | Endpoint | Description |
|--------|----------|-------------|
| GET | `/api/v1/probe-configs` | List probe configurations. |
| GET | `/api/v1/probe-configs/{id}` | Get a probe configuration by ID. |
| PUT | `/api/v1/probe-configs/{id}` | Update a probe configuration (a global one needs the caller to see every connection). |

### Probe Overrides

| Method | Endpoint | Description |
|--------|----------|-------------|
| GET | `/api/v1/probe-overrides/{scope}/{scopeId}` | List probe overrides for a scope. |
| PUT | `/api/v1/probe-overrides/{scope}/{scopeId}/{probeName}` | Create or update an override. |
| DELETE | `/api/v1/probe-overrides/{scope}/{scopeId}/{probeName}` | Delete an override. |

### Server Information

| Method | Endpoint | Description |
|--------|----------|-------------|
| GET | `/api/v1/server-info/{connection_id}` | Get server information. |
| GET | `/api/v1/server-info/{id}/ai-analysis` | Get an AI database analysis. |

### Metrics

| Method | Endpoint | Description |
|--------|----------|-------------|
| GET | `/api/v1/metrics/query` | Query bucketed metrics for preset or custom windows, or the latest raw rows; `exclude_system_schemas` filters out system relations in both modes. |
| GET | `/api/v1/metrics/baselines` | Get metric baseline values. |
| GET | `/api/v1/metrics/anomaly-comparison` | Compare a metric with its anomaly baselines. |
| GET | `/api/v1/metrics/anomaly-comparison/metrics` | List the metrics the anomaly comparison accepts. |
| GET | `/api/v1/metrics/performance-summary` | Get a performance summary. |
| GET | `/api/v1/metrics/database-summaries` | Get database-level summaries over a time window, ordered by database name. |
| GET | `/api/v1/metrics/top-queries` | Get the top queries by resource usage over a time window. |
| GET | `/api/v1/metrics/connection-groups` | Get connection counts grouped by user, client, or database. |
| GET | `/api/v1/metrics/query-stats` | Get period-scoped statistics for a query. |
| GET | `/api/v1/metrics/latest` | Get the latest probe snapshot per entity. |

### Timeline

| Method | Endpoint | Description |
|--------|----------|-------------|
| GET | `/api/v1/timeline/events` | List timeline events. |

The endpoint takes absolute `start_time` and `end_time`
values as RFC 3339 timestamps, and validates them with the
same rules as a custom window on `/api/v1/metrics/query`,
described under Metric Time Windows below: the end must fall
strictly after the start, the start must fall before the
present moment, the span must not exceed 366 days, and an
end in the future is clamped to the present moment.

### Overview

| Method | Endpoint | Description |
|--------|----------|-------------|
| GET | `/api/v1/overview` | Get an AI-generated estate overview. |
| GET | `/api/v1/overview/stream` | Stream overview generation via SSE. |

Both endpoints apply per-user limits on the summaries they
generate. A caller over the limit receives the cached summary
for the scope, even if it is stale; when none exists, the
endpoint returns `429 Too Many Requests` with a `Retry-After`
header giving the wait in seconds. The
[server configuration](../../configuration/server/configuration_file.md#using-the-ai-overview-rate-limit-properties)
describes the limits.

### Conversations

| Method | Endpoint | Description |
|--------|----------|-------------|
| GET | `/api/v1/conversations` | List conversations. |
| POST | `/api/v1/conversations` | Create a conversation. |
| DELETE | `/api/v1/conversations` | Delete all conversations. |
| GET | `/api/v1/conversations/{id}` | Get a conversation by ID. |
| PUT | `/api/v1/conversations/{id}` | Update a conversation. |
| PATCH | `/api/v1/conversations/{id}` | Rename a conversation. |
| DELETE | `/api/v1/conversations/{id}` | Delete a conversation. |

### LLM Proxy

| Method | Endpoint | Description |
|--------|----------|-------------|
| GET | `/api/v1/llm/providers` | List LLM providers (public). |
| GET | `/api/v1/llm/models` | List available models (public). |
| GET | `/api/v1/llm/health` | Check LLM proxy health (public). |
| POST | `/api/v1/llm/chat` | Send a chat message to the LLM. |
| POST | `/api/v1/llm/chat/stream` | Stream a chat response as SSE. |
| POST | `/api/v1/llm/embed` | Generate embeddings for input text. |
| POST | `/api/v1/llm/embed/multimodal` | Generate embeddings for multimodal (text and image) inputs. |
| POST | `/api/v1/llm/rerank` | Rerank documents against a query. |

### Memory

| Method | Endpoint | Description |
|--------|----------|-------------|
| GET | `/api/v1/memories` | List pinned memories. |
| DELETE | `/api/v1/memories/{id}` | Delete a memory. |
| PATCH | `/api/v1/memories/{id}` | Update a memory pin status; system memories need `store_system_memory`. |

### MCP Tools

| Method | Endpoint | Description |
|--------|----------|-------------|
| GET | `/api/v1/mcp/tools` | List available MCP tools. |
| POST | `/api/v1/mcp/tools/call` | Execute an MCP tool. |

### RBAC Management

| Method | Endpoint | Description |
|--------|----------|-------------|
| GET | `/api/v1/rbac/users` | List all users. |
| POST | `/api/v1/rbac/users` | Create a user. |
| PUT | `/api/v1/rbac/users/{id}` | Update a user. |
| DELETE | `/api/v1/rbac/users/{id}` | Delete a user. |
| GET | `/api/v1/rbac/users/{id}/privileges` | Get a user's effective privileges. |
| GET | `/api/v1/rbac/groups` | List all groups. |
| POST | `/api/v1/rbac/groups` | Create a group. |
| GET | `/api/v1/rbac/groups/{id}` | Get a group by ID. |
| PUT | `/api/v1/rbac/groups/{id}` | Update a group. |
| DELETE | `/api/v1/rbac/groups/{id}` | Delete a group. |
| POST | `/api/v1/rbac/groups/{id}/members` | Add a group member. |
| DELETE | `/api/v1/rbac/groups/{id}/members/{type}/{memberId}` | Remove a group member. |
| GET | `/api/v1/rbac/groups/{id}/effective-privileges` | Get group effective privileges. |
| POST | `/api/v1/rbac/groups/{id}/privileges/mcp` | Grant a group an MCP privilege. |
| DELETE | `/api/v1/rbac/groups/{id}/privileges/mcp?name={privilege}` | Revoke an MCP privilege from a group. |
| POST | `/api/v1/rbac/groups/{id}/privileges/connections` | Grant a group connection access. |
| DELETE | `/api/v1/rbac/groups/{id}/privileges/connections/{connection_id}` | Revoke a group's connection access. |
| GET | `/api/v1/rbac/groups/{id}/permissions` | Get group admin permissions (superuser only). |
| POST | `/api/v1/rbac/groups/{id}/permissions` | Grant a group an admin permission (superuser only). |
| DELETE | `/api/v1/rbac/groups/{id}/permissions/{permission}` | Revoke an admin permission from a group (superuser only). |
| GET | `/api/v1/rbac/tokens` | List all API tokens. |
| POST | `/api/v1/rbac/tokens` | Create an API token. |
| DELETE | `/api/v1/rbac/tokens/{id}` | Delete an API token. |
| GET | `/api/v1/rbac/tokens/{id}/scope` | Get a token scope. |
| PUT | `/api/v1/rbac/tokens/{id}/scope` | Set a token scope. |
| DELETE | `/api/v1/rbac/tokens/{id}/scope` | Clear a token scope. |
| GET | `/api/v1/rbac/privileges/mcp` | List all MCP privilege identifiers. |
| GET | `/api/v1/rbac/audit` | List RBAC audit events (superuser only). |

### Utilities

| Method | Endpoint | Description |
|--------|----------|-------------|
| POST | `/api/v1/chat/compact` | Compact chat history. |
| GET | `/health` | Check server health (no auth required). |

## Metric Time Windows

The `/api/v1/metrics/query` endpoint accepts either a
rolling preset or an explicit window. The `time_range`
parameter takes one of the `1h`, `6h`, `24h`, `7d`, and
`30d` presets, or the value `custom`; the following
parameters select the window:

| Parameter | Required | Description |
|-----------|----------|-------------|
| `time_range` | No | The window selector; defaults to `1h`. |
| `time_start` | For `custom` | The window start, as RFC 3339. |
| `time_end` | For `custom` | The window end, as RFC 3339. |

A preset selects a rolling window that ends at the
present moment; the server ignores `time_start` and
`time_end` for every preset. The `custom` value selects
the window between the two supplied timestamps instead.

The server validates a custom window against the
following rules, and returns status 400 with an
explanatory message when a request breaks one:

- The request must supply both `time_start` and
  `time_end`.
- Both timestamps must parse as RFC 3339 values.
- The end must fall strictly after the start.
- The start must fall before the present moment.
- The span must not exceed 366 days.

Three endpoints apply a tighter limit of 30 days on top of
that, because their cost grows with the window rather than
being absorbed by a wider bucket:
`/api/v1/metrics/top-queries`,
`/api/v1/metrics/performance-summary` and
`/api/v1/metrics/database-summaries`. A span longer than 30
days but no longer than 366 days is rejected with
`invalid time range: span must not exceed 30 days`, and a
span longer than 366 days with the 366 day message above.
Thirty days is the longest preset, so no preset is
affected.

The server clamps an end time in the future to the
present moment rather than rejecting the request,
because a picker set to the current day often overshoots
by a few minutes. The span limit protects the server
because the bucket width derives from the span; an
unbounded window would let a single request scan an
arbitrary amount of history.

In the following example, the `curl` command queries CPU
metrics for an eight-hour window in the past:

```bash
QUERY="probe_name=pg_sys_cpu_info&connection_id=1"
WINDOW="time_range=custom&time_start=2026-07-01T09:00:00Z"
WINDOW="$WINDOW&time_end=2026-07-01T17:00:00Z"

curl -H "Authorization: Bearer YOUR_TOKEN" \
     "https://localhost:8080/api/v1/metrics/query?$QUERY&$WINDOW"
```

The `/api/v1/metrics/query`,
`/api/v1/metrics/connection-groups`,
`/api/v1/metrics/database-summaries`,
`/api/v1/metrics/performance-summary`,
`/api/v1/metrics/query-stats` and
`/api/v1/metrics/top-queries` endpoints support a custom
window with the same three parameters and the same rules;
`performance-summary` derives its bucket width from the
resolved window, one sixtieth of the span with a ten second
floor.

The `/api/v1/metrics/database-summaries` endpoint defaults
to `time_range=24h` when the request names no window, and
bounds every figure in the response by the resolved window.
The database size, the connection count, the dead tuple
ratio and the transaction rate all describe the state at
the end of the window rather than the present moment, so a
window that ends in the past reports each database as the
database stood then. A window that ends at the present
moment returns the current figures, as before. The endpoint
returns an empty `databases` array when the metrics schema
has not been created yet; any other query failure returns
status 500 rather than a partial or empty list.

The `/api/v1/metrics/query` and
`/api/v1/metrics/performance-summary` endpoints accept at
most 100 entries in `connection_ids`, because each one adds
a further set of queries to the request; a longer list
returns status 400.

The `/api/v1/metrics/query` endpoint accepts the optional
`exclude_system_schemas` parameter in both its bucketed and
latest-row modes. When the value is `true` or `1`, the
server leaves out the rows of the `pg_catalog`,
`information_schema` and `pg_toast*` schemas, as
`pg_stat_user_tables` does and as the parameter of the same
name on `/api/v1/metrics/latest` does. The parameter applies
only to a probe with a `schemaname` column; a request that
sets it for any other probe returns status 400. With the
parameter set, the `dead_tuple_ratio` metric totals the live
and dead tuples of the user relations in each sample, and a
sample with no user relations reports 0.

Within a bucket, the `dead_tuple_ratio` metric combines
samples according to the `aggregation` parameter. The
`last` aggregation takes the percentage of the latest
sample's totals. The `avg`, `sum`, `min` and `max`
aggregations add up the live and dead totals of every
sample in the bucket and take the percentage of those
sums; a bucket can therefore report a nonzero ratio under
`avg` even when its latest sample reports 0.

The `/api/v1/metrics/top-queries` endpoint defaults to
`time_range=1h` when the request names no window.
PostgreSQL reports the `pg_stat_statements` counters
cumulatively, so the endpoint sums the differences between
consecutive samples in the window rather than reading one
sample. The behaviour that follows from that is:

- The `calls`, `total_exec_time`, `rows`,
  `shared_blks_hit` and `shared_blks_read` fields report
  the activity inside the window.
- The `mean_exec_time` field divides the windowed total
  execution time by the windowed call count.
- The `min_exec_time` and `max_exec_time` fields remain
  lifetime figures for the statement, because a window
  extreme cannot be recovered by differencing two lifetime
  extremes. Ordering on either field therefore sorts a
  windowed list on a lifetime figure.
- A pair of samples whose counters went backwards is
  discarded as a `pg_stat_statements_reset()`, so a reset
  inside the window loses the activity of that one
  interval rather than producing a negative figure.
- A statement that the collector sampled but that ran no
  calls inside the window is left out of the response
  altogether.
- A custom window may span at most 30 days, which is the
  longest preset; the endpoint rejects a longer span with
  `span must not exceed 30 days`, as described under
  Metric Time Windows below.
- The collector reads `pg_stat_statements` in one
  database per collection: it tries the connection's
  own database first and then the other databases in
  name order, and a database without the extension, or
  where the read fails, moves it on to the next. It
  stores each statement under the database the statement
  ran in, which it resolves from the statement's `dbid`.
  Collectors from earlier releases stored each counter
  once per such database, under the name of the database
  they read it through. The
  endpoint counts each counter once, and a
  `database_name` filter sums only the counters of the
  statements that ran in that database.
- The optional `query_text` parameter keeps only the
  statements whose text contains the term, ignoring case;
  the term is a plain substring, so `%` and `_` match
  themselves rather than acting as wildcards. The term is
  matched against the text with passwords in known forms
  already masked, as described under Masked Credentials
  below, and `X-Total-Count` and paging reflect the
  filtered set. A term longer than 1,000 characters, or one
  that is not valid UTF-8 or contains a NUL character,
  returns status 400.

### Query Response Envelope

The `/api/v1/metrics/query` endpoint returns an object that
describes the window the server queried alongside the data
the server found. The bucketed mode described above returns
this envelope; the latest-rows mode, which a request selects
by passing `limit` or `order_by`, is unchanged and still
returns the matching rows.

For `pg_stat_statements`, the latest-rows mode returns the
newest reading of each statement once, whichever database the
collector read it through. The collector stores each reading
under the database the statement ran in, resolved from its
`dbid`; collectors from earlier releases stored it under the
database they read it through instead, once for each database
with the extension, and of those copies the one from the
database whose name sorts first is kept. A `database_name`
filter tests the reading kept, so it returns a statement only
when its newest reading carries the named database, rather than
returning an older reading that does. To select statements by
the database they ran in whichever collector stored them, use
`statement_database_name`.

In the following example, the server answers a six-hour
preset with a five-minute bucket width:

```json
{
  "probe_name": "pg_stat_all_tables",
  "connection_ids": [1],
  "time_range": "6h",
  "time_start": "2026-09-16T06:00:00Z",
  "time_end": "2026-09-16T12:00:00Z",
  "bucket_seconds": 300,
  "buckets": 72,
  "aggregation": "avg",
  "series": [
    {
      "name": "n_live_tup",
      "metric": "n_live_tup",
      "unit": "",
      "data": [
        {"time": "2026-09-16T06:00:00Z", "value": null},
        {"time": "2026-09-16T06:05:00Z", "value": 90},
        {"time": "2026-09-16T06:10:00Z", "value": 90, "filled": true}
      ]
    }
  ]
}
```

The following table describes the fields of the envelope:

| Field | Description |
|-------|-------------|
| `probe_name` | The probe the series were read from. |
| `connection_ids` | The connections the query covered. |
| `time_range` | The range selection the caller asked for. |
| `time_start` | The start of the first bucket, as RFC 3339. |
| `time_end` | The resolved window end, as RFC 3339. |
| `bucket_seconds` | The bucket width the query binned by. |
| `buckets` | The bucket count the query divided the window into. |
| `aggregation` | The aggregate applied within each bucket. |
| `series` | One entry per metric, per connection. |

The server divides the window into the number of buckets the
request asked for, then clamps that count to one bucket per
probe collection interval, because a bucket narrower than the
interval cannot hold a sample of its own. The server rounds
the bucket width up to a whole second, so a window that does
not divide evenly can take fewer buckets than requested; a
one-hour window in 500 buckets gives 450 buckets of eight
seconds. The buckets end at `time_end`, which they exclude, so
no bucket opens at the end; `buckets` and `bucket_seconds`
report the count and the width the query actually used.

When the width does not divide the window, the server counts
the buckets back from `time_end`, so every bucket is full and
the last one ends exactly at `time_end`. The first bucket then
starts up to one width before the requested start, includes
any samples collected in those extra seconds, and `time_start`
reports that earlier start. A window that divides evenly, such
as the one-hour preset in 60 buckets, starts exactly at the
requested start.

Every point in a series carries a `time` and a `value`, and a
point may also carry `filled`:

- A `value` of null marks a bucket that collected no data and
  had no earlier value to carry forward, so a chart draws a
  gap rather than a line across the bucket.
- A `filled` value of true marks a value carried forward from
  an earlier sample rather than aggregated from a sample of
  the bucket's own; the field is absent for every other point.

Because the envelope reports the window back to the caller,
a client can anchor a chart axis to the window the client
requested rather than to the extent of the data that came
back. An instance holding a few hours of history therefore
draws a 30-day request as a mostly empty 30-day axis, rather
than as the same chart a one-hour request produces.

### Masked Credentials

The `/api/v1/metrics/latest` endpoint and the latest-rows mode
of `/api/v1/metrics/query` mask credentials on a best-effort
basis, much as the `query_datastore` MCP tool does; the
setting values below are the exception, since the tool masks
them whole:

- A connection string setting, such as `primary_conninfo`, is
  returned as stored when the masking finds no password in it,
  as when the collector has already masked its passwords, and
  as `********` otherwise, so the value is never returned partly
  rewritten. An archive or recovery command, such as
  `archive_command` or `restore_command`, is returned as
  stored when it is already in the form the collector stores,
  with its program name kept and its arguments and any
  environment variable values replaced, as in
  `PGPASSWORD=******** pgbackrest ********`, and as `********`
  otherwise. The value of any other setting that can hold a
  credential, such as `ssl_passphrase_command`, is returned as
  `********`. The `query_datastore` tool returns all of these
  as `********`.
- The `setting`, `reset_val` and `boot_val` columns of
  `pg_settings` cannot be named in `order_by`, since sorting on
  them could reveal the order of masked values; such a request
  returns `400 Bad Request`.
- Secret options in `pg_hba_file_rules.options`, such as
  `ldapbindpasswd`, have their values masked, and a non-empty
  `pg_hba_file_rules.error` is returned as `********`, since it
  can quote an option.
- Passwords in known forms in query text, Spock DDL
  statements, error messages and row images are masked; each
  value is first cut to 65,536 characters, and row images are
  returned as text, since masking can leave them invalid as
  JSON.
- A column whose name marks it as a secret is never returned
  and cannot be named in `order_by`.

The statement text returned by `/api/v1/metrics/top-queries` is
cut and masked in the same way. Configuration
change events from `/api/v1/timeline/events` still report a
change to a setting that can hold a credential, but mask its old
and new values in the same way as `/api/v1/metrics/latest`.
Alert descriptions returned by `/api/v1/alerts` and in the
alert events of `/api/v1/timeline/events` are cut and masked
in the same way as query text, since a connection alert quotes
the connection error, as is the `connection_error` of each
server in the cluster topology from `/api/v1/clusters`.

The masking cannot recognise every form a password can take,
so query text and replicated row data may still contain
sensitive values, including passwords in other forms.

## Metric Baselines and Anomaly Comparison

The `/api/v1/metrics/baselines` endpoint returns the baseline
rows the alerter has stored for a connection; it requires the
`connection_id` and `probe_name` parameters. The endpoint returns
each stored row as it is, one per metric, database and period,
rather than an average across periods. The following table
describes the optional parameters:

| Parameter | Description |
|-----------|-------------|
| `metrics` | A comma-separated list of metric names to return. |
| `period_type` | The period type to return: `all` (the default), `hourly` or `daily`. |
| `database_name` | Restricts the rows to one database; without it, the rows for every database are returned. |

Each row carries the `metric`, `database_name` (null for a
server-level metric), `period_type`, `hour_of_day` and
`day_of_week` (null when they do not apply), `mean`, `stddev`,
`min`, `max`, `sample_count` and `earliest_sample_at`. The `p50`,
`p95` and `p99` values are derived from the mean and standard
deviation rather than measured. An unknown `period_type` returns
a 400 response.

The `/api/v1/metrics/anomaly-comparison/metrics` endpoint lists
the baselined metrics that the comparison accepts. Each entry has
a `name`, the `probe_name` of the probe that collects it and
`per_database`, which is true when the comparison needs a
`database_name`.

The `/api/v1/metrics/anomaly-comparison` endpoint returns the
raw values of one metric, bucketed over a time window, with the
band that the alerter's tier 1 detection would score each value
against. The server reuses the alerter's selection, warmup and
scoring code, so the band matches the alerter's verdict. The
following table describes the parameters:

| Parameter | Required | Description |
|-----------|----------|-------------|
| `connection_id` | Yes | The connection to compare. |
| `metric` | Yes | A metric from the metrics listing. |
| `database_name` | For per-database metrics | The database to compare; a server-level metric rejects it. |
| `model` | No | `as_scored` (the default), `hourly`, `daily` or `all`. |
| `sensitivity` | No | The band width in standard deviations, above 0 and at most 10; defaults to the alerter's setting. |
| `buckets` | No | The number of points, from 1 to 500; defaults to 300. |
| `time_range` | No | A window preset or `custom`; defaults to `24h`. |
| `time_start` | For `custom` | The window start, as RFC 3339. |
| `time_end` | For `custom` | The window end, as RFC 3339. |

The `as_scored` model selects, for each point, the baseline the
alerter would use at that time; the other models pin one period
type. Each point has the `time` and `value`, and the baseline
applied to it: `period_type`, `mean`, `stddev` (the effective
divisor after the variance floor), `cold` (true when the
baseline is not yet warm and the alerter would not score the
point), `z_score` and `outside` (true when the point lies outside
the band). The baseline fields are null when no baseline row
applies. The response also reports the `sensitivity` used, the
`default_sensitivity`, the `baselines_as_of` time of the newest
baseline and the `scoring_source`, which is `alerter` when the
alerter has published its scoring settings and `defaults` when
the server has used the shipped defaults instead.

The comparison applies the current baselines to every point in
the window; it does not reconstruct the baselines that existed
when each sample was collected.

## Alert Time Filters

The `/api/v1/alerts` endpoint accepts two pairs of optional time
filters, each taking an RFC 3339 timestamp. The `start_time` and
`end_time` parameters keep only the alerts triggered within the
range. The `active_start` and `active_end` parameters keep the
alerts that were active at any instant in the range; an alert
qualifies when it triggered at or before `active_end` and did not
clear before `active_start`. An alert that triggered before the
range and cleared inside it therefore matches the second pair but
not the first.

Either bound of a pair may be given alone, and the endpoint
ignores a timestamp it cannot parse, leaving that side of the
range open. When `active_start` is later than `active_end`, the
endpoint returns status 400; equal bounds are allowed. The
`total` count and paging reflect the filtered set.

## Error Responses

All API errors return a consistent JSON format.

In the following example, the server returns an error
response:

```json
{
  "error": "Description of the error"
}
```

The following table lists common HTTP status codes:

| Status | Meaning |
|--------|---------|
| 200 | Success. |
| 400 | Bad request with invalid parameters. |
| 401 | Unauthorized with missing or invalid token. |
| 403 | Forbidden with insufficient permissions. |
| 404 | Not found because resource does not exist. |
| 405 | Method not allowed. |
| 500 | Internal server error. |
| 503 | Service unavailable. |
