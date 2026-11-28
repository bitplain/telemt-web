package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

type mockTelemtUser struct {
	secret  string
	enabled bool
	octets  uint64
}

type mockTelemt struct {
	mu            sync.Mutex
	version       int
	web           map[string]any
	users         map[string]mockTelemtUser
	mutations     []string
	failNextPatch bool
	conflictPatch bool
	webSessions   []map[string]any
	partialWeb    bool
}

func newMockTelemt() *mockTelemt {
	const testSecret = "00000000000000000000000000000001"
	return &mockTelemt{
		version: 1,
		web: map[string]any{
			"enabled": true,
			"vhosts": []any{
				map[string]any{
					"host": "web.example.org", "public_addr": "192.0.2.8:443",
					"decoy": map[string]any{"mode": "static_directory", "directory": "/var/lib/telemt/public", "index": "index.html"},
					"profiles": []any{
						map[string]any{"user": "web-1", "secret_mode": "dd", "max_sessions": 4},
						map[string]any{"user": "web-2", "secret_mode": "dd"},
						map[string]any{"user": "web-3", "secret_mode": "dd"},
					},
				},
				map[string]any{"host": "spare.example.org", "marker": "unchanged"},
			},
		},
		users: map[string]mockTelemtUser{
			"web-1": {secret: testSecret, enabled: true},
			"web-2": {secret: testSecret, enabled: true},
			"web-3": {secret: testSecret, enabled: true},
		},
	}
}

func TestTelemtHealthRequiresWriteAccessAndWEBHost(t *testing.T) {
	for _, tc := range []struct {
		name   string
		health string
		host   string
		want   string
	}{
		{"healthy", `{"read_only":false}`, "web.example.org", ""},
		{"read-only control API", `{"read_only":true}`, "web.example.org", "Telemt API is read-only"},
		{"unknown write access", `{}`, "web.example.org", "Telemt API read-only status is unavailable"},
		{"missing WEB host", `{"read_only":false}`, "absent.example.org", "Telemt API unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newMockTelemt()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Error("health check must not write to Telemt")
				}
				if r.URL.Path == "/v1/health" && r.Header.Get("Authorization") == "test-auth" {
					_, _ = fmt.Fprintf(w, `{"ok":true,"revision":"rev-1","data":%s}`, tc.health)
					return
				}
				fixture.ServeHTTP(w, r)
			}))
			defer server.Close()
			client := newTelemt(server.URL, "test-auth", tc.host)
			got := ""
			if err := client.checkHealth(t.Context()); err != nil {
				got = err.Error()
			}
			if got != tc.want {
				t.Fatalf("checkHealth() = %q, want %q", got, tc.want)
			}
		})
	}
}

func (m *mockTelemt) userData(name string, user mockTelemtUser) map[string]any {
	return map[string]any{"username": name, "enabled": user.enabled, "in_runtime": true,
		"total_octets": user.octets,
		"links":        map[string]any{"secure": []string{"tg://proxy?server=127.0.0.1&port=18080&secret=dd" + user.secret}}}
}

