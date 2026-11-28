package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func runtimeHealthFixture(t *testing.T, mode, upstream string, readOnly bool) runtimeConfig {
	t.Helper()
	fixture := newMockTelemt()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer test-auth" {
			t.Error("unexpected request to the Control API")
		}
		if r.URL.Path == "/v1/health" {
			_, _ = fmt.Fprintf(w, `{"ok":true,"revision":"rev-1","data":{"read_only":%t}}`, readOnly)
			return
		}
		r = r.Clone(r.Context())
		r.Header.Set("Authorization", "test-auth")
		fixture.ServeHTTP(w, r)
	}))
	t.Cleanup(api.Close)
	validTestEnvironment(t)
	t.Setenv("NX_OPT_TELEMT_MODE", mode)
	t.Setenv("NX_OPT_TELEMT_API_URL", api.URL)
	t.Setenv("NX_OPT_TELEMT_WEB_UPSTREAM", upstream)
	t.Setenv("NX_OPT_WEB_HOST", "web.example.org")
	t.Setenv("NX_OPT_HTTPS", "panel")
	t.Setenv("NX_OPT_PORT", "9443")
	t.Setenv("NX_OPT_ENABLE_PASSWORD", "false")
	t.Setenv("NX_OPT_ENABLE_GITHUB", "true")
	config, err := loadRuntimeConfig()
	if err != nil {
		t.Fatal(err)
	}
	return config
}

func TestManagedRuntimeHealthChecksWEBVirtualHost(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "web.example.org" || r.Method != http.MethodGet || r.URL.RequestURI() != "/" || r.Header.Get("X-Forwarded-For") != "127.0.0.1" ||
			r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("Upgrade") != "" {
			t.Error("WEB health used something other than a plain request to the configured virtual host")
		}
		_, _ = io.WriteString(w, "<h1>Site available</h1>")
	}))
	defer upstream.Close()
	config := runtimeHealthFixture(t, "new", upstream.URL, false)
	if err := config.checkHealth(t.Context()); err != nil {
		t.Fatalf("healthy WEB listener was rejected: %v", err)
	}
	upstream.Close()
	if err := config.checkHealth(t.Context()); err == nil || err.Error() != "Telemt WEB upstream is unavailable" {
		t.Fatalf("closed WEB listener returned %v", err)
	}
}

func TestManagedRuntimeHealthRejectsUnexpectedWEBResponses(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"unrelated web service", http.StatusOK, "internal data"},
		{"overloaded WEB listener", http.StatusServiceUnavailable, "Site available"},
		{"redirect", http.StatusFound, "internal data"},
		{"oversized response", http.StatusOK, "Site available" + strings.Repeat("x", 64<<10)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/" {
					t.Error("WEB health followed an upstream redirect")
					return
				}
				if tc.status == http.StatusFound {
					w.Header().Set("Location", "/redirected")
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer upstream.Close()
			config := runtimeHealthFixture(t, "new", upstream.URL, false)
			if err := config.checkHealth(t.Context()); err == nil || err.Error() != "Telemt WEB upstream returned an unexpected response" {
				t.Fatalf("unexpected WEB response returned %v", err)
			}
		})
	}
}

func TestManagedRuntimeHealthBoundsWEBResponseTime(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
	}))
	defer upstream.Close()
	config := runtimeHealthFixture(t, "new", upstream.URL, false)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := config.checkHealth(ctx); err == nil || err.Error() != "Telemt WEB upstream is unavailable" || ctx.Err() != nil {
		t.Fatalf("stalled WEB response returned %v with parent context %v", err, ctx.Err())
	}
}

func TestRuntimeHealthDoesNotProbeWEBBeforeWritableAPIOrForExistingMode(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("unexpected WEB health probe")
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer upstream.Close()
	t.Run("read-only Control API", func(t *testing.T) {
		config := runtimeHealthFixture(t, "new", upstream.URL, true)
		if err := config.checkHealth(t.Context()); err == nil || err.Error() != "Telemt API is read-only" {
			t.Fatalf("read-only Control API returned %v", err)
		}
	})
	t.Run("existing Telemt", func(t *testing.T) {
		config := runtimeHealthFixture(t, "existing", upstream.URL, false)
		if err := config.checkHealth(t.Context()); err != nil {
			t.Fatalf("existing Telemt was rejected: %v", err)
		}
	})
}
