package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nx-panel/addon-kit/auth"
)

const fixtureAdminPassword = " a local test passphrase "

func writePasswordTestCredential(t *testing.T) {
	t.Helper()
	hash, err := auth.HashPassword(fixtureAdminPassword)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]string{"username": "admin", "passwordHash": hash})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(os.Getenv("CREDENTIALS_DIRECTORY"), "admin_password")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestPasswordOnlyDoesNotRequireGitHubCredential(t *testing.T) {
	validTestEnvironment(t)
	t.Setenv("NX_OPT_ENABLE_PASSWORD", "true")
	t.Setenv("NX_OPT_ENABLE_GITHUB", "false")
	if err := os.Remove(filepath.Join(os.Getenv("CREDENTIALS_DIRECTORY"), "github_oauth")); err != nil {
		t.Fatal(err)
	}
	writePasswordTestCredential(t)
	config, err := loadRuntimeConfig()
	if err != nil {
		t.Fatalf("password-only setup needs only its own credential: %v", err)
	}
	if config.github != nil || config.password == nil {
		t.Fatal("password-only mode loaded the wrong authentication methods")
	}
}

func TestBothLoginMethodsLoadTheirOwnCredentials(t *testing.T) {
	validTestEnvironment(t)
	t.Setenv("NX_OPT_ENABLE_PASSWORD", "true")
	t.Setenv("NX_OPT_ENABLE_GITHUB", "true")
	if _, err := loadRuntimeConfig(); err == nil {
		t.Fatal("enabled password login must not start without its credential")
	}
	writePasswordTestCredential(t)
	config, err := loadRuntimeConfig()
	if err != nil || config.github == nil || config.password == nil {
		t.Fatalf("both correctly configured methods must start: %v", err)
	}
	t.Setenv("NX_OPT_ENABLE_GITHUB", "yes")
	if _, err := loadRuntimeConfig(); err == nil {
		t.Fatal("unexpected boolean value was accepted")
	}
}

func TestHashPasswordPreservesExactInput(t *testing.T) {
	var output bytes.Buffer
	if err := hashAdminPassword(strings.NewReader(fixtureAdminPassword), &output); err != nil {
		t.Fatal(err)
	}
	hash := strings.TrimSuffix(output.String(), "\n")
	if !auth.CheckPassword(hash, fixtureAdminPassword) ||
		auth.CheckPassword(hash, strings.TrimSpace(fixtureAdminPassword)) {
		t.Fatal("the hash command changed the supplied password")
	}
	for _, bad := range []string{"short", strings.Repeat("я", 37), "at least ten\xff"} {
		output.Reset()
		if err := hashAdminPassword(strings.NewReader(bad), &output); err == nil || output.Len() != 0 {
			t.Fatal("the hash command must reject invalid input without printing it")
		}
	}
}

func passwordTestApp(t *testing.T, githubEnabled bool) *application {
	t.Helper()
	validTestEnvironment(t)
	writePasswordTestCredential(t)
	var github *githubOAuth
	if githubEnabled {
		github = newGitHubOAuth("fixture-client", "fixture-secret", 42, testGitHubRedirectURI)
	}
	app := githubTestApp(t, github)
	var err error
	app.password, err = loadPasswordAuth()
	if err != nil {
		t.Fatal(err)
	}
	return app
}

func loginTestHandler(app *application) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", app.home)
	app.mountLogin(mux)
	return securityHeaders(mux)
}

func requestLoginForm(t *testing.T, handler http.Handler) (*httptest.ResponseRecorder, *http.Cookie) {
	t.Helper()
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/login", nil))
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("unexpected login form response: %d", w.Code)
	}
	for _, cookie := range w.Result().Cookies() {
		if cookie.Name == loginCSRFCookie && cookie.Secure && cookie.HttpOnly && cookie.Path == "/" &&
			cookie.SameSite == http.SameSiteStrictMode && cookie.MaxAge > 0 &&
			strings.Contains(w.Body.String(), `name="csrf" value="`+cookie.Value+`"`) {
			return w, cookie
		}
	}
	t.Fatal("login form does not have a matching protected CSRF cookie")
	return nil, nil
}

func submitPasswordLogin(handler http.Handler, peer, forwarded, username, password, csrf string, cookie *http.Cookie) *httptest.ResponseRecorder {
	form := url.Values{"username": {username}, "password": {password}, "csrf": {csrf}}
	r := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("X-Forwarded-For", forwarded)
	r.RemoteAddr = peer
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	return w
}