func (m *mockTelemt) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	revision := func() string { return fmt.Sprintf("rev-%d", m.version) }
	send := func(status int, content any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(content)
	}
	fail := func(status int, code string) {
		send(status, map[string]any{"ok": false, "error": map[string]string{"code": code}})
	}
	ok := func(status int, data any) {
		send(status, map[string]any{"ok": true, "data": data, "revision": revision()})
	}
	if r.Header.Get("Authorization") != "test-auth" {
		fail(http.StatusUnauthorized, "unauthorized")
		return
	}
	if r.Method != http.MethodGet {
		m.mutations = append(m.mutations, r.Method+" "+r.URL.Path)
		if r.Header.Get("If-Match") != revision() {
			fail(http.StatusConflict, "revision_conflict")
			return
		}
	}
	switch {
	case r.URL.Path == "/v1/config" && r.Method == http.MethodGet:
		ok(http.StatusOK, map[string]any{"web": m.web})
	case r.URL.Path == "/v1/config/state" && r.URL.Query().Get("sections") == "web":
		ok(http.StatusOK, map[string]any{"runtime_sample_current": true,
			"desired_status": "valid", "comparison": map[string]string{"status": "published_match"}})
	case r.URL.Path == "/v1/runtime/web/sessions" && r.Method == http.MethodGet:
		if r.URL.Query().Get("host") != "web.example.org" {
			fail(http.StatusBadRequest, "bad_request")
			return
		}
		ok(http.StatusOK, map[string]any{"sessions": m.webSessions, "scan_truncated": m.partialWeb})
	case r.URL.Path == "/v1/config" && r.Method == http.MethodPatch:
		if m.conflictPatch {
			m.conflictPatch = false
			m.web["vhosts"].([]any)[1].(map[string]any)["marker"] = "changed-by-operator"
			m.version++
			fail(http.StatusConflict, "revision_conflict")
			return
		}
		if m.failNextPatch {
			m.failNextPatch = false
			fail(http.StatusInternalServerError, "internal_error")
			return
		}
		var patch struct {
			Web map[string]any `json:"web"`
		}
		if json.NewDecoder(r.Body).Decode(&patch) != nil || patch.Web["vhosts"] == nil {
			fail(http.StatusBadRequest, "bad_request")
			return
		}
		m.web["vhosts"] = patch.Web["vhosts"]
		m.version++
		ok(http.StatusOK, map[string]any{})
	case r.URL.Path == "/v1/users" && r.Method == http.MethodGet:
		rows := make([]map[string]any, 0, len(m.users))
		for name, user := range m.users {
			rows = append(rows, m.userData(name, user))
		}
		ok(http.StatusOK, rows)
	case r.URL.Path == "/v1/users" && r.Method == http.MethodPost:
		var created struct {
			Username string `json:"username"`
			Secret   string `json:"secret"`
			Enabled  bool   `json:"enabled"`
		}
		if json.NewDecoder(r.Body).Decode(&created) != nil || created.Enabled {
			fail(http.StatusBadRequest, "bad_request")
			return
		}
		if _, exists := m.users[created.Username]; exists {
			fail(http.StatusConflict, "user_exists")
			return
		}
		user := mockTelemtUser{secret: created.Secret}
		m.users[created.Username] = user
		m.version++
		ok(http.StatusAccepted, map[string]any{"user": m.userData(created.Username, user), "secret": created.Secret})
	case strings.HasPrefix(r.URL.Path, "/v1/users/"):
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/v1/users/"), "/")
		name := parts[0]
		user, found := m.users[name]
		if !found {
			fail(http.StatusNotFound, "not_found")
			return
		}
		switch {
		case len(parts) == 1 && r.Method == http.MethodGet:
			ok(http.StatusOK, m.userData(name, user))
		case len(parts) == 2 && (parts[1] == "enable" || parts[1] == "disable") && r.Method == http.MethodPost:
			user.enabled = parts[1] == "enable"
			m.users[name] = user
			m.version++
			ok(http.StatusAccepted, m.userData(name, user))
		default:
			fail(http.StatusNotFound, "not_found")
		}
	default:
		fail(http.StatusNotFound, "not_found")
	}
}

