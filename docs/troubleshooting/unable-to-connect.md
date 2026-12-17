# Connection Shows Unable to Connect

The web client, the cluster topology, the `list_connections` MCP tool and
connection alerts show the message `unable to connect to the database server`
whenever the collector cannot connect to a monitored server, whatever the
cause. The message deliberately omits the address, the port and the reason,
such as a refused connection, a timeout, a TLS failure or a failed password,
so that a user who can save a connection cannot use the message to discover
which hosts and ports the collector can reach. For the same reason, the
collector records a failed connection no sooner than sixteen seconds after
the probe started, however quickly the attempt failed.

Use the following checks to find the cause:

- Search the collector log for `Error getting connection to`, which records
  the connection name and the full error.
- Check the host, port, credentials and SSL settings of the connection
  against the error in the log.
- Check whether the host name resolves to more than one address; the
  collector connects to the first address only, so set the connection's
  `hostaddr` when the server listens on another of them.
- Check how long the host name takes to resolve; the collector abandons a
  lookup after five seconds, so set the connection's `hostaddr` when the
  name's DNS server answers more slowly.

When the server itself cannot connect to a monitored server, an MCP tool or
resource reports `Failed to establish database connection` and the API
reports a similar fixed message; the server log records the cause.
