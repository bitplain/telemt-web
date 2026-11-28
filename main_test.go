package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"html"
	"html/template"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nx-panel/addon-kit/auth"
	"github.com/skip2/go-qrcode"
)

func TestOpeningAddonStartsGitHub(t *testing.T) {
	app := githubTestApp(t, newGitHubOAuth("fixture-client", "fixture-secret", 42, testGitHubRedirectURI))
	response := httptest.NewRecorder()
	app.home(response, httptest.NewRequest(http.MethodGet, "/", nil))
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/auth/github" {
		t.Fatal("unexpected entry redirect")
	}
	response = httptest.NewRecorder()
	loginTestHandler(app).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/login", nil))
	page := response.Body.String()
	if !strings.Contains(page, `href="/auth/github"`) || strings.Contains(page, `type="password"`) {
		t.Fatal("login screen must only offer GitHub")
	}
}

func TestMissingGitHubCredentialFailsClosed(t *testing.T) {
	t.Setenv("CREDENTIALS_DIRECTORY", t.TempDir())
	if github, err := loadGitHubOAuth(testGitHubRedirectURI); github != nil || err == nil {
		t.Fatal("startup permitted without mandatory GitHub configuration")
	}
}

func TestIssueRendersQRForTheIssuedAndReopenedLink(t *testing.T) {
	server := httptest.NewServer(newMockTelemt())
	defer server.Close()

	pages, err := template.ParseFS(assets, "templates/*.html")
	if err != nil {
		t.Fatal(err)
	}
	const cookie, csrf = "test-session", "test-csrf"
	app := &application{
		timeZone: time.UTC,
		telemt:   newTelemt(server.URL, "test-auth", "web.example.org"),
		pages:    pages,
		sessions: map[string]session{
			auth.HashToken(cookie): {csrf: csrf, expires: time.Now().Add(time.Minute)},
		},
	}

	submit := func(path, name string, handler http.HandlerFunc, expectedStatus int) string {
		t.Helper()
		fields := url.Values{"csrf": {csrf}, "name": {name}}
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(fields.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: cookie})
		w := httptest.NewRecorder()
		securityHeaders(handler).ServeHTTP(w, r)
		if w.Code != expectedStatus || w.Header().Get("Cache-Control") != "no-store" ||
			!strings.Contains(w.Header().Get("Content-Security-Policy"), "img-src data:;") {
			t.Fatalf("unexpected status or security headers: %d", w.Code)
		}

		page := w.Body.String()
		link := regexp.MustCompile(`id="issued-link"[^>]*value="([^"]+)"`).FindStringSubmatch(page)
		image := regexp.MustCompile(`id="link-qr" src="data:image/png;base64,([^"]+)"`).FindStringSubmatch(page)
		if len(link) != 2 || len(image) != 2 {
			t.Fatal("missing link or QR image")
		}
		credential := html.UnescapeString(link[1])
		data, err := base64.StdEncoding.DecodeString(html.UnescapeString(image[1]))
		if err != nil {
			t.Fatal("QR image data is invalid")
		}
		info, err := png.DecodeConfig(bytes.NewReader(data))
		if err != nil || info.Width != 256 || info.Height != 256 {
			t.Fatal("QR image is not a 256x256 PNG")
		}
		want, err := qrcode.Encode(credential, qrcode.Medium, 256)
		if err != nil || !bytes.Equal(data, want) {
			t.Fatal("QR image does not match the displayed link")
		}
		return credential
	}

	issued := submit("/issue", "qr-device", app.issue, http.StatusCreated)
	reopened := submit("/existing-link", "nx-qr-device", app.existingLink, http.StatusOK)
	if issued != reopened {
		t.Fatal("the reopened profile did not keep its original link")
	}
}

func TestProfileStatsRequiresLoginAndShowsOnlyConfirmedSessions(t *testing.T) {
	fixture := newMockTelemt()
	first := fixture.users["web-1"]
	first.octets = 53_000_010
	fixture.users["web-1"] = first
	fixture.webSessions = []map[string]any{
		{"user": "web-1", "state": "provisional", "streams": 15, "client_ip": "192.0.2.80"},
		{"user": "web-1", "state": "healthy", "streams": 0},
		{"user": "web-2", "state": "closing", "streams": 3},
		{"user": "web-3", "state": "provisional", "streams": 0},
	}
	server := httptest.NewServer(fixture)
	defer server.Close()
	const cookie = "test-admin-session"
	app := &application{
		timeZone: time.UTC,
		telemt:   newTelemt(server.URL, "test-auth", "web.example.org"),
		sessions: map[string]session{
			auth.HashToken(cookie): {expires: time.Now().Add(time.Minute)},
		},
	}

	get := func(authenticated bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/profile-stats", nil)
		if authenticated {
			r.AddCookie(&http.Cookie{Name: sessionCookie, Value: cookie})
		}
		w := httptest.NewRecorder()
		securityHeaders(http.HandlerFunc(app.profileStats)).ServeHTTP(w, r)
		return w
	}
	if w := get(false); w.Code != http.StatusUnauthorized || w.Body.Len() != 0 {
		t.Fatal("anonymous request was not denied")
	}

	decode := func() map[string]profileMetrics {
		t.Helper()
		w := get(true)
		var data struct {
			Profiles  map[string]profileMetrics `json:"profiles"`
			UpdatedAt time.Time                 `json:"updatedAt"`
		}
		if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" ||
			json.Unmarshal(w.Body.Bytes(), &data) != nil || data.UpdatedAt.IsZero() || len(data.Profiles) != 3 {
			t.Fatal("invalid metrics response")
		}
		for _, private := range []string{"192.0.2.80", "client_ip", "secret", "tg://"} {
			if strings.Contains(w.Body.String(), private) {
				t.Fatal("metrics response exposed credential or session details")
			}
		}
		return data.Profiles
	}
	metrics := decode()
	if value := metrics["web-1"]; value.Bytes != first.octets || value.Sessions == nil || *value.Sessions != 2 {
		t.Fatal("active sessions or traffic mismatch")
	}
	for _, name := range []string{"web-2", "web-3"} {
		if value := metrics[name]; value.Sessions == nil || *value.Sessions != 0 {
			t.Fatal("closing or unconfirmed session counted incorrectly")
		}
	}
	fixture.mu.Lock()
	fixture.partialWeb = true
	fixture.mu.Unlock()
	metrics = decode()
	if value := metrics["web-1"]; value.Bytes != first.octets || value.Sessions != nil {
		t.Fatal("incomplete session snapshot was reported as exact or removed traffic information")
	}
}

