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
	for _, option := range []string{"NX_OPT_LISTEN", "NX_OPT_PORT", "NX_OPT_TIME_ZONE", "NX_OPT_HTTPS"} {
		t.Setenv(option, "")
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
