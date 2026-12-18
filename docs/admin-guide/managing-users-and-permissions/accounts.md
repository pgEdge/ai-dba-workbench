# Managing Accounts

The Workbench and MCP server support built-in authentication via two methods:

- User accounts provide interactive password authentication for users. When a
  user authenticates successfully, the server assigns a *session token*. The
  token allows the user to remain connected until the session ends.
- Service accounts allow automated, programmatic access to the API via direct
  HTTP/HTTPS connections with authentication managed by an *API token*. A
  service account cannot log in with a password. A service account can be a
  superuser or a member of a group with role-based access privileges managed
  like a login user, but must use an API token for authentication. The server
  rejects password-based authentication for service accounts.

An account may instead be owned by an OpenID Connect identity provider,
in which case the provider authenticates the person and the Workbench
issues the session. A federated account appears in the account listing
and is administered in the same way as a local one, but it cannot be
given a working password, because password authentication is refused for
any account the provider owns. See
[Configuring Single Sign-On](../../configuration/server/single_sign_on.md) for the configuration and
[Managing Single Sign-On](sso.md) for its operational limits.

Authentication data is stored in a SQLite database (`auth.db`) within the
`data` directory. By default, the database resides at `./data/auth.db`
relative to the server binary.

The following table describes the database tables used to store account,
permission, and authentication details:

| Table | Description |
|-------|-------------|
| `users` | Stores usernames, bcrypt password hashes, service account flags, and superuser status. |
| `tokens` | Stores API token hashes, expiry dates, and owner references for all token types. |
| `groups` | Stores named groups for organizing users and assigning permissions. |
| `group_members` | Tracks user and nested group memberships within each group. |
| `token_scope` | Restricts tokens to specific connections, MCP privileges, and admin permissions. |

## Adding a User or Service Account

A *User account* authenticates with a username and password to receive a
24-hour session token. A *Service account* provides programmatic access
authenticated via an API token; it is intended for use by computer programs
and client applications.

You can add either account type with the Workbench's graphical interface, or
at the command line.

To use the Workbench GUI to add an account, authenticate with the Workbench
console as an administrative user, and select the `Settings` icon in the
upper-right corner of the Workbench console. Select Users from the left
navigation pane, and then select the `+ Create User` icon in the upper-right
corner of the `Users` page.

![Adding a user account](../../images/create_user.png)

Use the fields on the `Create user` dialog to define the user; provide:

- the login name for the account in the `Username` field.
- the password associated with the user in the `Password` field.
- the name that will be displayed for the user in the `Display Name` field.
- the email account associated with the user in the `Email` field.
- any notes relevant to the user account in the `Notes` field.

Toggles at the bottom of the dialog allow you to:

- indicate that the account is intended for *programmatic access only* by
  setting the `Service Account` toggle to `on`.
- `Enable` or `Disable` the account; when disabled, the user cannot log in.
- create a `Superuser` account; setting the `Superuser` toggle to `on`
  conveys privileges to add managed servers or users.

You can also use the command line to add a user. In the following example,
the `-add-user` flag starts interactive mode, prompting you for user details:

```bash
./bin/ai-dba-server -add-user
```

When prompted, provide the following:

- Username (required)
- Password (hidden input, with confirmation)
- User Email (optional)
- Annotation or note (optional)

Similarly, the `-add-service-account` flag creates a new service account in
interactive mode:

```bash
./bin/ai-dba-server -add-service-account
```

When prompted, provide the following:

- Username (required)
- Full account name (optional)
- Email address for the account (optional)
- Annotation or note (optional)

You can also provide required fields when you use the `-add-user` flag to
create a user in non-interactive mode. In the following example, the
`-add-user` command supplies the username, password, and a note in key/value
pairs:

```bash
./bin/ai-dba-server -add-user \
  -username alice \
  -password "SecurePassword123!" \
  -user-note "Alice Smith - Developer"
```

You can also create a service account in non-interactive mode; provide the
required fields and values with the `-add-service-account` flag. In the
following example, the `-add-service-account` command supplies the username,
full name, email, and a note in key/value pairs:

```bash
./bin/ai-dba-server -add-service-account \
  -username inventory-svc \
  -full-name "Inventory Service" \
  -email "inventory@example.com" \
  -user-note "Inventory management service account"
```

