package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

type telemtProfile struct {
	Name         string
	Enabled      bool
	Managed      bool
	ExistingLink bool
	TotalOctets  uint64
}

type apiUser struct {
	Username    string `json:"username"`
	Enabled     bool   `json:"enabled"`
	InRuntime   bool   `json:"in_runtime"`
	TotalOctets uint64 `json:"total_octets"`
	Links       struct {
		Secure []string `json:"secure"`
	} `json:"links"`
}

type webConfig struct {
	Enabled bool                         `json:"enabled"`
	Vhosts  []map[string]json.RawMessage `json:"vhosts"`
}

type telemtClient struct {
	baseURL    string
	authHeader string
	webHost    string
	client     *http.Client
	configErr  error
	mutations  sync.Mutex
	pending    map[string]string
}

var managedNamePattern = regexp.MustCompile(`^nx-[a-z0-9][a-z0-9_-]{0,47}$`)
var ddSecretPattern = regexp.MustCompile(`^dd[0-9a-f]{32}$`)
var apiErrorCodePattern = regexp.MustCompile(`^[a-z_]{1,48}$`)

func newTelemt(baseURL, authHeader, webHost string) *telemtClient {
	client := &telemtClient{
		baseURL: strings.TrimSuffix(baseURL, "/"), authHeader: authHeader,
		webHost: strings.ToLower(webHost), pending: make(map[string]string),
		client: &http.Client{
			Timeout: 7 * time.Second,
			Transport: &http.Transport{
				DialContext:     (&net.Dialer{Timeout: 3 * time.Second}).DialContext,
				IdleConnTimeout: 30 * time.Second,
			},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	if _, err := loopbackHTTPOrigin(baseURL); err != nil {
		client.configErr = errors.New("NX_OPT_TELEMT_API_URL must be a loopback HTTP origin with an explicit port")
	} else if strings.TrimSpace(authHeader) == "" || strings.IndexFunc(authHeader, func(r rune) bool { return r < ' ' || r == 127 }) >= 0 {
		client.configErr = errors.New("telemt_auth must contain a single Authorization header value")
	}
	if !validWebHostname(client.webHost) {
		client.configErr = errors.New("NX_OPT_WEB_HOST must be a Telegram WEB DNS hostname without a port")
	}
	return client
}

func validWebHostname(host string) bool {
	if len(host) > 253 || !strings.Contains(host, ".") || net.ParseIP(host) != nil {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if c != '-' && (c < 'a' || c > 'z') && (c < '0' || c > '9') {
				return false
			}
		}
	}
	return true
}

type telemtAPIError struct {
	Status int
	Code   string
}

func (e *telemtAPIError) Error() string {
	return fmt.Sprintf("Telemt API HTTP %d (%s)", e.Status, e.Code)
}

func apiStatus(err error, status int, code string) bool {
	var failure *telemtAPIError
	return errors.As(err, &failure) && failure.Status == status && (code == "" || failure.Code == code)
}

func (c *telemtClient) request(ctx context.Context, method, path, revision string, payload, result any) (string, error) {
	if c.configErr != nil {
		return "", c.configErr
	}
	var body io.Reader
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return "", errors.New("Could not encode Telemt request")
		}
		body = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return "", errors.New("Could not build Telemt request")
	}
	req.Header.Set("Authorization", c.authHeader)
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if revision != "" {
		req.Header.Set("If-Match", revision)
	}
	res, err := c.client.Do(req)
	if err != nil {
		return "", errors.New("Telemt API is unavailable")
	}
	defer res.Body.Close()
	var envelope struct {
		OK       bool            `json:"ok"`
		Data     json.RawMessage `json:"data"`
		Revision string          `json:"revision"`
		Error    struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	const responseLimit = 4 << 20
	content, err := io.ReadAll(io.LimitReader(res.Body, responseLimit+1))
	if err != nil || len(content) > responseLimit {
		return "", errors.New("Could not read Telemt response")
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		_ = json.Unmarshal(content, &envelope)
		code := envelope.Error.Code
		if !apiErrorCodePattern.MatchString(code) {
			code = "request_failed"
		}
		return "", &telemtAPIError{Status: res.StatusCode, Code: code}
	}
	if json.Unmarshal(content, &envelope) != nil || !envelope.OK || envelope.Revision == "" ||
		(result != nil && json.Unmarshal(envelope.Data, result) != nil) {
		return "", errors.New("Unexpected Telemt response")
	}
	return envelope.Revision, nil
}

