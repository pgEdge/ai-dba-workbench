# Managing Alert Rules

Alert rules define the conditions that trigger threshold-based alerts. Each
rule specifies a metric to monitor, a comparison operator, and a threshold
value. The alerter includes 30 built-in rules and supports custom rules.
[Understanding Alert Behavior](alert_behavior.md) describes how the alerter
resolves overrides and how alerts move from active to cleared.

## Editing Rule Defaults

The `Alert Defaults` tab of the Administration console lists every alert rule,
grouped by category, with the rule's metric, condition, severity, and enabled
state. The defaults apply to every server that has no override for the rule.

![The Alert Defaults tab of the Administration console](../../images/admin_alert_defaults.png)

To change a rule's defaults, select the edit icon in the rule's row. The
`Edit alert rule` dialog enables or disables the rule and sets the comparison
operator, the threshold, and the severity.

![The Edit alert rule dialog](../../images/admin_edit_alert_rule.png)

Changing a rule's defaults requires the `manage_alert_rules` permission and
the ability to see every server; the
[Enabling and Disabling Rules](#enabling-and-disabling-rules) section describes
the requirement.

## Managing Overrides

Use the `ALERT OVERRIDES` tab of the server, cluster, or group edit dialog to
manage overrides; the
[server dashboard](../../user-guide/dashboards/server.md#alert-overrides-tab)
documentation describes the tab. The override panel shows all alert rules with
their current effective settings.

![The ALERT OVERRIDES tab with one server-level override](../../images/admin_alert_overrides_tab.png)

Rules without an override at the current level appear dimmed to indicate that
the setting is inherited from a higher level or the global default.
[Hierarchical Overrides](alert_behavior.md#hierarchical-overrides) describes how the alerter
chooses between server, cluster, group, and global settings.

### Editing Overrides from Alerts

You can edit an override directly from a threshold alert in the
`Active Alerts` panel. Select the tune icon (tooltip `Edit alert override`) on
the alert to open the `Edit alert override` dialog for the alert's rule.

In the dialog, use the `Scope` drop-down to choose whether the override applies
to the server, the cluster, or the group; the dialog pre-selects the scope
where the alert originated. Then set the operator, threshold, severity, and
enabled state for the selected override.

![The Edit alert override dialog](../../images/edit_alert_override.png)

The dialog disables each scope above the highest existing override. For
example, if a server-level override exists for a rule, the dialog disables the
cluster and group scopes, because the more specific server-level override takes
precedence. This behavior prevents users from creating overrides that the
alerter would never apply.

!!! hint

    A tooltip on each disabled scope explains why the scope is unavailable.

## Enabling and Disabling Rules

Rules can be enabled or disabled globally or at any level of the hierarchy. A
disabled rule is not evaluated during threshold checks. You can disable
built-in rules that do not apply to your environment or enable rules that
require specific PostgreSQL extensions.

To disable a rule globally, set `default_enabled` to `false` in the rule
definition. To disable a rule for a specific scope, create an override with
`enabled` set to `false`.

A rule's defaults apply to every server without an
override, so changing them requires the
`manage_alert_rules` permission and the ability to see
every server; anyone else receives a 403, as though
they lacked the permission. A server counts when the
caller can see it in any way, including one they own or
one shared with them; superusers, and users granted
access to all connections, always see every server.

## Interrupting Server Monitoring

Clearing `Monitor this server` stops all monitoring of the server, not only
alerting: the collector stops collecting metrics from the server, and the
alerter closes the server's active alerts. To silence alerts while the
Workbench continues collecting metrics, schedule a blackout, as described in
[Managing Blackouts](../../user-guide/alerts/blackouts.md), or disable
individual rules for the server with an override, as described in
[Managing Overrides](#managing-overrides).

To stop monitoring a server, open the server's `Server Settings` dialog and
clear the `Monitor this server` checkbox on the `DETAILS` tab.

![The Monitor this server option on the DETAILS tab](../../images/server_settings_monitor_option.png)

On its next cleanup cycle, which runs every 30 seconds, the alerter clears
every active alert on the server, of every type. The alerter prefixes the
description of each alert it closes with `Monitoring stopped:`, to show that an
operator stopped monitoring the server rather than that the reported condition
ended. The closed alerts then age out under the normal retention period.

The alerter sends no clear notifications for these alerts, because nothing
observed the conditions resolve, and an operator who has just stopped
monitoring a server does not need a burst of messages that announce the alerts
as fixed. The alerter logs each alert that it closes this way.

When you select `Monitor this server` again, the alerter does not reopen the
closed alerts. A condition that persists raises a new alert on the next
evaluation cycle, subject to the usual re-raise cooldown.

## Creating Custom Rules

The Workbench has no console or REST API support for creating an alert rule;
the `Alert Defaults` tab and the `/api/v1/alert-rules` endpoints edit only the
rules that already exist. To add a custom rule, insert a row into the
`alert_rules` table of the datastore with SQL, following the structure that
[Rule Structure](#rule-structure) describes and with `is_built_in` set to
`false`.

The alerter evaluates a custom rule only when the rule's `metric_name` is a
metric that the alerter already implements; the `Metric` column of the
`Alert Defaults` tab lists those metrics. A rule on any other metric never
fires; with debug logging enabled, the alerter logs `metric not implemented`
for the rule's metric on each evaluation. A custom rule is therefore useful
for a second threshold on an existing metric, such as a critical-severity rule
on `connection_utilization_percent` alongside the built-in warning rule.

## Rule Structure

Each alert rule contains the following fields:

| Field | Description |
|-------|-------------|
| `name` | A human-readable name for the rule. |
| `description` | A detailed explanation of what the rule detects. |
| `category` | The category grouping for the rule. |
| `metric_name` | The metric identifier to evaluate. |
| `default_operator` | The comparison operator. |
| `default_threshold` | The threshold value for comparison. |
| `default_severity` | The alert severity (`critical`, `warning`, `info`). |
| `default_enabled` | Whether the rule is enabled by default. |
| `required_extension` | An optional PostgreSQL extension the rule needs. The alerter reads the newest `pg_extension` snapshot for each connection, skips connections that lack the extension, and leaves any existing alert on such a connection active rather than resolving it. |
| `is_built_in` | Indicates whether the rule is built-in. |

## Comparison Operators

The alerter supports six comparison operators:

- `>` triggers when the metric value is greater than the threshold.
- `>=` triggers when the metric value is at least the threshold.
- `<` triggers when the metric value is less than the threshold.
- `<=` triggers when the metric value is at most the threshold.
- `==` triggers when the metric value equals the threshold.
- `!=` triggers when the metric value does not equal the threshold.

## Severity Levels

Alert rules use three severity levels:

- `critical` indicates a severe issue requiring immediate attention.
- `warning` indicates a potential problem that should be investigated.
- `info` indicates an informational condition for awareness.

## Rule Categories

Built-in rules are organized into the following categories:

- Connection rules monitor database connections, session state, TLS
  configuration, and session encryption.
- Replication rules monitor replication lag, slot status, Spock exceptions, and
  Spock conflict resolutions.
- Performance rules monitor query performance and locking.
- Storage rules monitor disk usage and table maintenance.
- System rules monitor CPU, memory, and system resources.
- Availability rules monitor the collection itself, reporting probes that fall
  behind or stop collecting.

## Connection Security Rules

The connections category includes three built-in rules that check each
server's TLS configuration against NSA's December 2026 post-quantum guidance.
The guidance recommends TLS 1.3 with a hybrid post-quantum key exchange such
as `X25519MLKEM768`; a hybrid key exchange protects sessions recorded today
from decryption by a future quantum computer. The rules use info severity, the
`==` operator with a threshold of 1, and have no extension requirement. The
`tls_hybrid_key_exchange_missing` and `tls_min_protocol_below_1_3` rules are
enabled by default; the `tls_hybrid_key_exchange_needs_upgrade` rule is
disabled by default.

The following table shows the built-in connection security rules and the
condition under which each metric reports 1:

| Rule | Metric | Condition |
|------|--------|-----------|
| `tls_hybrid_key_exchange_missing` | `pg_settings.tls_hybrid_kex_missing` | PostgreSQL 18 or later with `ssl` on and no hybrid group in `ssl_groups` |
| `tls_min_protocol_below_1_3` | `pg_settings.tls_min_protocol_below_13` | `ssl` on and `ssl_min_protocol_version` is not `TLSv1.3` |
| `tls_hybrid_key_exchange_needs_upgrade` | `pg_settings.tls_hybrid_kex_needs_upgrade` | PostgreSQL 17 or earlier with `ssl` on |

Each metric reports 0 when the server has `ssl` off, so the rules stay quiet
on a server that does not accept TLS connections. Each alert clears through
the normal threshold path once the configuration is fixed.

The `tls_hybrid_key_exchange_missing` rule reports a PostgreSQL 18 server whose
`ssl_groups` setting names none of the hybrid groups `X25519MLKEM768`,
`SecP256r1MLKEM768`, or `SecP384r1MLKEM1024`. The alerter matches the group
names without regard to case. The value `DEFAULT` counts as including
`X25519MLKEM768`, because the `DEFAULT` keyword exists only in OpenSSL 3.5 and
later, whose default group list starts with `X25519MLKEM768`; a value that also
removes that group, such as `DEFAULT:-X25519MLKEM768`, counts as having no
hybrid group, and the rule reports it. OpenSSL applies the list in order, and a
removal takes out only a group added before it, so the alerter does the same:
`X25519MLKEM768:X25519:-X25519MLKEM768` has no hybrid group, whilst
`-X25519MLKEM768:DEFAULT` keeps `X25519MLKEM768`. OpenSSL marks every group in
that default list as optional, however, so an OpenSSL build without ML-KEM
support accepts `DEFAULT` but offers only classical groups. Standard OpenSSL
3.5 builds include ML-KEM; on a custom or vendor build, confirm that ML-KEM is
available before relying on `DEFAULT`, or list a hybrid group explicitly.

A hybrid group listed with the OpenSSL `?` prefix, as in
`?X25519MLKEM768:X25519`, does not count. OpenSSL ignores a `?` group that it
cannot implement, so a server built against OpenSSL 3.3 or 3.4 accepts that
value but offers only classical key exchange. The alerter cannot see the
server's OpenSSL version, so the rule reports the server until a hybrid group
appears without the prefix; OpenSSL rejects an unknown group listed that way.

The hybrid groups require a server built against OpenSSL 3.5 or later; on such
a server, add a hybrid group ahead of the classical groups in
`postgresql.conf`:

```ini
ssl_groups = 'X25519MLKEM768:X25519:prime256v1'
```

The `tls_min_protocol_below_1_3` rule reports a server that still accepts TLS
versions older than 1.3. PostgreSQL's default `ssl_min_protocol_version` is
`TLSv1.2`, so the rule fires on a default configuration. Hybrid groups are
available only in TLS 1.3, so a client that negotiates TLS 1.2 never uses a
hybrid key exchange. Raise the minimum version in `postgresql.conf`:

```ini
ssl_min_protocol_version = 'TLSv1.3'
```

Both settings take effect on a configuration reload, such as
`SELECT pg_reload_conf();`, without a restart. Check the server log after the
reload: if OpenSSL rejects the new values, PostgreSQL logs the error and keeps
the previous TLS configuration in effect, whilst `pg_settings` shows the new
values, so the rules can clear even though the change has not taken effect.

The `tls_hybrid_key_exchange_needs_upgrade` rule reports a server running
PostgreSQL 17 or earlier. These releases configure key exchange through
`ssl_ecdh_curve`, which accepts a single elliptic curve and cannot select a
hybrid group. The only remedy is an upgrade to PostgreSQL 18, so the rule is
disabled by default to avoid a standing alert on every older server; enable it
globally or for the scopes where you want to track servers awaiting an
upgrade.

PostgreSQL shows the `ssl_groups` and `ssl_min_protocol_version` settings in
`pg_settings` only to superusers and to roles with the `pg_read_all_settings`
privilege; the `pg_monitor` role includes that privilege. When the monitoring
role cannot read a setting, the corresponding rule stays quiet rather than
guessing at the value. Grant `pg_monitor` or `pg_read_all_settings` to the
monitoring role so that the rules can evaluate those settings.

The rules read each server's newest `pg_settings` snapshot; the
`pg_settings` probe stores a new snapshot only when a setting changes. The
metrics are configuration flags, so the rules use thresholds only and the
alerter builds no baselines or anomaly scores for them.

An installation that must keep supporting TLS 1.2 clients can disable
`tls_min_protocol_below_1_3`, either globally or for individual servers; see
[Enabling and Disabling Rules](#enabling-and-disabling-rules).

## Session Encryption Rules

The connections category also includes two built-in rules that report what
each server's sessions have actually negotiated, rather than what the server
configuration allows. The configuration rules and the session rules are
separate, so a server can raise either kind of alert without the other. Both
session rules use info severity, the `>` operator with a threshold of 0, the
`sessions` unit, and no extension requirement; both are enabled by default.

The following table shows the built-in session encryption rules and the
sessions that each metric counts:

| Rule | Metric | Sessions counted |
|------|--------|------------------|
| `tls_sessions_below_1_3` | `pg_stat_connection_security.tls_below_13_count` | Sessions, WAL senders included, whose `pg_stat_ssl.version` is `SSLv2`, `SSLv3`, `TLSv1`, `TLSv1.1`, or `TLSv1.2` |
| `unencrypted_network_sessions` | `pg_stat_connection_security.unencrypted_network_count` | Client backends and WAL senders from a non-loopback network address that use neither SSL nor GSSAPI encryption |

The `tls_sessions_below_1_3` rule reports sessions that certainly use a
classical key exchange, because the hybrid post-quantum groups exist only in
TLS 1.3. The rule lists the protocol versions explicitly, so a session that
negotiates a later version than TLS 1.3 is not counted. Common causes include
a client built against an OpenSSL or libpq release too old to offer TLS 1.3,
and a client configured to use TLS 1.2 at most. Upgrade the client, or raise
`ssl_min_protocol_version` to `TLSv1.3` on the server so that older clients
cannot connect at all; the `tls_min_protocol_below_1_3` configuration rule
reports a server that still allows older versions.

PostgreSQL does not report the key-exchange group that a session negotiated;
`pg_stat_ssl` shows only the protocol version, cipher, and key size. The
alerter therefore cannot confirm from the server that a TLS 1.3 session uses
a hybrid post-quantum key exchange, and neither rule counts TLS 1.3 sessions.
A client that negotiates TLS 1.3 but has no ML-KEM support, such as one built
against OpenSSL earlier than 3.5, or one on Enterprise Linux 9 without the
post-quantum crypto subpolicy, still uses a classical key exchange; neither
rule can detect such a session.

The `unencrypted_network_sessions` rule counts a session only when the
session's `pg_stat_activity` row confirms a client backend or WAL sender with
a client address. The rule excludes the following sessions:

- sessions over a Unix-domain socket, which have no client address.
- sessions from a loopback address in `127.0.0.0/8`, `::1`, or
  `127.0.0.0/8` mapped into IPv6.
- background processes, which `pg_stat_ssl` lists without encryption.
- sessions with no matching `pg_stat_activity` row, which the alerter cannot
  confirm as network clients.

Both rules read a snapshot that the `pg_stat_connection_security` probe
collected within the last 15 minutes; the probe runs every 300 seconds by
default. The probe records each session by process ID only, so the alerter
matches each session to a `pg_stat_activity` row with the same process ID to
identify the user, client address, and application. The alerter uses only a
row that the `pg_stat_activity` probe collected at or after the snapshot, for
a backend that had already started when the snapshot was taken; an earlier
row could describe a backend that exited before another reused its process
ID. Each rule therefore reads the newest snapshot that a later
`pg_stat_activity` sample follows, so a new snapshot takes effect at the next
`pg_stat_activity` sample, within 60 seconds by default. Each rule raises at
most one alert per monitored server, and the alert's object name lists up to
five distinct sessions in sorted order, followed by `, +N more` when there
are more.

Each session appears in the object name in the form `user@address (app)`,
with the following variations:

- a WAL sender carries the prefix `replication`.
- a session under the `tls_sessions_below_1_3` rule carries a suffix that
  names the protocol version, such as `via TLSv1.2`.
- a session with no matching `pg_stat_activity` row appears as `pid N`.
- a session with no application name omits the parenthesised application.

For example, the `tls_sessions_below_1_3` rule might report the following
object name for a server with three TLS 1.2 sessions:

```text
app_user@192.0.2.10 (psql) via TLSv1.2, pid 4242 via TLSv1.2, replication replicator@192.0.2.20 (walreceiver) via TLSv1.2
```

The alerter refreshes the object name on each evaluation whilst the alert
stays open, so the list follows sessions as they connect and disconnect. The
alert clears through the normal threshold path once the count returns to 0.
If either probe stops collecting, the server drops out of the rule's results
and the alert stays open; the `metric_staleness` rule reports the stopped
probe.
The metrics are session counts for threshold rules, so the alerter builds no
baselines or anomaly scores for them.

The `pg_stat_activity` probe excludes its own session, but the
`pg_stat_connection_security` probe does not. If the collector connects to a
monitored server over TLS 1.2, the `tls_sessions_below_1_3` rule therefore
counts the collector's sessions, and may name a session by process ID alone,
as in `pid 4242 via TLSv1.2`.

If the collector connects to a monitored server without encryption, the
`unencrypted_network_sessions` rule counts only some of the collector's
sessions. The collector's pooled session that ran the `pg_stat_activity`
probe has no matching row, so the rule cannot confirm it as a network client;
the other pooled sessions are matched and counted. When the collector is the
only unencrypted client, the alert can therefore raise and clear depending on
which pooled session ran which probe. Set `sslmode=require` or stronger on
each monitored connection so that the collector's own sessions are encrypted.

Both rules depend on the monitoring role holding `pg_read_all_stats`, which
the `pg_monitor` role includes. Without it, `pg_stat_ssl` omits other users'
sessions entirely rather than masking them, so both rules read 0 however the
server's other sessions are encrypted. A value of 0 is evidence of a clean
server only when the monitoring role holds the privilege; see
[Preparing Monitored Servers](../monitored-database-privileges.md).

## Replication Rules

The replication category includes built-in rules that monitor Spock exception
activity, Spock conflict auto-resolutions, and replication-slot WAL retention.
The Spock rules require the `spock` extension on the monitored database; the
slot retention rules apply to every PostgreSQL deployment.

The Spock recent-count rules read from the `spock_exception_log` and
`spock_resolutions` probe tables, both of which capture a rolling 15-minute
window. The alerter clears each Spock alert automatically as the corresponding
rows age out of the window and the recent count returns below the threshold.

The following bullets describe the built-in replication rules added for Spock
and slot retention monitoring:

- `spock_recent_exceptions_present` fires at warning severity when
  `spock_exception_log.recent_count` is greater than or equal to 1; the rule
  requires the `spock` extension.
- `spock_recent_exceptions_high` fires at critical severity when
  `spock_exception_log.recent_count` is greater than or equal to 10; the rule
  requires the `spock` extension.
- `spock_recent_resolutions_present` fires at warning severity when
  `spock_resolutions.recent_count` is greater than or equal to 1; the rule
  requires the `spock` extension.
- `spock_recent_resolutions_high` fires at critical severity when
  `spock_resolutions.recent_count` is greater than or equal to 25; the rule
  requires the `spock` extension.
- `replication_slot_retention_warn` fires at warning severity when
  `pg_replication_slots.max_retained_bytes` is greater than or equal to
  1073741824 (1 GiB); the rule has no extension requirement.
- `replication_slot_retention_high` fires at critical severity when
  `pg_replication_slots.max_retained_bytes` is greater than or equal to
  10737418240 (10 GiB); the rule has no extension requirement.

The slot retention rules evaluate the maximum retained WAL across all
replication slots on a server; the alerter fires a rule when any single slot's
retained WAL reaches the threshold. Both rules read only samples collected in
the last 15 minutes, so neither rule fires on stale data after a collector
stops.

## Availability Rules

The availability category includes two built-in rules that report on the
collection itself rather than on the state of a monitored database. Neither
rule requires an extension, and both rules are enabled by default at warning
severity.

The following table shows the built-in availability rules and their default
conditions:

| Rule | Metric | Condition |
|------|--------|-----------|
| `metric_staleness` | `probe_staleness_ratio` | Greater than 3 |
| `probe_unavailable` | `probe_available` | Less than 1 |

The `metric_staleness` rule reports a probe that is still collecting but whose
newest sample is more than three collection intervals old. The alerter reads
whether the probe is enabled, and its collection interval, from the server's
own probe setting where one exists, and from Probe Defaults otherwise; this
matches the setting the collector runs the probe with, so a probe disabled on
one server raises no staleness alert there.

The `probe_unavailable` rule reports the transition from collecting to
unavailable. The collector records a probe as unavailable on the first probe
run after the extension the probe reads, the privilege the probe needs, or the
connection itself goes away. The metric is the availability flag; the alerter
reports 0 while the probe is unavailable and 1 while the probe collects, so the
default condition of less than 1 holds for as long as collection stays stopped.

The rule fires only for a probe that has collected at least once. A probe whose
extension was never installed has never collected, so the rule never fires for
that probe and no permanent alert is pinned to it. A probe whose extension is
installed but has nothing to report, such as a Spock probe on a cluster with no
recent apply exceptions or conflict resolutions, remains available, so the rule
does not fire for a quiet cluster.

The alerter clears a `probe_unavailable` alert when the probe collects again.
The alerter also clears the alert when an operator retires the probe, whether
by disabling the probe, by no longer monitoring the connection, or by removing
the availability row, because each of those actions is a deliberate change
rather than a fault. A held `metric_staleness` alert and a `probe_unavailable`
alert can be active on the same probe at the same time; the first records that
the data went stale, the second records why, and each alert clears on its own
terms.

Per-connection threshold overrides, blackout windows, and the alert cooldown
apply to `probe_unavailable` exactly as they apply to `metric_staleness`.
