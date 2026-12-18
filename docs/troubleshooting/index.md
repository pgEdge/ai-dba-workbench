# Troubleshooting

This section holds troubleshooting guidance for operating and recovering the
pgEdge AI DBA Workbench and the monitored PostgreSQL estates it manages. The
topics here help you diagnose problems, understand their causes, and restore
normal operation.

## About This Section

The Troubleshooting section grows over time as new guidance becomes available.
Each topic page addresses a specific problem or recovery scenario in detail.

The following topic pages are available:

- [Servers Show Offline or Stale Status](stale-server-status.md) explains how
  to clear a transient offline glitch and how to recover a collector that has
  stopped gathering metrics.
- [Collector Cannot Find Its Configuration File](config-file-not-found.md)
  explains how to resolve a `specified config file not found` error.
- [Collector Cannot Parse Its Configuration File](config-parse-error.md)
  explains how to resolve a `failed to parse YAML config` error.
- [PostgreSQL Refuses Collector Connections](too-many-connections.md) explains
  how to resolve a `Too many connections` error.
- [Collector Connections Time Out](connection-timeout.md) explains how to
  resolve a `Connection timeout` error.
- [Connection Shows Unable to Connect](unable-to-connect.md) explains how
  to find the cause behind an `unable to connect to the database server`
  message.
- [ColdFront Metrics Storage Errors](coldfront-errors.md) explains how to
  resolve the startup and object storage errors of a collector that stores
  metrics in pgEdge ColdFront.

Check back as the documentation expands; new pages cover additional operational
issues and recovery procedures.

## Getting Help from Ask Ellie

Click the Ask Ellie chat button in the bottom-right corner of the workbench to
get AI-powered help diagnosing and solving problems. The assistant queries your
databases, analyzes metrics, and searches the pgEdge knowledge base on your
behalf. Ask Ellie appears only when a valid LLM provider is configured; see
[Enable AI Mode](../user-guide/ai/enabling_ai.md) to set one up. For full
details, see [Ask Ellie](../user-guide/ai/ask-ellie.md).
