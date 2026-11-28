package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"
)

const testGitHubRedirectURI = "https://admin.example.org:9443" + githubCallbackPath

func githubTestApp(t *testing.T, github *githubOAuth) *application {
	t.Helper()
	pages, err := template.ParseFS(assets, "templates/*.html")
	if err != nil {
		t.Fatal(err)
	}
	return &application{github: github, pages: pages, sessions: make(map[string]session)}
}

func startGitHubTestLogin(t *testing.T, app *application) (*http.Cookie, url.Values) {
	t.Helper()
	w := httptest.NewRecorder()
	app.githubStart(w, httptest.NewRequest(http.MethodGet, "https://admin.example.org:9443/auth/github", nil))
	if w.Code != http.StatusSeeOther {
		t.Fatal("expected a redirect to GitHub")
	}
	location, err := url.Parse(w.Header().Get("Location"))
	if err != nil || location.Host != "github.com" {
		t.Fatal("authorization did not go to GitHub")
	}
	query := location.Query()
	for _, cookie := range w.Result().Cookies() {
		if cookie.Name == githubOAuthCookie {
			if !cookie.Secure || !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode ||
				cookie.Path != "/" || cookie.Domain != "" || cookie.Value != query.Get("state") {
				t.Fatal("GitHub state cookie was not securely bound to the request")
			}
			return cookie, query
		}
	}
	t.Fatal("missing GitHub state cookie")
	return nil, nil
}

func githubTestCallback(app *application, cookie *http.Cookie, state string) *httptest.ResponseRecorder {
	uri := testGitHubRedirectURI + "?" + url.Values{"state": {state}, "code": {"test-code"}}.Encode()
	r := httptest.NewRequest(http.MethodGet, uri, nil)
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	app.githubCallback(w, r)
	return w
}

func TestGitHubLoginUsesPKCEAndAllowsOnlyTheConfiguredAccount(t *testing.T) {
	for _, test := range []struct {
		name     string
		identity string
		status   int
	}{
		{"owner", `{"id":1234,"login":"renamed-owner"}`, http.StatusSeeOther},
		{"other-account", `{"id":9876,"login":"pretender"}`, http.StatusForbidden},
	} {
		t.Run(test.name, func(t *testing.T) {
			var tokenRequests atomic.Int32
			verifiers := make(chan string, 1)
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/token":
					tokenRequests.Add(1)
					if r.Method != http.MethodPost || r.ParseForm() != nil || r.Form.Get("code") != "test-code" ||
						r.Form.Get("client_id") != "client" || r.Form.Get("client_secret") != "test-secret" ||
						r.Form.Get("redirect_uri") != testGitHubRedirectURI || r.Form.Get("code_verifier") == "" {
						t.Error("invalid token exchange request")
						http.Error(w, "bad request", http.StatusBadRequest)
						return
					}
					select {
					case verifiers <- r.Form.Get("code_verifier"):
					default:
						t.Error("unexpected repeated token exchange")
					}
					_, _ = w.Write([]byte(`{"access_token":"test-access","token_type":"bearer","scope":""}`))
				case "/user":
					if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer test-access" {
						t.Error("invalid authenticated identity request")
					}
					_, _ = w.Write([]byte(test.identity))
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			github := newGitHubOAuth("client", "test-secret", 1234, testGitHubRedirectURI)
			github.client.Transport = srv.Client().Transport
			github.tokenURL = srv.URL + "/token"
			github.userURL = srv.URL + "/user"
			app := githubTestApp(t, github)
			cookie, query := startGitHubTestLogin(t, app)
			if query.Get("scope") != "" || query.Get("redirect_uri") != testGitHubRedirectURI || query.Get("code_challenge_method") != "S256" {
				t.Fatal("authorization used invalid parameters")
			}
			state := query.Get("state")
			if missingCookie := githubTestCallback(app, nil, state); missingCookie.Code != http.StatusBadRequest {
				t.Fatal("accepted state without its browser cookie")
			}
			if badState := githubTestCallback(app, cookie, state+"wrong"); badState.Code != http.StatusBadRequest {
				t.Fatal("accepted wrong state")
			}
			if tokenRequests.Load() != 0 {
				t.Fatal("exchanged a token for an invalid callback")
			}
			w := githubTestCallback(app, cookie, state)
			if w.Code != test.status {
				t.Fatalf("callback status = %d, want %d", w.Code, test.status)
			}
			if w.Header().Get("Location") != "/" && test.status == http.StatusSeeOther {
				t.Fatal("successful login did not return to the addon root")
			}
			select {
			case verifier := <-verifiers:
				challenge := sha256.Sum256([]byte(verifier))
				if query.Get("code_challenge") != base64.RawURLEncoding.EncodeToString(challenge[:]) {
					t.Fatal("the token exchange did not use the correct PKCE verifier")
				}
			default:
				t.Fatal("the token was not exchanged")
			}
			check := httptest.NewRequest(http.MethodGet, "https://admin.example.org:9443/", nil)
			for _, c := range w.Result().Cookies() {
				if c.Name == sessionCookie {
					check.AddCookie(c)
				}
			}
			if _, loggedIn := app.sessionFor(check); loggedIn != (test.status == http.StatusSeeOther) {
				t.Fatal("unexpected addon session state")
			}
			if replay := githubTestCallback(app, cookie, state); replay.Code != http.StatusBadRequest || tokenRequests.Load() != 1 {
				t.Fatal("replayed authorization state was accepted")
			}
		})
	}
}

