/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

package connstring

import (
	"errors"
	"testing"
)

func TestNeedsSSLCertModeDisable(t *testing.T) {
	tests := []struct {
		name    string
		sslcert string
		sslkey  string
		want    bool
	}{
		{"neither set", "", "", true},
		{"only cert set", "/certs/client.crt", "", true},
		{"only key set", "", "/certs/client.key", true},
		{"both set", "/certs/client.crt", "/certs/client.key", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := NeedsSSLCertModeDisable(tt.sslcert, tt.sslkey); got != tt.want {
				t.Errorf("NeedsSSLCertModeDisable(%q, %q) = %v, want %v",
					tt.sslcert, tt.sslkey, got, tt.want)
			}
		})
	}
}

func TestCheckClientCertPair(t *testing.T) {
	tests := []struct {
		name    string
		sslcert string
		sslkey  string
		wantErr bool
	}{
		{"neither set", "", "", false},
		{"only cert set", "/certs/client.crt", "", true},
		{"only key set", "", "/certs/client.key", true},
		{"both set", "/certs/client.crt", "/certs/client.key", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := CheckClientCertPair(tt.sslcert, tt.sslkey)
			if tt.wantErr != errors.Is(err, ErrIncompleteClientCert) || (!tt.wantErr && err != nil) {
				t.Errorf("CheckClientCertPair(%q, %q) = %v, want error %v",
					tt.sslcert, tt.sslkey, err, tt.wantErr)
			}
		})
	}
}
