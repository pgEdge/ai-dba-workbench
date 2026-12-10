/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

// Package smtptls holds the STARTTLS rule that the alerter's email
// notifier and the server's test email share: with Use TLS on, a port
// other than 465 must upgrade with STARTTLS, and a server that does not
// offer it fails the send rather than receiving the message in
// plaintext. Whether credentials may go without TLS is decided
// separately, by pkg/smtpauth.
package smtptls

import (
	"crypto/tls"
	"errors"
	"fmt"
)

// ErrSTARTTLSNotOffered is returned by StartTLS when TLS is required
// and the SMTP server does not advertise the STARTTLS extension.
var ErrSTARTTLSNotOffered = errors.New(
	"SMTP server does not offer STARTTLS, and the channel requires TLS")

// StartTLSClient is the part of *smtp.Client that StartTLS uses.
type StartTLSClient interface {
	Extension(ext string) (bool, string)
	StartTLS(config *tls.Config) error
}

// StartTLS upgrades c with STARTTLS when the server offers it. When the
// server does not, it returns ErrSTARTTLSNotOffered if required is
// true, and nil otherwise, leaving the connection unencrypted. A failed
// upgrade is always an error, since the connection is then unusable.
func StartTLS(c StartTLSClient, config *tls.Config, required bool) error {
	if ok, _ := c.Extension("STARTTLS"); !ok {
		if required {
			return ErrSTARTTLSNotOffered
		}
		return nil
	}
	if err := c.StartTLS(config); err != nil {
		return fmt.Errorf("STARTTLS failed: %w", err)
	}
	return nil
}