func TestPasswordLoginRequiresCSRFAndCreatesExistingSecureSession(t *testing.T) {
	app := passwordTestApp(t, false)
	handler := loginTestHandler(app)
	home := httptest.NewRecorder()
	handler.ServeHTTP(home, httptest.NewRequest(http.MethodGet, "/", nil))
	if home.Code != http.StatusSeeOther || home.Header().Get("Location") != "/login" {
		t.Fatal("password-only admin entry must lead to the login form")
	}
	form, cookie := requestLoginForm(t, handler)
	if !strings.Contains(form.Body.String(), `type="password"`) ||
		strings.Contains(form.Body.String(), `href="/auth/github"`) {
		t.Fatal("password-only login screen exposes a wrong authentication method")
	}
	for _, path := range []string{"/auth/github", githubCallbackPath} {
		disabled := httptest.NewRecorder()
		handler.ServeHTTP(disabled, httptest.NewRequest(http.MethodGet, path, nil))
		if disabled.Code != http.StatusNotFound {
			t.Fatal("disabled GitHub route remains available")
		}
	}
	const peer = "192.0.2.12:4444"
	for _, test := range []struct {
		cookie *http.Cookie
		token  string
	}{
		{nil, cookie.Value},
		{cookie, "different-token"},
	} {
		blocked := submitPasswordLogin(handler, peer, "", "admin", fixtureAdminPassword, test.token, test.cookie)
		if blocked.Code != http.StatusForbidden || len(app.sessions) != 0 {
			t.Fatal("an invalid login CSRF request opened a session")
		}
	}
	rejected := submitPasswordLogin(handler, peer, "", "invalid-name", fixtureAdminPassword, cookie.Value, cookie)
	if rejected.Code != http.StatusUnauthorized || len(app.sessions) != 0 ||
		strings.Contains(rejected.Body.String(), fixtureAdminPassword) {
		t.Fatal("login with a wrong username was accepted or reflected credentials")
	}
	success := submitPasswordLogin(handler, peer, "", "admin", fixtureAdminPassword, cookie.Value, cookie)
	if success.Code != http.StatusSeeOther || success.Header().Get("Location") != "/" {
		t.Fatalf("valid password login returned %d", success.Code)
	}
	for _, sessionCookie := range success.Result().Cookies() {
		if sessionCookie.Name == "__Host-telemt-admin" && sessionCookie.Secure && sessionCookie.HttpOnly &&
			sessionCookie.Path == "/" && sessionCookie.SameSite == http.SameSiteLaxMode {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.AddCookie(sessionCookie)
			if session, ok := app.sessionFor(r); ok && session.csrf != "" {
				return
			}
		}
	}
	t.Fatal("password login did not issue a valid secure admin session")
}

func TestBothMethodsAppearAndGitHubOnlyBlocksPasswordPosts(t *testing.T) {
	app := passwordTestApp(t, true)
	handler := loginTestHandler(app)
	form, _ := requestLoginForm(t, handler)
	if !strings.Contains(form.Body.String(), `type="password"`) ||
		!strings.Contains(form.Body.String(), `href="/auth/github"`) {
		t.Fatal("both login methods must appear on the login screen")
	}
	app.password = nil
	handler = loginTestHandler(app)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/login", nil))
	if response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GitHub-only mode did not disable password login: %d", response.Code)
	}
}

func TestPasswordLoginLimitsFailuresBySocketPeerAndConcurrentHashing(t *testing.T) {
	app := passwordTestApp(t, false)
	handler := loginTestHandler(app)
	_, cookie := requestLoginForm(t, handler)
	const peer = "192.0.2.20:4444"
	// A reverse proxy header cannot supply a different rate-limit identity.
	for attempt := 0; attempt < loginFailureLimit; attempt++ {
		response := submitPasswordLogin(handler, peer, "192.0.2.50", "admin", "known wrong passphrase", cookie.Value, cookie)
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("password guess returned %d", response.Code)
		}
	}
	limited := submitPasswordLogin(handler, peer, "192.0.2.51", "admin", fixtureAdminPassword, cookie.Value, cookie)
	if limited.Code != http.StatusTooManyRequests || limited.Header().Get("Retry-After") == "" {
		t.Fatal("changing the forwarding header bypassed the limit")
	}
	for range loginConcurrency {
		app.password.checks <- struct{}{}
	}
	busy := submitPasswordLogin(handler, "192.0.2.22:4444", "", "admin", fixtureAdminPassword, cookie.Value, cookie)
	if busy.Code != http.StatusTooManyRequests || len(app.sessions) != 0 {
		t.Fatal("the overload cap did not block an additional hash check")
	}
	for range loginConcurrency {
		<-app.password.checks
	}
	success := submitPasswordLogin(handler, "192.0.2.22:4444", "", "admin", fixtureAdminPassword, cookie.Value, cookie)
	if success.Code != http.StatusSeeOther {
		t.Fatal("a different peer could not log in after capacity returned")
	}
}

func TestRuntimeRejectsAllLoginMethodsOff(t *testing.T) {
	validTestEnvironment(t)
	t.Setenv("NX_OPT_ENABLE_PASSWORD", "false")
	t.Setenv("NX_OPT_ENABLE_GITHUB", "false")
	_, err := loadRuntimeConfig()
	if err == nil || !strings.Contains(err.Error(), "login") {
		t.Fatal("configuration with no login method must fail before starting")
	}
}
