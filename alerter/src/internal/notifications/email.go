/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */
package notifications

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"net/smtp"
	"strconv"
	"strings"

	"github.com/pgedge/ai-workbench/alerter/internal/database"
	"github.com/pgedge/ai-workbench/pkg/crypto"
	"github.com/pgedge/ai-workbench/pkg/hostvalidation"
	"github.com/pgedge/ai-workbench/pkg/smtpauth"
	"github.com/pgedge/ai-workbench/pkg/smtptls"
)

// sanitizeHeader strips carriage-return and newline characters from a
// string to prevent SMTP header injection.
func sanitizeHeader(s string) string {
	return strings.NewReplacer("\r", "", "\n", "").Replace(s)
}

// emailNotifier implements Notifier for SMTP email
type emailNotifier struct {
	serverSecret string
	renderer     TemplateRenderer
	// dial opens the connection to the SMTP server. It is a guarded
	// dialer (see dial_guard.go), so the delivery policy is applied to
	// the address actually connected to.
	dial hostvalidation.DialContextFunc
	// rootCAs verifies the SMTP server's certificate; nil is the system
	// pool. Only tests set it.
	rootCAs *x509.CertPool
}

// NewEmailNotifier creates a new email notifier that refuses SMTP
// servers at internal addresses, the default delivery policy.
func NewEmailNotifier(serverSecret string, renderer TemplateRenderer) Notifier {
	return newEmailNotifierWithDialer(serverSecret, renderer,
		deliveryDialer(deliveryPolicy(false), nil))
}

// newEmailNotifierWithDialer creates an email notifier that connects to
// the SMTP server through dial, which the manager builds from the
// configured delivery policy.
func newEmailNotifierWithDialer(serverSecret string, renderer TemplateRenderer, dial hostvalidation.DialContextFunc) Notifier {
	return &emailNotifier{
		serverSecret: serverSecret,
		renderer:     renderer,
		dial:         dial,
	}
}

// Type implements Notifier.Type
func (n *emailNotifier) Type() database.NotificationChannelType {
	return database.ChannelTypeEmail
}

// Validate implements Notifier.Validate
func (n *emailNotifier) Validate(channel *database.NotificationChannel) error {
	if channel.SMTPHost == nil || bareSMTPHost(*channel.SMTPHost) == "" {
		return fmt.Errorf("email channel requires SMTP host")
	}
	if channel.FromAddress == nil || *channel.FromAddress == "" {
		return fmt.Errorf("email channel requires from address")
	}
	return nil
}

// Send implements Notifier.Send
// The channel should have Recipients populated (fetched separately from email_recipients table)
func (n *emailNotifier) Send(ctx context.Context, channel *database.NotificationChannel, payload *database.NotificationPayload) error {
	if err := n.Validate(channel); err != nil {
		return err
	}

	// Check for recipients
	if len(channel.Recipients) == 0 {
		return fmt.Errorf("email channel has no recipients")
	}

	// Collect enabled recipient addresses
	var toAddresses []string
	for _, r := range channel.Recipients {
		if r.Enabled {
			toAddresses = append(toAddresses, r.EmailAddress)
		}
	}
	if len(toAddresses) == 0 {
		return fmt.Errorf("email channel has no enabled recipients")
	}

	// Select template based on notification type
	var template, defaultTemplate string
	switch payload.NotificationType {
	case string(database.NotificationTypeAlertFire):
		template = deref(channel.TemplateAlertFire)
		defaultTemplate = DefaultEmailAlertFireTemplate
	case string(database.NotificationTypeAlertClear):
		template = deref(channel.TemplateAlertClear)
		defaultTemplate = DefaultEmailAlertClearTemplate
	case string(database.NotificationTypeReminder):
		template = deref(channel.TemplateReminder)
		defaultTemplate = DefaultEmailReminderTemplate
	default:
		return fmt.Errorf("unknown notification type: %s", payload.NotificationType)
	}

	// Render template (HTML body)
	body, err := n.renderer.Render(template, payload, defaultTemplate)
	if err != nil {
		return fmt.Errorf("failed to render email template: %w", err)
	}

	// Build email subject based on notification type
	var subject string
	switch payload.NotificationType {
	case string(database.NotificationTypeAlertFire):
		subject = fmt.Sprintf("[%s] Alert: %s", strings.ToUpper(payload.Severity), payload.AlertTitle)
	case string(database.NotificationTypeAlertClear):
		subject = fmt.Sprintf("[RESOLVED] %s", payload.AlertTitle)
	case string(database.NotificationTypeReminder):
		subject = fmt.Sprintf("[REMINDER #%d] %s", payload.ReminderCount, payload.AlertTitle)
	}

	// Build SMTP connection parameters
	smtpHost := bareSMTPHost(*channel.SMTPHost)
	smtpPort := channel.SMTPPort
	if smtpPort == 0 {
		smtpPort = 587
	}
	// JoinHostPort brackets an IPv6 literal, which the dialer needs to
	// split the address again. smtpHost is bare, so a host saved as
	// "[2001:db8::25]" is not bracketed twice.
	addr := net.JoinHostPort(smtpHost, strconv.Itoa(smtpPort))

	// Decrypt password if present. If decryption fails, the value is
	// assumed to be stored in plaintext and is used as-is.
	var smtpPassword string
	if channel.SMTPPassword != nil && *channel.SMTPPassword != "" {
		decrypted, err := crypto.DecryptPassword(*channel.SMTPPassword, n.serverSecret)
		if err == nil {
			smtpPassword = decrypted
		} else {
			smtpPassword = *channel.SMTPPassword
		}
	}

	// Set up authentication if credentials are provided. The PLAIN
	// auth is built on the connection the dialer returns, because
	// whether the credentials may go without TLS depends on the address
	// actually connected to, not on the host name (issue #843).
	var newAuth smtpAuthFunc
	if channel.SMTPUsername != nil && *channel.SMTPUsername != "" && smtpPassword != "" {
		username := *channel.SMTPUsername
		newAuth = func(conn net.Conn) smtp.Auth {
			return smtpauth.PlainAuth("", username, smtpPassword, smtpHost, conn)
		}
	}

	// Build from address with optional display name
	from := *channel.FromAddress
	fromHeader := from
	if channel.FromName != nil && *channel.FromName != "" {
		fromHeader = fmt.Sprintf("%s <%s>", *channel.FromName, from)
	}

	// Send email
	return n.sendEmail(ctx, addr, newAuth, from, fromHeader, toAddresses, subject, body, channel.SMTPUseTLS, smtpPort, smtpHost)
}