func TestTelemtIssueAndDisablePreserveExistingProfiles(t *testing.T) {
	fixture := newMockTelemt()
	fixture.conflictPatch = true
	server := httptest.NewServer(fixture)
	defer server.Close()
	client := newTelemt(server.URL, "test-auth", "web.example.org")
	ctx := context.Background()

	if err := client.Disable(ctx, "web-1"); err == nil {
		t.Fatal("managed actions must reject existing protected profiles")
	}
	link, err := client.Issue(ctx, "nx-acceptance")
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(link)
	if err != nil || parsed.Scheme != "tg" || parsed.Host != "webproxy" ||
		parsed.Query().Get("server") != "web.example.org" ||
		!strings.HasPrefix(parsed.Query().Get("secret"), "dd") || len(parsed.Query().Get("secret")) != 34 {
		t.Fatal("invalid WEB link")
	}
	if err := client.Disable(ctx, "nx-acceptance"); err != nil {
		t.Fatal(err)
	}
	rows, err := client.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	expected := []telemtProfile{
		{Name: "nx-acceptance", Enabled: false, Managed: true},
		{Name: "web-1", Enabled: true, ExistingLink: true},
		{Name: "web-2", Enabled: true, ExistingLink: true},
		{Name: "web-3", Enabled: true, ExistingLink: true},
	}
	if len(rows) != len(expected) {
		t.Fatal("unexpected number of visible profiles")
	}
	for i, row := range rows {
		if row != expected[i] {
			t.Fatalf("unexpected status for profile %d", i)
		}
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	vhosts := fixture.web["vhosts"].([]any)
	profiles := vhosts[0].(map[string]any)["profiles"].([]any)
	if len(vhosts) != 2 || vhosts[1].(map[string]any)["marker"] != "changed-by-operator" ||
		len(profiles) != 4 || profiles[0].(map[string]any)["max_sessions"] != float64(4) {
		t.Fatal("config patch overwrote an existing profile or update")
	}
}

func TestProfileLinkReadsOnlyTheExistingCredential(t *testing.T) {
	fixture := newMockTelemt()
	fixture.users["web-2"] = mockTelemtUser{secret: "00000000000000000000000000000002", enabled: true}
	fixture.users["web-3"] = mockTelemtUser{secret: "00000000000000000000000000000003", enabled: true}
	server := httptest.NewServer(fixture)
	defer server.Close()
	client := newTelemt(server.URL, "test-auth", "web.example.org")
	ctx := context.Background()

	for i := 1; i <= 3; i++ {
		name := fmt.Sprintf("web-%d", i)
		want := fmt.Sprintf("tg://webproxy?server=web.example.org&secret=dd%032x", i)
		if link, err := client.ProfileLink(ctx, name); err != nil || link != want {
			t.Fatalf("original link %d did not match", i)
		}
	}
	if link, err := client.ProfileLink(ctx, "outside"); link != "" || err == nil {
		t.Fatal("returned a link outside the allowed profiles")
	}
	fixture.mu.Lock()
	const managedSecret = "00000000000000000000000000000004"
	fixture.users["nx-active"] = mockTelemtUser{secret: managedSecret, enabled: true}
	vhost := fixture.web["vhosts"].([]any)[0].(map[string]any)
	vhost["profiles"] = append(vhost["profiles"].([]any), map[string]any{"user": "nx-active", "secret_mode": "dd"})
	user := fixture.users["web-2"]
	user.enabled = false
	fixture.users["web-2"] = user
	fixture.mu.Unlock()
	if link, err := client.ProfileLink(ctx, "nx-active"); err != nil || link != client.webLink("dd"+managedSecret) {
		t.Fatal("could not reopen a newly managed active profile")
	}
	if link, err := client.ProfileLink(ctx, "web-2"); link != "" || err == nil {
		t.Fatal("returned the credential for an inactive profile")
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if len(fixture.mutations) != 0 {
		t.Fatal("reading an original link mutated Telemt")
	}
}

func TestOtherServerProfileNamesAreSupported(t *testing.T) {
	fixture := newMockTelemt()
	fixture.users["family-web"] = mockTelemtUser{secret: "00000000000000000000000000000009", enabled: true}
	fixture.users["nx-other-host"] = mockTelemtUser{secret: "00000000000000000000000000000010", enabled: true}
	vhosts := fixture.web["vhosts"].([]any)
	vhost := vhosts[0].(map[string]any)
	vhost["profiles"] = append(vhost["profiles"].([]any), map[string]any{"user": "family-web", "secret_mode": "dd"})
	vhosts[1].(map[string]any)["profiles"] = []any{map[string]any{"user": "nx-other-host", "secret_mode": "dd"}}
	server := httptest.NewServer(fixture)
	defer server.Close()
	client := newTelemt(server.URL, "test-auth", "web.example.org")
	ctx := context.Background()
	if link, err := client.ProfileLink(ctx, "family-web"); err != nil || link != client.webLink("dd00000000000000000000000000000009") {
		t.Fatal("could not reopen a compatible profile on the configured host")
	}
	if err := client.Disable(ctx, "nx-other-host"); err == nil {
		t.Fatal("mutated a profile on a different host")
	}
	if rows, err := client.List(ctx); err != nil || len(rows) != 4 || !rows[0].ExistingLink {
		t.Fatal("profile listing did not respect the configured host")
	}
}

func TestTelemtResumesOnlyOwnDisabledIssue(t *testing.T) {
	fixture := newMockTelemt()
	fixture.failNextPatch = true
	fixture.users["nx-owned-elsewhere"] = mockTelemtUser{secret: "00000000000000000000000000000002"}
	server := httptest.NewServer(fixture)
	defer server.Close()
	client := newTelemt(server.URL, "test-auth", "web.example.org")
	ctx := context.Background()

	if link, err := client.Issue(ctx, "nx-owned-elsewhere"); err == nil || link != "" {
		t.Fatal("issued a link for a pre-existing Telemt name")
	}
	if link, err := client.Issue(ctx, "nx-retry"); err == nil || link != "" {
		t.Fatal("returned a link after failing to publish")
	}
	fixture.mu.Lock()
	staged := fixture.users["nx-retry"]
	fixture.mu.Unlock()
	if staged.secret == "" || staged.enabled {
		t.Fatal("failed issuance did not leave the provisional profile disabled")
	}
	link, err := client.Issue(ctx, "nx-retry")
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(link)
	if err != nil || parsed.Query().Get("secret") != "dd"+staged.secret {
		t.Fatal("retry rotated the staged credential")
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if fixture.users["nx-owned-elsewhere"].enabled || fixture.users["nx-owned-elsewhere"].secret != "00000000000000000000000000000002" {
		t.Fatal("existing user was modified")
	}
}
