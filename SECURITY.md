# Security Policy

## Reporting a Vulnerability

Please report security vulnerabilities to
[**security@pgedge.com**](mailto:security@pgedge.com), which reaches the
pgEdge security team.

Please do not open a public issue for a suspected vulnerability.

Tell us the product and version, what the impact is, and how to reproduce
it. You do not need to sign anything or hold a pgEdge contract to report to
us.

We acknowledge reports within five business days, tell you the outcome of
our assessment, and tell you before we publish anything.

## Read-Only Checks Are Not a Security Boundary

Please read this before reporting a way to write to a monitored database
through a read-only path. The Workbench server applies read-only checks to
the SQL that a user with `read` access on a connection runs, and to the SQL
that its MCP query tools, such as `query_database`, run for any caller. The
checks run each statement in a read-only transaction, and refuse statements
and side-effecting function calls that the server recognises in the
statement text. They are guardrails against accidental writes and obvious
misuse by the AI assistant or a read-only user, not a security boundary.
A check of the statement text cannot see SQL that the database builds at
runtime, such as a user-defined function that uses PL/pgSQL `EXECUTE`, so
we expect more ways round the checks to exist.

The security boundary is the monitored database itself: a role that holds
only the privileges it needs, as described in
[Restricting What the Monitoring Role Can Do](docs/admin-guide/monitored-database-privileges.md#restricting-what-the-monitoring-role-can-do).
Such a role holds no write or DDL privileges, cannot execute functions such
as those of `dblink` that act outside the current transaction, and is
neither a superuser nor the owner of the objects it reads. An RBAC `read`
grant on a connection limits what the Workbench will attempt on a user's
behalf, not what the database role can do.

We assess reports about the read-only checks as follows:

- A way round the read-only checks is welcome as a report. We fix it as an
  ordinary bug in a normal release and treat the fix as hardening, so it
  does not receive a security advisory. The exception is a way round a fix
  that was itself published with an advisory, which may receive one too.
- A way round correctly configured database privileges is a vulnerability,
  and we handle it under this policy.

## Supported Versions

Security fixes are provided for the latest release of each product. Where a
product has its own published support lifecycle, that lifecycle governs.

## Scope and Safe Harbour

What is in scope, our safe harbour terms, and how we handle coordinated
disclosure and CVE identifiers are all set out in the pgEdge Vulnerability
Disclosure Statement:

[**https://docs.pgedge.com/security**](https://docs.pgedge.com/security)

You may test this software freely in an environment you control. Testing
pgEdge Cloud requires prior written authorisation — see the statement.

## Published Advisories

Advisories are published under the Security tab of the repository for the
affected product.