func TestProfileStatsReturnsSelectedCalendarPeriods(t *testing.T) {
	now := time.Now().In(time.UTC)
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	previous := monthStart.AddDate(0, 0, -1)
	history, err := openTrafficHistory(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := history.record(previous, previous.Unix(), []telemtProfile{{Name: "web-1", TotalOctets: 110}}); err != nil {
		t.Fatal(err)
	}
	if err := history.record(monthStart, previous.Unix(), []telemtProfile{{Name: "web-1", TotalOctets: 150}}); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(newMockTelemt())
	defer server.Close()
	const cookie = "test-admin-periods"
	app := &application{
		timeZone: time.UTC,
		telemt:   newTelemt(server.URL, "test-auth", "web.example.org"), traffic: history,
		sessions: map[string]session{auth.HashToken(cookie): {expires: time.Now().Add(time.Minute)}},
	}
	get := func(day, month string) *httptest.ResponseRecorder {
		query := url.Values{"day": {day}, "month": {month}}
		r := httptest.NewRequest(http.MethodGet, "/profile-stats?"+query.Encode(), nil)
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: cookie})
		w := httptest.NewRecorder()
		app.profileStats(w, r)
		return w
	}
	day, month := previous.Format(trafficDayLayout), monthStart.Format(trafficMonthLayout)
	w := get(day, month)
	var data struct {
		Profiles         map[string]profileMetrics `json:"profiles"`
		Day              string                    `json:"day"`
		Month            string                    `json:"month"`
		HistorySince     string                    `json:"historySince"`
		HistoryUpdatedAt *time.Time                `json:"historyUpdatedAt"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &data) != nil || data.Day != day ||
		data.Month != month || data.HistorySince != day || data.HistoryUpdatedAt == nil {
		t.Fatal("profile stats did not return the chosen periods and history coverage")
	}
	row := data.Profiles["web-1"]
	if row.TotalBytes == nil || *row.TotalBytes != 150 || row.DayBytes == nil || *row.DayBytes != 110 ||
		row.MonthBytes == nil || *row.MonthBytes != 40 {
		t.Fatal("incorrect totals for selected day or month")
	}
	if get("2026-02-30", month).Code != http.StatusBadRequest ||
		get(now.AddDate(0, 0, 1).Format(trafficDayLayout), month).Code != http.StatusBadRequest {
		t.Fatal("invalid or future dates were accepted")
	}
}

func TestTrafficSampleDiscardsCountersCollectedAcrossARestart(t *testing.T) {
	fixture := newMockTelemt()
	user := fixture.users["web-1"]
	user.octets = 230
	fixture.users["web-1"] = user
	epoch := time.Now().Add(-time.Minute).Unix()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/system/info" {
			startedAt := epoch
			if calls.Add(1) > 1 {
				startedAt += 10
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "revision": "test", "data": map[string]int64{
				"process_started_at_epoch_secs": startedAt,
			}})
			return
		}
		fixture.ServeHTTP(w, r)
	}))
	defer server.Close()
	history, err := openTrafficHistory(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := newTelemt(server.URL, "test-auth", "web.example.org")
	ctx := t.Context()
	now := time.Now().In(time.UTC)
	day, month := now.Format(trafficDayLayout), now.Format(trafficMonthLayout)
	if err := c.sampleTraffic(ctx, history, time.UTC); err == nil {
		t.Fatal("a sample spanning two processes was not rejected")
	}
	if totals, _, _ := history.totals([]string{"web-1"}, day, month); len(totals) != 0 {
		t.Fatal("a sample spanning a restart modified history")
	}
	if err := c.sampleTraffic(ctx, history, time.UTC); err != nil {
		t.Fatal(err)
	}
	if totals, _, _ := history.totals([]string{"web-1"}, day, month); totals["web-1"].Total != 230 {
		t.Fatal("a consistent sample was not saved once")
	}
}
