# Configuring Email Channels

Email channels deliver alert notifications through SMTP to a list of configured
recipients.
[Managing Notification Channels](index.md) describes the operations that every
channel type shares, such as creating, testing, and enabling a channel.

## Creating an Email Channel

Use the following steps to create an email channel in the Workbench:

1. Open the `Administration` console, and select `Email Channels` in the
   `NOTIFICATIONS` section of the navigation pane.
2. Select `Add Channel` to open the `Create email channel` dialog.
3. On the `SETTINGS` tab, enter a name for the channel and the SMTP connection
   details that [Email Channel Settings](#email-channel-settings) describes.

    ![The SETTINGS tab of the Create email channel dialog](../../images/admin_email_channel_settings.png)

4. On the `RECIPIENTS` tab, enter each recipient's email address and display
   name, and select `Add` for each recipient.

    ![The RECIPIENTS tab of the Create email channel dialog](../../images/admin_email_channel_recipients.png)

5. Select `Create` to save the channel.

To change a channel later, select the edit icon in the channel's row on the
`Email Channels` page; the edit dialog has the same tabs.

## Email Channel Settings

The following table describes the settings on the `SETTINGS` tab:

| Setting | Required | Default | Description |
|---------|----------|---------|-------------|
| Name | Yes | - | A descriptive name for the channel. |
| Description | No | - | An optional description. |
| SMTP Host | Yes | - | The SMTP server hostname or IP address; an IPv6 address works with or without square brackets. |
| SMTP Port | No | 587 | The SMTP server port number. |
| SMTP Username | No | - | The username for SMTP authentication. |
| SMTP Password | No | - | The password for SMTP authentication. |
| From Address | Yes | - | The sender email address. |
| From Name | No | - | The sender display name. |
| Use TLS | No | On | Requires TLS encryption for the connection; see [Use TLS and STARTTLS](#use-tls-and-starttls). |
| Enabled | No | On | Toggles the channel on or off. |
| Estate Default | No | Off | Makes the channel active for every server that has no override; see [Estate Defaults](index.md#estate-defaults). |

## Use TLS and STARTTLS

The `Use TLS` setting decides whether a message may be sent without
encryption. The alerter and the test send apply the same rules:

- With `Use TLS` on and port 465, the connection uses implicit TLS.
- With `Use TLS` on and any other port, the SMTP server must offer
  STARTTLS; the delivery fails if the server does not offer STARTTLS or
  the upgrade fails, rather than sending the message unencrypted. This
  applies to a relay on a loopback address too.
- With `Use TLS` off, the connection is upgraded with STARTTLS when the
  server offers it; otherwise the message is sent unencrypted, and any
  credentials follow the rules in
  [Protecting SMTP Credentials](#protecting-smtp-credentials).

Every TLS connection verifies the mail server's certificate against the
SMTP host name, with or without `Use TLS`.

!!! note "Check email channels before upgrading"

    Releases after 2.0.0-beta1 enforce these rules. A channel with
    `Use TLS` on that points at a server on port 25 or 587 without
    STARTTLS delivered mail in plaintext before the upgrade, and fails
    afterwards, recording `SMTP server does not offer STARTTLS, and
    the channel requires TLS` in the alert's notification history; the
    failure is intended behaviour, not an alerter fault. Enable
    STARTTLS on the server, or, for a local relay on a
    loopback address that cannot offer it, turn `Use TLS` off; the
    relay's credentials are then still sent only to the loopback
    address.

## Protecting SMTP Credentials

When a channel has an SMTP username and password, the Workbench sends them
with the SMTP `PLAIN` mechanism only over an encrypted connection: implicit
TLS when the port is 465 and `Use TLS` is on, or a connection that the
Workbench upgrades with STARTTLS because the server advertises it. Both forms
accept TLS 1.2 or later for compatibility with mail servers, and negotiate
TLS 1.3 when the mail server supports it.

If the connection is not encrypted, which is only possible with `Use TLS`
off, the Workbench sends the credentials only when the address it actually
connected to is a loopback address (`127.0.0.0/8` or `::1`), so that they
cannot leave the host; a local mail relay with `Use TLS` off therefore still
works without TLS. The decision rests on the connected address rather
than the host name, so a host named `localhost` that resolves to any other
address is treated like a remote server. In every other case the delivery or
test send fails before the credentials are sent. A failed delivery records an
`SMTP authentication failed` error in the alert's
[notification history](index.md#retrying-failed-deliveries); a failed test
send reports only `Failed to send test email`, and the server log records
the `SMTP authentication failed` reason. A loopback SMTP server is only
reachable when the alerter's
[delivery address checks](../../configuration/alerter/configuration_file.md#delivery-address-checks)
permit it for deliveries, and the server's
[connection security properties](../../configuration/server/configuration_file.md#connection-security-properties)
permit it for test sends.

## Managing Recipients

Each recipient on the `RECIPIENTS` tab has an email address, a display name,
and an enabled toggle. You can add recipients when you create the channel or
later through the edit dialog.
