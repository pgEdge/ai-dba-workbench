/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */
package smtptls

import (
	"crypto/tls"
	"errors"
	"testing"
)

// fakeClient is a StartTLSClient that records whether StartTLS ran.
type fakeClient struct {
	offered  bool
	startErr error
	started  bool
	config   *tls.Config
}

func (c *fakeClient) Extension(ext string) (bool, string) {
	return ext == "STARTTLS" && c.offered, ""
}

func (c *fakeClient) StartTLS(config *tls.Config) error {
	c.started = true
	c.config = config
	return c.startErr
}

func TestStartTLS(t *testing.T) {
	upgradeErr := errors.New("handshake failed")
	tests := []struct {
		name        string
		offered     bool
		startErr    error
		required    bool
		wantStarted bool
		wantErr     error
		wantMessage string
	}{
		{name: "offered and required", offered: true, required: true, wantStarted: true},
		{name: "offered, not required", offered: true, wantStarted: true},
		{name: "not offered, required", required: true, wantErr: ErrSTARTTLSNotOffered},
		{name: "not offered, not required"},
		{name: "upgrade fails when required", offered: true, startErr: upgradeErr, required: true,
			wantStarted: true, wantErr: upgradeErr, wantMessage: "STARTTLS failed: handshake failed"},
		{name: "upgrade fails when not required", offered: true, startErr: upgradeErr,
			wantStarted: true, wantErr: upgradeErr, wantMessage: "STARTTLS failed: handshake failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := &fakeClient{offered: tt.offered, startErr: tt.startErr}
			config := &tls.Config{ServerName: "smtp.example.com", MinVersion: tls.VersionTLS12}
			err := StartTLS(c, config, tt.required)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("StartTLS() = %v, want %v", err, tt.wantErr)
			}
			if tt.wantMessage != "" && err.Error() != tt.wantMessage {
				t.Errorf("StartTLS() error = %q, want %q", err, tt.wantMessage)
			}
			if c.started != tt.wantStarted {
				t.Errorf("StartTLS ran = %v, want %v", c.started, tt.wantStarted)
			}
			if c.started && c.config != config {
				t.Error("StartTLS did not pass the TLS config through")
			}
		})
	}
}