func (c *telemtClient) checkHealth(ctx context.Context) error {
	if err := c.checkWriteAccess(ctx); err != nil {
		return err
	}
	if _, err := c.List(ctx); err != nil {
		return errors.New("Telemt API unavailable")
	}
	return nil
}

func (c *telemtClient) checkWriteAccess(ctx context.Context) error {
	var health struct {
		ReadOnly *bool `json:"read_only"`
	}
	if _, err := c.request(ctx, http.MethodGet, "/v1/health", "", nil, &health); err != nil {
		return errors.New("Telemt API health could not be verified")
	}
	if health.ReadOnly == nil {
		return errors.New("Telemt API read-only status is unavailable")
	}
	if *health.ReadOnly {
		return errors.New("Telemt API is read-only")
	}
	return nil
}

func (c *telemtClient) config(ctx context.Context) (webConfig, string, error) {
	var config struct {
		Web webConfig `json:"web"`
	}
	revision, err := c.request(ctx, http.MethodGet, "/v1/config", "", nil, &config)
	return config.Web, revision, err
}

func (c *telemtClient) user(ctx context.Context, name string) (apiUser, string, error) {
	var user apiUser
	revision, err := c.request(ctx, http.MethodGet, "/v1/users/"+url.PathEscape(name), "", nil, &user)
	if err == nil && user.Username != name {
		return apiUser{}, "", errors.New("Unexpected Telemt user")
	}
	return user, revision, err
}

func (c *telemtClient) vhost(web webConfig) (map[string]json.RawMessage, []json.RawMessage, error) {
	var target map[string]json.RawMessage
	for _, item := range web.Vhosts {
		var host string
		if value := item["host"]; len(value) != 0 {
			_ = json.Unmarshal(value, &host)
		}
		if !strings.EqualFold(host, c.webHost) {
			continue
		}
		if target != nil {
			return nil, nil, errors.New("Duplicate Telegram WEB hostname")
		}
		target = item
	}
	if target == nil || !web.Enabled {
		return nil, nil, errors.New("Configured Telegram WEB host is unavailable")
	}
	var basePath string
	if value := target["base_path"]; len(value) != 0 && json.Unmarshal(value, &basePath) != nil {
		return nil, nil, errors.New("Invalid Telegram WEB path")
	}
	if basePath != "" {
		return nil, nil, errors.New("This addon requires a root Telegram WEB host")
	}
	var profiles []json.RawMessage
	if value := target["profiles"]; len(value) != 0 && json.Unmarshal(value, &profiles) != nil {
		return nil, nil, errors.New("Invalid Telegram WEB profiles")
	}
	return target, profiles, nil
}

func profileNames(profiles []json.RawMessage) (map[string]string, error) {
	names := make(map[string]string, len(profiles))
	for _, raw := range profiles {
		var profile struct {
			User       string `json:"user"`
			SecretMode string `json:"secret_mode"`
		}
		if json.Unmarshal(raw, &profile) != nil || profile.User == "" {
			return nil, errors.New("Invalid Telegram WEB profile")
		}
		if _, exists := names[profile.User]; exists {
			return nil, errors.New("Duplicate Telegram WEB profile")
		}
		names[profile.User] = profile.SecretMode
	}
	return names, nil
}

func (c *telemtClient) profilesOnOtherHosts(web webConfig) (map[string]bool, error) {
	other := make(map[string]bool)
	for _, vhost := range web.Vhosts {
		var host string
		_ = json.Unmarshal(vhost["host"], &host)
		if strings.EqualFold(host, c.webHost) || len(vhost["profiles"]) == 0 {
			continue
		}
		var profiles []json.RawMessage
		if err := json.Unmarshal(vhost["profiles"], &profiles); err != nil {
			return nil, errors.New("Invalid profiles on another Telegram WEB host")
		}
		names, err := profileNames(profiles)
		if err != nil {
			return nil, err
		}
		for name := range names {
			other[name] = true
		}
	}
	return other, nil
}

func compatibleSecretMode(mode string) bool {
	return mode == "dd" || mode == "plain"
}

