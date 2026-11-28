package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	githubCallbackPath = "/auth/github/callback"
	githubOAuthCookie  = "__Host-telemt-github-oauth"
	githubOAuthTTL     = 10 * time.Minute
	githubOAuthLimit   = 64
)

type githubAttempt struct {
	verifier string
	expires  time.Time
}

type githubOAuth struct {
	clientID      string
	clientSecret  string
	allowedUserID int64
	redirectURI   string
	client        *http.Client
	// Fixed GitHub endpoints in production. Tests replace them with TLS fixtures.
	authorizeURL string
	tokenURL     string
	userURL      string
	mu           sync.Mutex
	attempts     map[string]githubAttempt
}

func newGitHubOAuth(clientID, clientSecret string, allowedUserID int64, redirectURI string) *githubOAuth {
	if clientID == "" || clientSecret == "" || allowedUserID <= 0 {
		return nil
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	return &githubOAuth{
		clientID: clientID, clientSecret: clientSecret, allowedUserID: allowedUserID, redirectURI: redirectURI,
		client: &http.Client{
			Transport:     transport,
			Timeout:       6 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		authorizeURL: "https://github.com/login/oauth/authorize",
		tokenURL:     "https://github.com/login/oauth/access_token",
		userURL:      "https://api.github.com/user",
		attempts:     make(map[string]githubAttempt),
	}
}

func githubStateCookie(w http.ResponseWriter, state string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: githubOAuthCookie, Value: state, Path: "/", MaxAge: maxAge,
		Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode,
	})
}

func (g *githubOAuth) begin(now time.Time, previous string) (string, string, error) {
	var random [64]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", "", err
	}
	state := base64.RawURLEncoding.EncodeToString(random[:32])
	verifier := base64.RawURLEncoding.EncodeToString(random[32:])
	challenge := sha256.Sum256([]byte(verifier))
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.attempts, previous)
	for key, value := range g.attempts {
		if !value.expires.After(now) {
			delete(g.attempts, key)
		}
	}
	if len(g.attempts) >= githubOAuthLimit {
		return "", "", errors.New("too many GitHub sign-in attempts")
	}
	g.attempts[state] = githubAttempt{verifier: verifier, expires: now.Add(githubOAuthTTL)}
	query := url.Values{
		"client_id": {g.clientID}, "redirect_uri": {g.redirectURI},
		"state": {state}, "code_challenge_method": {"S256"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(challenge[:])},
		"scope":          {""}, "allow_signup": {"false"},
	}
	return state, g.authorizeURL + "?" + query.Encode(), nil
}

func (g *githubOAuth) consume(now time.Time, state string) (string, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	attempt, ok := g.attempts[state]
	delete(g.attempts, state)
	if !ok || !attempt.expires.After(now) {
		return "", false
	}
	return attempt.verifier, true
}

func (a *application) githubStart(w http.ResponseWriter, r *http.Request) {
	if a.github == nil {
		http.NotFound(w, r)
		return
	}
	if _, ok := a.sessionFor(r); ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	previous := ""
	if cookie, err := r.Cookie(githubOAuthCookie); err == nil {
		previous = cookie.Value
	}
	state, target, err := a.github.begin(time.Now(), previous)
	if err != nil {
		a.loginPage(w, http.StatusServiceUnavailable, "Не удалось начать вход через GitHub. Попробуй ещё раз чуть позже.")
		return
	}
	githubStateCookie(w, state, int(githubOAuthTTL.Seconds()))
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (a *application) githubCallback(w http.ResponseWriter, r *http.Request) {
	if a.github == nil {
		http.NotFound(w, r)
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	cookie, cookieErr := r.Cookie(githubOAuthCookie)
	if err != nil || cookieErr != nil || len(query["state"]) != 1 || !same(cookie.Value, query.Get("state")) {
		a.loginPage(w, http.StatusBadRequest, "Не удалось подтвердить запрос входа. Начни вход через GitHub заново.")
		return
	}
	githubStateCookie(w, "", -1)
	verifier, ok := a.github.consume(time.Now(), cookie.Value)
	if !ok {
		a.loginPage(w, http.StatusBadRequest, "Запрос входа истёк. Начни вход через GitHub заново.")
		return
	}
	if query.Get("error") != "" {
		a.loginPage(w, http.StatusUnauthorized, "Вход через GitHub не завершён. Попробуй ещё раз.")
		return
	}
	code := query.Get("code")
	if len(query["code"]) != 1 || code == "" || len(code) > 1024 {
		a.loginPage(w, http.StatusBadRequest, "GitHub не передал код входа. Попробуй ещё раз.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	id, err := a.github.identity(ctx, code, verifier)
	if err != nil {
		a.loginPage(w, http.StatusBadGateway, "Не удалось проверить учётную запись GitHub. Попробуй ещё раз.")
		return
	}
	if id != a.github.allowedUserID {
		a.loginPage(w, http.StatusForbidden, "Доступ разрешён только для привязанной учётной записи GitHub.")
		return
	}
	a.signIn(w, r)
}

func (g *githubOAuth) identity(ctx context.Context, code, verifier string) (int64, error) {
	form := url.Values{
		"client_id": {g.clientID}, "client_secret": {g.clientSecret},
		"code": {code}, "redirect_uri": {g.redirectURI}, "code_verifier": {verifier},
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, g.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, errors.New("could not prepare GitHub token request")
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Accept", "application/json")
	var token struct {
		AccessToken string `json:"access_token"`
		Type        string `json:"token_type"`
		Scope       string `json:"scope"`
		Error       string `json:"error"`
	}
	if err := g.githubJSON(request, &token); err != nil || token.Error != "" || token.AccessToken == "" || !strings.EqualFold(token.Type, "bearer") {
		return 0, errors.New("GitHub token exchange failed")
	}
	// GitHub may return offline_access when expiring tokens are enabled.
	// No profile, email or repository scopes are needed for the public user ID.
	for _, scope := range strings.Fields(strings.ReplaceAll(token.Scope, ",", " ")) {
		if scope != "offline_access" {
			return 0, errors.New("GitHub issued a token with unexpected scopes")
		}
	}
	request, err = http.NewRequestWithContext(ctx, http.MethodGet, g.userURL, nil)
	if err != nil {
		return 0, errors.New("could not prepare GitHub identity request")
	}
	request.Header.Set("Authorization", "Bearer "+token.AccessToken)
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("X-GitHub-Api-Version", "2026-03-10")
	request.Header.Set("User-Agent", "Telemt-WEB")
	var user struct {
		ID int64 `json:"id"`
	}
	if err := g.githubJSON(request, &user); err != nil || user.ID <= 0 {
		return 0, errors.New("GitHub identity response was invalid")
	}
	return user.ID, nil
}

func (g *githubOAuth) githubJSON(request *http.Request, data any) error {
	response, err := g.client.Do(request)
	if err != nil {
		return errors.New("GitHub request failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return errors.New("GitHub request was rejected")
	}
	const limit = 256 << 10
	raw, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil || len(raw) > limit || json.Unmarshal(raw, data) != nil {
		return errors.New("GitHub response was invalid")
	}
	return nil
}
