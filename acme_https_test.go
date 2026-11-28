package main

import (
	"context"
	"crypto/tls"
	"errors"
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"
)

func TestManagedACMESeparatesNamesAndAcceptsAdminChallengeOn443(t *testing.T) {
	const adminHost = "admin.example.org"
	const webHost = "proxy.example.net"
	policyError := errors.New("test ACME policy")
	manager := &autocert.Manager{
		Prompt: autocert.AcceptTOS,
		HostPolicy: func(_ context.Context, _ string) error {
			return policyError
		},
	}
	admin := managedACMETLS(manager, adminHost, "")
	web := managedACMETLS(manager, webHost, adminHost)
	if slices.Contains(admin.NextProtos, acme.ALPNProto) || !slices.Contains(web.NextProtos, acme.ALPNProto) {
		t.Fatal("only the listener on port 443 should negotiate ACME ALPN")
	}
	for _, tc := range []struct {
		name   string
		config *tls.Config
		host   string
		allow  bool
	}{
		{"admin requests", admin, adminHost, true},
		{"WEB requests", web, webHost, true},
		{"admin on WEB listener", web, adminHost, false},
		{"WEB on admin listener", admin, webHost, false},
		{"foreign host", web, "other.example.net", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tc.config.GetCertificate(&tls.ClientHelloInfo{ServerName: tc.host, SupportedProtos: []string{"http/1.1"}})
			if err == nil || errors.Is(err, policyError) != tc.allow {
				t.Fatalf("certificate lookup returned %v, manager reached = %v", err, tc.allow)
			}
		})
	}
	_, err := web.GetCertificate(&tls.ClientHelloInfo{ServerName: adminHost, SupportedProtos: []string{acme.ALPNProto}})
	if err == nil || !strings.Contains(err.Error(), "no token cert") {
		t.Fatalf("the admin challenge did not reach the shared ACME manager: %v", err)
	}
}