func (c *telemtClient) List(ctx context.Context) ([]telemtProfile, error) {
	web, _, err := c.config(ctx)
	if err != nil {
		return nil, err
	}
	_, profiles, err := c.vhost(web)
	if err != nil {
		return nil, err
	}
	names, err := profileNames(profiles)
	if err != nil {
		return nil, err
	}
	other, err := c.profilesOnOtherHosts(web)
	if err != nil {
		return nil, err
	}
	var users []apiUser
	if _, err := c.request(ctx, http.MethodGet, "/v1/users", "", nil, &users); err != nil {
		return nil, err
	}
	result := make([]telemtProfile, 0, len(users))
	for _, user := range users {
		mode, onWebHost := names[user.Username]
		if onWebHost {
			active := user.Enabled && user.InRuntime
			result = append(result, telemtProfile{
				Name: user.Username, Enabled: active, Managed: managedNamePattern.MatchString(user.Username) && !other[user.Username],
				ExistingLink: compatibleSecretMode(mode) && active,
				TotalOctets:  user.TotalOctets,
			})
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result, nil
}

func (c *telemtClient) webSessionCounts(ctx context.Context) (map[string]int, error) {
	query := url.Values{"host": {c.webHost}, "limit": {"200"}}
	var data struct {
		Sessions []struct {
			User    string `json:"user"`
			State   string `json:"state"`
			Streams int    `json:"streams"`
		} `json:"sessions"`
		NextCursor      string   `json:"next_cursor"`
		ScanTruncated   bool     `json:"scan_truncated"`
		PartialSessions int      `json:"partial_sessions"`
		Partial         []string `json:"partial"`
	}
	if _, err := c.request(ctx, http.MethodGet, "/v1/runtime/web/sessions?"+query.Encode(), "", nil, &data); err != nil {
		return nil, err
	}
	if data.Sessions == nil || data.NextCursor != "" || data.ScanTruncated || data.PartialSessions > 0 || len(data.Partial) > 0 {
		return nil, errors.New("Incomplete Telegram WEB session snapshot")
	}
	counts := make(map[string]int)
	for _, item := range data.Sessions {
		switch item.State {
		case "healthy", "committed":
			counts[item.User]++
		case "provisional", "replacing":
			if item.Streams > 0 {
				counts[item.User]++
			}
		}
	}
	return counts, nil
}

func secureLinkSecret(raw string) string {
	link, err := url.Parse(raw)
	if err != nil || link.Scheme != "tg" || link.Host != "proxy" {
		return ""
	}
	values, err := url.ParseQuery(link.RawQuery)
	if err != nil || len(values["secret"]) != 1 || !ddSecretPattern.MatchString(values.Get("secret")) {
		return ""
	}
	return values.Get("secret")
}

func (c *telemtClient) webLink(credential string) string {
	return "tg://webproxy?server=" + url.QueryEscape(c.webHost) + "&secret=" + url.QueryEscape(credential)
}

func (c *telemtClient) ProfileLink(ctx context.Context, name string) (string, error) {
	web, revision, err := c.config(ctx)
	if err != nil {
		return "", err
	}
	_, profiles, err := c.vhost(web)
	if err != nil {
		return "", err
	}
	names, err := profileNames(profiles)
	if err != nil {
		return "", err
	}
	mode := names[name]
	if !compatibleSecretMode(mode) {
		return "", errors.New("The profile has no compatible WEB configuration")
	}
	user, userRevision, err := c.user(ctx, name)
	if err != nil {
		return "", err
	}
	if revision != userRevision || !user.Enabled || !user.InRuntime {
		return "", errors.New("The WEB profile is not active or configuration changed")
	}
	var credential string
	for _, raw := range user.Links.Secure {
		if secret := secureLinkSecret(raw); secret != "" {
			if credential != "" && credential != secret {
				return "", errors.New("Telemt returned conflicting credentials")
			}
			credential = secret
		}
	}
	if credential == "" {
		return "", errors.New("Telemt did not return a compatible credential")
	}
	if mode == "plain" {
		credential = strings.TrimPrefix(credential, "dd")
	}
	return c.webLink(credential), nil
}

func sameCredential(user apiUser, secret string) bool {
	for _, raw := range user.Links.Secure {
		if subtle.ConstantTimeCompare([]byte(secureLinkSecret(raw)), []byte("dd"+secret)) == 1 {
			return true
		}
	}
	return false
}

func (c *telemtClient) createDisabled(ctx context.Context, name string) (string, error) {
	user, _, err := c.user(ctx, name)
	if err == nil {
		secret := c.pending[name]
		if secret != "" && !user.Enabled && sameCredential(user, secret) {
			return secret, nil
		}
		return "", errors.New("This Telemt name is already in use. Choose a new name")
	}
	if !apiStatus(err, http.StatusNotFound, "") {
		return "", err
	}

	web, revision, err := c.config(ctx)
	if err != nil {
		return "", err
	}
	_, profiles, err := c.vhost(web)
	if err != nil {
		return "", err
	}
	names, err := profileNames(profiles)
	if err != nil {
		return "", err
	}
	if _, exists := names[name]; exists {
		return "", errors.New("This WEB profile is already in use. Choose a new name")
	}

	secret := c.pending[name]
	if secret == "" {
		if len(c.pending) >= 64 {
			return "", errors.New("Too many incomplete Telemt requests")
		}
		var random [16]byte
		if _, err := rand.Read(random[:]); err != nil {
			return "", errors.New("Could not generate a Telemt credential")
		}
		secret = hex.EncodeToString(random[:])
		c.pending[name] = secret
	}
	var created struct {
		User   apiUser `json:"user"`
		Secret string  `json:"secret"`
	}
	_, err = c.request(ctx, http.MethodPost, "/v1/users", revision,
		map[string]any{"username": name, "secret": secret, "enabled": false}, &created)
	if err != nil {
		if apiStatus(err, http.StatusConflict, "user_exists") {
			delete(c.pending, name)
			return "", errors.New("This Telemt name is already in use. Choose a new name")
		}
		return "", err
	}
	if created.User.Username != name || created.User.Enabled ||
		subtle.ConstantTimeCompare([]byte(created.Secret), []byte(secret)) != 1 {
		return "", errors.New("Could not confirm the new disabled Telemt credential")
	}
	return secret, nil
}

func (c *telemtClient) attachProfile(ctx context.Context, name, secret string) error {
	for attempt := 0; attempt < 3; attempt++ {
		user, userRevision, err := c.user(ctx, name)
		if err != nil {
			return err
		}
		if user.Enabled || !sameCredential(user, secret) {
			return errors.New("Could not verify ownership of the disabled Telemt user")
		}
		web, revision, err := c.config(ctx)
		if err != nil {
			return err
		}
		if revision != userRevision {
			continue
		}
		target, profiles, err := c.vhost(web)
		if err != nil {
			return err
		}
		names, err := profileNames(profiles)
		if err != nil {
			return err
		}
		if mode, exists := names[name]; exists {
			if mode != "dd" {
				return errors.New("Existing WEB profile has an incompatible secret mode")
			}
			return nil
		}
		profile, _ := json.Marshal(map[string]any{
			"user": name, "secret_mode": "dd", "max_sessions": 4,
			"max_streams": 64, "max_streams_per_session": 32,
		})
		target["profiles"], err = json.Marshal(append(profiles, profile))
		if err != nil {
			return errors.New("Could not encode Telegram WEB profiles")
		}
		// The watcher applies WEB profile edits in place, preserving existing live sessions.
		_, err = c.request(ctx, http.MethodPatch, "/v1/config", revision,
			map[string]any{"web": map[string]any{"vhosts": web.Vhosts}}, nil)
		if !apiStatus(err, http.StatusConflict, "revision_conflict") {
			return err
		}
	}
	return errors.New("Telemt configuration changed concurrently. Retry with the same name")
}

func (c *telemtClient) readyRevision(ctx context.Context, name, secret string) (string, error) {
	for {
		var state struct {
			Current    bool   `json:"runtime_sample_current"`
			Desired    string `json:"desired_status"`
			Comparison struct {
				Status string `json:"status"`
			} `json:"comparison"`
		}
		stateRevision, err := c.request(ctx, http.MethodGet, "/v1/config/state?sections=web", "", nil, &state)
		if err != nil && !apiStatus(err, http.StatusConflict, "runtime_conflict") {
			return "", err
		}
		if err == nil && state.Current && state.Desired == "valid" && state.Comparison.Status == "published_match" {
			web, revision, err := c.config(ctx)
			if err != nil {
				return "", err
			}
			if revision == stateRevision {
				_, profiles, err := c.vhost(web)
				if err != nil {
					return "", err
				}
				names, err := profileNames(profiles)
				if err != nil {
					return "", err
				}
				if names[name] != "dd" {
					return "", errors.New("The requested WEB profile is missing from published configuration")
				}
				user, userRevision, err := c.user(ctx, name)
				if err != nil {
					return "", err
				}
				if userRevision == revision {
					if !sameCredential(user, secret) {
						return "", errors.New("The pending Telemt credential changed")
					}
					if user.InRuntime {
						return revision, nil
					}
				}
			}
		}
		select {
		case <-ctx.Done():
			return "", errors.New("Timed out waiting for Telemt to publish the WEB profile")
		case <-time.After(350 * time.Millisecond):
		}
	}
}

func (c *telemtClient) restoreDisabled(name, secret string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	user, revision, err := c.user(ctx, name)
	if err != nil || !sameCredential(user, secret) {
		return false
	}
	if !user.Enabled {
		return true
	}
	var disabled apiUser
	_, err = c.request(ctx, http.MethodPost, "/v1/users/"+url.PathEscape(name)+"/disable", revision, nil, &disabled)
	return err == nil && disabled.Username == name && !disabled.Enabled
}

func (c *telemtClient) Issue(ctx context.Context, name string) (string, error) {
	if !managedNamePattern.MatchString(name) {
		return "", errors.New("Use a name starting with nx- and lowercase letters, digits, underscores or hyphens")
	}
	c.mutations.Lock()
	defer c.mutations.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 22*time.Second)
	defer cancel()
	secret, err := c.createDisabled(ctx, name)
	if err != nil {
		return "", err
	}
	if err := c.attachProfile(ctx, name, secret); err != nil {
		return "", fmt.Errorf("Telemt user was staged disabled: %w", err)
	}
	revision, err := c.readyRevision(ctx, name, secret)
	if err != nil {
		return "", fmt.Errorf("Telemt user remains disabled: %w", err)
	}
	var result apiUser
	_, err = c.request(ctx, http.MethodPost, "/v1/users/"+url.PathEscape(name)+"/enable", revision, nil, &result)
	if err == nil && result.Username == name && result.Enabled && result.InRuntime &&
		sameCredential(result, secret) {
		delete(c.pending, name)
		return c.webLink("dd" + secret), nil
	}
	if c.restoreDisabled(name, secret) {
		return "", errors.New("Could not confirm activation. The Telemt user is disabled")
	}
	return "", errors.New("Activation could not be verified. Check or disable the user before retrying")
}

func (c *telemtClient) Disable(ctx context.Context, name string) error {
	if !managedNamePattern.MatchString(name) {
		return errors.New("This Telemt profile is protected")
	}
	c.mutations.Lock()
	defer c.mutations.Unlock()
	for attempt := 0; attempt < 3; attempt++ {
		web, configRevision, err := c.config(ctx)
		if err != nil {
			return err
		}
		_, profiles, err := c.vhost(web)
		if err != nil {
			return err
		}
		names, err := profileNames(profiles)
		if err != nil {
			return err
		}
		other, err := c.profilesOnOtherHosts(web)
		if err != nil {
			return err
		}
		if _, configured := names[name]; !configured || other[name] {
			return errors.New("This Telemt profile is outside the addon's managed WEB host")
		}
		user, revision, err := c.user(ctx, name)
		if err != nil {
			return err
		}
		if configRevision != revision {
			continue
		}
		if !user.Enabled {
			delete(c.pending, name)
			return nil
		}
		var result apiUser
		_, err = c.request(ctx, http.MethodPost, "/v1/users/"+url.PathEscape(name)+"/disable", revision, nil, &result)
		if apiStatus(err, http.StatusConflict, "revision_conflict") {
			continue
		}
		if err != nil {
			return err
		}
		if result.Username != name || result.Enabled {
			return errors.New("Could not verify that Telemt disabled the profile")
		}
		delete(c.pending, name)
		return nil
	}
	return errors.New("Telemt configuration changed concurrently. Retry disabling the profile")
}
