package main

import (
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func validTestEnvironment(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "github_oauth"), []byte(`{"clientId":"fixture-id","clientSecret":"fixture-secret","allowedUserId":1234}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "telemt_auth"), []byte("Bearer test-auth\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CREDENTIALS_DIRECTORY", dir)
	t.Setenv("NX_OPT_PUBLIC_URL", "https://ADMIN.example.org:9443/")
	t.Setenv("NX_OPT_WEB_HOST", "PROXY.example.net")
	t.Setenv("NX_OPT_TELEMT_API_URL", "http://127.0.0.2:9999/")
	for _, option := range []string{
		"NX_OPT_LISTEN", "NX_OPT_PORT", "NX_OPT_TIME_ZONE", "NX_OPT_HTTPS", "NX_OPT_TELEMT_MODE",
		"NX_OPT_TELEMT_WEB_UPSTREAM", "NX_OPT_ACME_TERMS", "NX_OPT_ACME_EMAIL", "NX_OPT_ACME_DIRECTORY",
	} {
		t.Setenv(option, "")
	}
}

func TestManagedACMEOptions(t *testing.T) {
	for _, tc := range []struct {
		name, key, value string
		ok               bool
	}{
		{"default Let's Encrypt directory, no email", "", "", true},
		{"optional email", "NX_OPT_ACME_EMAIL", "owner@example.org", true},
		{"valid HTTPS directory", "NX_OPT_ACME_DIRECTORY", "https://acme.example.org:14000/dir", true},
		{"secure directory required", "NX_OPT_ACME_DIRECTORY", "http://acme.example.org/dir", false},
		{"directory credentials rejected", "NX_OPT_ACME_DIRECTORY", "https://account:secret@acme.example.org/dir", false},
		{"invalid email rejected", "NX_OPT_ACME_EMAIL", "owner", false},
		{"consent required", "NX_OPT_ACME_TERMS", "", false},
		{"existing mode must not enter managed ACME", "NX_OPT_TELEMT_MODE", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			validTestEnvironment(t)
			t.Setenv("NX_OPT_TELEMT_MODE", "new")
			t.Setenv("NX_OPT_HTTPS", "acme-http")
			t.Setenv("NX_OPT_PORT", "9443")
			t.Setenv("NX_OPT_TELEMT_WEB_UPSTREAM", "http://127.0.0.1:18080")
			t.Setenv("NX_OPT_ACME_TERMS", "true")
			if tc.key != "" {
				t.Setenv(tc.key, tc.value)
			}
			err := run([]string{"check-config"}, io.Discard)
			if (err == nil) != tc.ok {
				t.Fatalf("ACME configuration check returned %v, want success = %v", err, tc.ok)
			}
		})
	}
}

func TestManagedConfigValidatesPublicAndPrivateEndpoints(t *testing.T) {
	for _, tc := range []struct {
		name, key, value string
	}{
		{"admin HTTPS required", "NX_OPT_HTTPS", "off"},
		{"different WEB hostname required", "NX_OPT_WEB_HOST", "admin.example.org"},
		{"WEB upstream must be present", "NX_OPT_TELEMT_WEB_UPSTREAM", ""},
		{"WEB upstream must be a loopback", "NX_OPT_TELEMT_WEB_UPSTREAM", "http://192.0.2.2:18080"},
		{"WEB upstream must be an origin", "NX_OPT_TELEMT_WEB_UPSTREAM", "http://127.0.0.1:18080/v1"},
		{"WEB upstream cannot expose Control API", "NX_OPT_TELEMT_WEB_UPSTREAM", "http://127.0.0.1:9999"},
		{"unknown mode rejected", "NX_OPT_TELEMT_MODE", "unrecognized"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			validTestEnvironment(t)
			t.Setenv("NX_OPT_TELEMT_MODE", "new")
			t.Setenv("NX_OPT_HTTPS", "panel")
			t.Setenv("NX_OPT_PORT", "9443")
			t.Setenv("NX_OPT_TELEMT_WEB_UPSTREAM", "http://127.0.0.1:18080")
			t.Setenv(tc.key, tc.value)
			if err := run([]string{"check-config"}, io.Discard); err == nil {
				t.Fatal("managed Telemt accepted unsafe or incomplete configuration")
			}
		})
	}
	validTestEnvironment(t)
	t.Setenv("NX_OPT_TELEMT_MODE", "new")
	t.Setenv("NX_OPT_HTTPS", "panel")
	t.Setenv("NX_OPT_TELEMT_WEB_UPSTREAM", "http://127.0.0.1:18080")
	t.Setenv("NX_OPT_PUBLIC_URL", "https://admin.example.org")
	t.Setenv("NX_OPT_PORT", "443")
	if err := run([]string{"check-config"}, io.Discard); err == nil {
		t.Fatal("managed Telemt accepted an admin listener on the public WEB port")
	}
	t.Setenv("NX_OPT_PUBLIC_URL", "https://admin.example.org:9443")
	t.Setenv("NX_OPT_PORT", "9443")
	if err := run([]string{"check-config"}, io.Discard); err != nil {
		t.Fatalf("valid managed Telemt configuration was rejected: %v", err)
	}
}

func TestPortableConfigUsesSeparateAdminAndProxyOrigins(t *testing.T) {
	validTestEnvironment(t)
	config, err := loadRuntimeConfig()
	if err != nil {
		t.Fatal(err)
	}
	if config.github.redirectURI != "https://admin.example.org:9443/auth/github/callback" ||
		config.telemt.webHost != "proxy.example.net" || config.telemt.baseURL != "http://127.0.0.2:9999" ||
		config.bind != "127.0.0.1:8090" || config.timeZone != time.UTC {
		t.Fatal("portable configuration did not apply operator settings and defaults")
	}
	t.Setenv("NX_OPT_LISTEN", "::1")
	t.Setenv("NX_OPT_PORT", "9100")
	t.Setenv("NX_OPT_TIME_ZONE", "Asia/Tokyo")
	config, err = loadRuntimeConfig()
	if err != nil {
		t.Fatal(err)
	}
	if config.bind != "[::1]:9100" || config.timeZone.String() != "Asia/Tokyo" {
		t.Fatal("custom bind or time zone was ignored")
	}
}

func TestPanelModeUsesSelectedPublicPort(t *testing.T) {
	validTestEnvironment(t)
	t.Setenv("NX_OPT_HTTPS", "panel")
	t.Setenv("NX_OPT_PORT", "9443")
	config, err := loadRuntimeConfig()
	if err != nil {
		t.Fatal(err)
	}
	if config.bind != "0.0.0.0:9443" ||
		config.github.redirectURI != "https://admin.example.org:9443/auth/github/callback" {
		t.Fatal("direct HTTPS did not use the selected port and public origin")
	}
	t.Setenv("NX_OPT_PORT", "9444")
	if err := run([]string{"check-config"}, io.Discard); err == nil {
		t.Fatal("direct HTTPS accepted an inconsistent public port")
	}
	t.Setenv("NX_OPT_PUBLIC_URL", "https://admin.example.org/")
	t.Setenv("NX_OPT_PORT", "443")
	if err := run([]string{"check-config"}, io.Discard); err != nil {
		t.Fatalf("an implicit public port must match 443: %v", err)
	}
}

func TestCheckConfigRejectsBadSettings(t *testing.T) {
	for _, test := range []struct{ key, value string }{
		{"NX_OPT_PUBLIC_URL", "http://admin.example.org"},
		{"NX_OPT_PUBLIC_URL", "https://operator:secret@admin.example.org"},
		{"NX_OPT_PUBLIC_URL", "https://admin.example.org/admin"},
		{"NX_OPT_PUBLIC_URL", "https://admin.example.org/%2f"},
		{"NX_OPT_PUBLIC_URL", "https://admin.example.org?"},
		{"NX_OPT_PUBLIC_URL", "https://admin.example.org#"},
		{"NX_OPT_PUBLIC_URL", "https://admin.example.org:"},
		{"NX_OPT_PUBLIC_URL", "https://admin.example.org:65536"},
		{"NX_OPT_WEB_HOST", "proxy.example.net:4443"},
		{"NX_OPT_TELEMT_API_URL", "http://192.0.2.1:9091"},
		{"NX_OPT_TELEMT_API_URL", "http://127.0.0.1:0"},
		{"NX_OPT_PORT", "65536"},
		{"NX_OPT_LISTEN", "localhost"},
		{"NX_OPT_LISTEN", "0.0.0.0"},
		{"NX_OPT_HTTPS", "tcp"},
		{"NX_OPT_TIME_ZONE", "Example/Unknown"},
	} {
		t.Run(test.value, func(t *testing.T) {
			validTestEnvironment(t)
			t.Setenv(test.key, test.value)
			if err := run([]string{"check-config"}, io.Discard); err == nil {
				t.Fatal("invalid configuration passed offline validation")
			}
		})
	}
	validTestEnvironment(t)
	t.Setenv("STATE_DIRECTORY", "")
	if err := run([]string{"check-config"}, io.Discard); err != nil {
		t.Fatalf("offline validation unexpectedly needed service state: %v", err)
	}
}