// smtpAuthFunc builds the SMTP authentication for a connection the
// notifier has opened; a nil smtpAuthFunc means no authentication.
type smtpAuthFunc func(conn net.Conn) smtp.Auth

// sendEmail sends an HTML email via SMTP
func (n *emailNotifier) sendEmail(
	ctx context.Context,
	addr string,
	newAuth smtpAuthFunc,
	from string,
	fromHeader string,
	to []string,
	subject string,
	htmlBody string,
	useTLS bool,
	smtpPort int,
	smtpHost string,
) error {
	// Build message with headers (sanitize to prevent header injection)
	var msg strings.Builder
	fmt.Fprintf(&msg, "From: %s\r\n", sanitizeHeader(fromHeader))
	sanitizedTo := make([]string, len(to))
	for i, addr := range to {
		sanitizedTo[i] = sanitizeHeader(addr)
	}
	fmt.Fprintf(&msg, "To: %s\r\n", strings.Join(sanitizedTo, ", "))
	fmt.Fprintf(&msg, "Subject: %s\r\n", sanitizeHeader(subject))
	msg.WriteString("MIME-Version: 1.0\r\n")
	msg.WriteString("Content-Type: text/html; charset=\"UTF-8\"\r\n")
	msg.WriteString("\r\n")
	msg.WriteString(htmlBody)

	msgBytes := []byte(msg.String())

	// With TLS on, port 465 uses implicit TLS (SMTPS) and every other
	// port must upgrade with STARTTLS. With TLS off, the connection is
	// upgraded with STARTTLS only if the server offers it.
	if useTLS && smtpPort == 465 {
		return n.sendWithTLS(ctx, addr, newAuth, from, to, msgBytes, smtpHost)
	}
	return n.sendWithStartTLS(ctx, addr, newAuth, from, to, msgBytes, smtpHost, useTLS)
}

// dialSMTP connects to addr through the guarded dialer and ties the
// connection to ctx: its read and write deadline is ctx's deadline, and
// it is closed as soon as ctx is done, so a server that stops answering
// part-way through the exchange fails the send instead of blocking the
// worker. net/smtp has no context support of its own. The caller must
// call the returned release function when it has finished with the
// connection. The server's test send (dialSMTP in
// server/src/internal/api/email_test_sender.go) does the same.
func (n *emailNotifier) dialSMTP(ctx context.Context, addr string) (net.Conn, func(), error) {
	conn, err := n.dial(ctx, "tcp", addr)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to connect to SMTP server: %w", err)
	}
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			_ = conn.Close() //nolint:errcheck // already failing
			return nil, nil, fmt.Errorf("failed to connect to SMTP server: %w", err)
		}
	}
	stop := context.AfterFunc(ctx, func() {
		_ = conn.Close() //nolint:errcheck // unblocks a stalled read or write
	})
	return conn, func() { stop() }, nil
}