### Reviewing a List of Accounts

The Workbench console and command line both provide ways to review existing
user and service accounts.

You can review a list of user and service accounts in either the Workbench
console or at the command line. To review the list in the console, navigate to
the `Users` page in the `Administration` console:

![Viewing the Users list](../../images/list_users.png)

Use the arrow to the left of a Username to review detailed information about
the privileges assigned to the user:

![Viewing a user's effective permissions](../../images/user_privs.png)

You can also use the `-list-users` command to display a list of user accounts
on the command line:

```bash
./bin/ai-dba-server -list-users
```

The user list includes all currently defined user and service accounts:

```console
./bin/ai-dba-server -list-users
Auth store: /var/lib/ai-workbench/data/auth.db

Users:
=================================================================================================================
Username             Created           Last Login        Status               Notes                Authentication
-----------------------------------------------------------------------------------------------------------------
admin                2026-06-09 11:59  2026-06-10 12:27  Enabled                                   Local
alice                2026-06-10 13:24  Never             Enabled              Developer            Local
bob                  2026-06-10 13:31  Never             DISABLED             Developer            Local
carol                2026-06-10 13:32  Never             Enabled              Management           Local
dan                  2026-06-10 13:37  Never             Enabled              Sales                Local
inventory            2026-06-10 13:31  Never             Enabled              Software             Local
=================================================================================================================
```

The `Authentication` column reads `Local` for an account that holds a
Workbench password, and the identity provider's issuer for an account that
signs in through single sign-on; see
[Managing Single Sign-On](sso.md) for how federated accounts are identified in each
administrative interface.

### Modifying an Account

The Workbench console and command line both support modifying account
properties.

To update the details associated with an account in the console, navigate to
the `Users` page and select the edit icon (the pencil) at the far-right of the
account listing you wish to modify. The `Edit user` dialog opens, allowing
you to modify:

- the `Password` associated with the account.
- the `Display Name`.
- the `Email` associated with the account.
- the `Notes` associated with the account.
- if the account is `Enabled`.
- if the account has `Superuser` privileges.

![Editing user details](../../images/edit_account.png)

The `Type` column marks a federated account with a `Federated` label and the
provider's issuer, and the account's `Edit user` dialog offers no password
field; the dialog explains instead that the account signs in through the
provider and that the provider reconciles its group membership and
superuser flag at every sign-in.

You can also modify these properties at the command line. In the following
example, the `-update-user` command starts an interactive session that
modifies an existing user account:

```bash
# Interactive update
./bin/ai-dba-server -update-user -username alice
```

To update an account programmatically, invoke the `-update-user` command with
keywords and the new information on the command line; for example:

```bash
# Update password from command line (less secure)
./bin/ai-dba-server -update-user \
  -username alice \
  -password "NewPassword456!"

# Update annotation only
./bin/ai-dba-server -update-user \
  -username alice \
  -user-note "Alice Smith - Senior Developer"
```

Similarly, use the `-disable-user` and `-enable-user` commands to control
whether an account is enabled or disabled:

```bash
# Disable a user account (prevents login)
./bin/ai-dba-server -disable-user -username charlie

# Re-enable a user account (also resets failed attempts)
./bin/ai-dba-server -enable-user -username charlie
```

The server keeps at least one enabled superuser, apart from the two cases
below, so that someone can still administer the server through the API and the
Workbench console. The server refuses any change that would leave no enabled
superuser, whether the change updates, disables, removes superuser status from
or deletes the account. The API answers such a request with `409 Conflict`, and
the `-disable-user`, `-unset-superuser` and `-delete-user` commands fail with
the same error at the command line. A service account that is an enabled
superuser counts towards the total, because the service account's tokens can
still administer the server. Re-enabling a disabled superuser is always
allowed; to demote or remove the last superuser, first promote or enable
another account.

The server does not apply this rule in two cases, and logs a warning instead
when either leaves no enabled superuser:

- an account lockout after repeated failed sign-ins can disable the last
  enabled superuser, because refusing the lockout would let anyone keep
  guessing that account's password; use `-enable-user` to recover a locked
  superuser account.
- a federated sign-in removes superuser status from an account that the
  identity provider no longer places in the `oidc.superuser_group` group,
  even when the account is the last enabled superuser; see
  [Managing Single Sign-On](sso.md) for how the server synchronises that flag.

### Deleting an Account

You can use the Workbench console or the command line to delete a user or
service account.

To use the Workbench console to delete a user account, navigate to the `Users`
page, and select the `Delete` icon (the garbage can) at the far right of an
account listing. When the popup opens, confirm that you wish to delete the
account by selecting `Delete`:

![Deleting a user](../../images/delete_user.png)

You can also delete a user or service account at the command line. In the
following example, the `-delete-user` flag removes a user account:

```bash
# Delete user (with confirmation prompt)
./bin/ai-dba-server -delete-user -username charlie
```

## Understanding Authentication Flow

Interactive users authenticate with a username and password to obtain a
session token; that session token is used for subsequent requests until the
token expires:

1. A user authenticates with a username and password using the login API.

2. The client receives the session token in the response.

3. The user can use the session token for subsequent requests until the token
   expires.

Machine-to-machine integrations use API tokens instead of session tokens. You
can create an API token for a service account or regular user via the
Administration console or command line. Use the token directly in all requests
as a Bearer token.

In the following example, an API token authenticates a request:

```bash
curl -X POST http://localhost:8080/mcp/v1 \
  -H "Authorization: Bearer <api_token>" \
  -H "Content-Type: application/json" \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/list"}'
```

## Managing Authentication Rate Limiting and Account Lockout

Rate limiting and account lockout behavior are controlled by authentication
settings in the server configuration file
([`/etc/pgedge/ai-dba-server.yaml`](../../configuration/server/index.md)).
When a valid user name is provided for authentication, the server begins to
track failed login attempts and the time period in which those attempts are
made.

The configuration file manages the following authentication options:

```yaml
http:
  auth:
    # Rate limiting settings
    rate_limit_window_minutes: 15
    rate_limit_max_attempts: 10
    # Account lockout settings
    max_failed_attempts_before_lockout: 10  # 0 = disabled
    # API token restrictions
    # Superuser-owned tokens are exempt from this limit
    max_user_token_days: 0  # 0 = unlimited
```

The following properties control lockout behavior:

- `rate_limit_window_minutes` controls the time window in minutes during which
  failed login attempts are counted per IP address; the default is `15`.
- `rate_limit_max_attempts` controls the maximum number of failed login
  attempts allowed from a single IP address within the rate-limit window
  before that IP is blocked; the default is `10`.
- The `max_failed_attempts_before_lockout` setting controls the number of
  failed authentication attempts before locking an account; the default is
  `10`, which applies whenever the key is omitted, and an explicit value of
  `0` disables account lockout; the server treats a negative value as
  unset and applies the default. The server reads this setting once, at
  start-up, so a restart is required to apply a change to the setting; a
  `SIGHUP` reload reports the change and warns that a restart is needed.
- `max_user_token_days` controls the maximum lifetime in days for user-created
  tokens; a value of `0` allows you to use tokens with unlimited lifetime.

A successful login does not clear the failure count for an IP address;
failed attempts expire only when the rate-limit window passes. Behind a
reverse proxy, set `http.trusted_proxies` to the proxy's address, because
otherwise every request arrives from the proxy's address and all clients
share one failure count, so a few mistyped passwords from anyone can block
password login for everyone until the window passes. The server prints a
warning at start-up when password login is enabled and
`http.trusted_proxies` is empty.

You can use the following command to re-enable a locked account and reset the
number of failed login attempts:

```bash
# Re-enable a locked account (also resets failed attempts)
./bin/ai-dba-server -enable-user -username alice
```

The server records every account change in the audit log, naming the
user, token or command-line operator that made it; for details, see
[Managing the Audit Log](../audit-log.md).

## Error Responses

The server returns standard HTTP status codes for authentication failures. A
request without valid credentials receives a plain-text body, and a login
request that a rate limit refuses receives a JSON body. The following table
describes the responses:

| Error Type | Response Body | HTTP Status |
|------------|---------------|-------------|
| Missing credentials | `Missing or invalid authentication credentials` | 401 |
| Invalid, unknown, or expired token | `Invalid or unknown token` | 401 |
| Too many login requests | `{"error": "Too many login requests, please try again later"}` | 429 |
| Too many failed login attempts | `{"error": "Too many failed authentication attempts, please try again later"}` | 429 |

The server does not expose specific error details for security reasons.