func TestGitHubOAuthRejectsExcessScopesAndDoesNotFollowRedirects(t *testing.T) {
	for _, mode := range []string{"token-redirect", "user-redirect", "repository-scope"} {
		t.Run(mode, func(t *testing.T) {
			var identityRequests atomic.Int32
			var redirected atomic.Bool
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/token":
					if mode == "token-redirect" {
						http.Redirect(w, r, "/untrusted", http.StatusTemporaryRedirect)
						return
					}
					scope := ""
					if mode == "repository-scope" {
						scope = "repo,user:email"
					}
					_, _ = w.Write([]byte(`{"access_token":"test-access","token_type":"bearer","scope":"` + scope + `"}`))
				case "/user":
					identityRequests.Add(1)
					if mode == "user-redirect" {
						http.Redirect(w, r, "/untrusted", http.StatusFound)
						return
					}
					_, _ = w.Write([]byte(`{"id":1234}`))
				case "/untrusted":
					redirected.Store(true)
					_, _ = w.Write([]byte(`{"id":1234}`))
				}
			}))
			defer srv.Close()
			github := newGitHubOAuth("client", "test-secret", 1234, testGitHubRedirectURI)
			github.client.Transport = srv.Client().Transport
			github.tokenURL = srv.URL + "/token"
			github.userURL = srv.URL + "/user"
			if _, err := github.identity(context.Background(), "test-code", "test-verifier"); err == nil || redirected.Load() {
				t.Fatal("an untrusted identity response was accepted")
			}
			if mode != "user-redirect" && identityRequests.Load() != 0 {
				t.Fatal("queried GitHub identity with an untrusted token")
			}
		})
	}
}

func TestGitHubStateStoreIsBoundedAndExpires(t *testing.T) {
	github := newGitHubOAuth("client", "test-secret", 1234, testGitHubRedirectURI)
	now := time.Now()
	var original string
	for i := 0; i < githubOAuthLimit; i++ {
		state, _, err := github.begin(now, "")
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			original = state
		}
	}
	if _, _, err := github.begin(now, ""); err == nil {
		t.Fatal("the attempt limit was not enforced")
	}
	newState, _, err := github.begin(now, original)
	if err != nil {
		t.Fatal("a browser could not replace its previous attempt")
	}
	if _, ok := github.consume(now, original); ok {
		t.Fatal("replaced state was still accepted")
	}
	if _, ok := github.consume(now.Add(githubOAuthTTL), newState); ok {
		t.Fatal("expired state was accepted")
	}
	if _, _, err := github.begin(now.Add(githubOAuthTTL), ""); err != nil {
		t.Fatal("expired attempts prevented a new login")
	}
}