// sendWithTLS sends email using implicit TLS (port 465)
func (n *emailNotifier) sendWithTLS(
	ctx context.Context,
	addr string,
	newAuth smtpAuthFunc,
	from string,
	to []string,
	msg []byte,
	smtpHost string,
) error {
	// Create TLS config
	tlsConfig := &tls.Config{
		ServerName: smtpHost,
		// The TLS 1.2 floor is deliberate, for compatibility with mail
		// servers. Go negotiates TLS 1.3 when the server supports it, and
		// offers X25519MLKEM768 by default, but the server may still pick
		// a classical group.
		MinVersion: tls.VersionTLS12,
		RootCAs:    n.rootCAs,
	}

	// Connect through the guarded dialer, then wrap with TLS
	rawConn, release, err := n.dialSMTP(ctx, addr)
	if err != nil {
		return err
	}
	defer release()
	conn := tls.Client(rawConn, tlsConfig)
	defer conn.Close()
	if err := conn.HandshakeContext(ctx); err != nil {
		return fmt.Errorf("TLS handshake failed: %w", err)
	}

	// Create SMTP client
	client, err := smtp.NewClient(conn, smtpHost)
	if err != nil {
		return fmt.Errorf("failed to create SMTP client: %w", err)
	}
	defer client.Close()

	if err := authenticate(client, newAuth, rawConn); err != nil {
		return err
	}

	// Send the email
	return n.sendViaSMTPClient(client, from, to, msg)
}

// sendWithStartTLS sends email over a connection that is upgraded with
// STARTTLS (typically port 587 or 25). When requireTLS is true, a
// server that does not offer STARTTLS fails the send instead of
// receiving the message unencrypted.
func (n *emailNotifier) sendWithStartTLS(
	ctx context.Context,
	addr string,
	newAuth smtpAuthFunc,
	from string,
	to []string,
	msg []byte,
	smtpHost string,
	requireTLS bool,
) error {
	// Connect to the SMTP server through the guarded dialer
	rawConn, release, err := n.dialSMTP(ctx, addr)
	if err != nil {
		return err
	}
	defer release()
	client, err := smtp.NewClient(rawConn, smtpHost)
	if err != nil {
		rawConn.Close()
		return fmt.Errorf("failed to create SMTP client: %w", err)
	}
	defer client.Close()

	// Say hello
	if err := client.Hello("localhost"); err != nil {
		return fmt.Errorf("SMTP HELLO failed: %w", err)
	}

	tlsConfig := &tls.Config{
		ServerName: smtpHost,
		// The TLS 1.2 floor is deliberate, for compatibility with mail
		// servers. Go negotiates TLS 1.3 when the server supports it, and
		// offers X25519MLKEM768 by default, but the server may still pick
		// a classical group.
		MinVersion: tls.VersionTLS12,
		RootCAs:    n.rootCAs,
	}
	if err := smtptls.StartTLS(client, tlsConfig, requireTLS); err != nil {
		return err
	}

	// Authenticate if credentials provided. Without STARTTLS (only
	// possible with TLS off) the session is still plaintext, and
	// smtpauth.PlainAuth refuses to send the credentials unless rawConn
	// is to a loopback address.
	if err := authenticate(client, newAuth, rawConn); err != nil {
		return err
	}

	// Send the email
	return n.sendViaSMTPClient(client, from, to, msg)
}

// authenticate runs SMTP authentication on client when newAuth is set,
// building the auth on conn, the connection the notifier opened.
func authenticate(client *smtp.Client, newAuth smtpAuthFunc, conn net.Conn) error {
	if newAuth == nil {
		return nil
	}
	if err := client.Auth(newAuth(conn)); err != nil {
		return fmt.Errorf("SMTP authentication failed: %w", err)
	}
	return nil
}

// sendViaSMTPClient sends the email using an established SMTP client
func (n *emailNotifier) sendViaSMTPClient(client *smtp.Client, from string, to []string, msg []byte) error {
	// Set sender
	if err := client.Mail(from); err != nil {
		return fmt.Errorf("SMTP MAIL FROM failed: %w", err)
	}

	// Set recipients
	for _, addr := range to {
		if err := client.Rcpt(addr); err != nil {
			return fmt.Errorf("SMTP RCPT TO failed for %s: %w", addr, err)
		}
	}

	// Send message body
	w, err := client.Data()
	if err != nil {
		return fmt.Errorf("SMTP DATA failed: %w", err)
	}

	_, err = w.Write(msg)
	if err != nil {
		return fmt.Errorf("failed to write email body: %w", err)
	}

	if err := w.Close(); err != nil {
		return fmt.Errorf("failed to close email body: %w", err)
	}

	// Quit cleanly
	if err := client.Quit(); err != nil {
		// Log but don't fail - the email was sent
		return nil
	}

	return nil
}

// bareSMTPHost removes one enclosing pair of square brackets from an
// SMTP host. Version 1.0.0 required an IPv6 literal to be saved in
// brackets, as in "[2001:db8::25]", and the server still accepts that
// form, whilst net.JoinHostPort, the TLS ServerName and the SMTP PLAIN
// auth host all expect the bare address. Any other host is returned
// unchanged.
func bareSMTPHost(host string) string {
	if len(host) >= 2 && host[0] == '[' && host[len(host)-1] == ']' {
		return host[1 : len(host)-1]
	}
	return host
}

// deref safely dereferences a string pointer, returning empty string if nil
func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
