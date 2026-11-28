package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/nx-panel/addon-kit/web"
)

type runtimeConfig struct {
	bind        string
	httpsMode   string
	publicHost  string
	timeZone    *time.Location
	github      *githubOAuth
	password    *passwordAuth
	telemt      *telemtClient
	webUpstream *url.URL
	acme        acmeOptions
}

const (
	managedTelemtMode  = "new"
	existingTelemtMode = "existing"
	managedWebPort     = 443
)

func optionOr(name, defaultValue string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return defaultValue
}

func portNumber(value string) (int, error) {
	if value == "" || strings.Trim(value, "0123456789") != "" {
		return 0, errors.New("expected a TCP port between 1 and 65535")
	}
	port, err := strconv.ParseUint(value, 10, 16)
	if err != nil || port == 0 {
		return 0, errors.New("expected a TCP port between 1 and 65535")
	}
	return int(port), nil
}

func adminOrigin(raw string) (*url.URL, error) {
	invalid := errors.New("NX_OPT_PUBLIC_URL must be an HTTPS origin without a path, query string or fragment")
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.User != nil || parsed.RawQuery != "" ||
		parsed.ForceQuery || strings.Contains(raw, "#") || (parsed.Path != "" && parsed.Path != "/") ||
		parsed.RawPath != "" || strings.HasSuffix(parsed.Host, ":") {
		return nil, invalid
	}
	host := strings.ToLower(parsed.Hostname())
	if !validWebHostname(host) {
		return nil, invalid
	}
	if value := parsed.Port(); value != "" {
		port, err := portNumber(value)
		if err != nil {
			return nil, invalid
		}
		host = net.JoinHostPort(host, strconv.Itoa(port))
	}
	return &url.URL{Scheme: "https", Host: host}, nil
}

func loopbackHTTPOrigin(raw string) (*url.URL, error) {
	invalid := errors.New("expected a loopback HTTP origin with an explicit port")
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || !net.ParseIP(u.Hostname()).IsLoopback() ||
		(u.Path != "" && u.Path != "/") || u.RawPath != "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "#") {
		return nil, invalid
	}
	if _, err := portNumber(u.Port()); err != nil {
		return nil, invalid
	}
	u.Path = ""
	return u, nil
}

func managedWebHost(adminHost string) (string, error) {
	switch optionOr("NX_OPT_TELEMT_MODE", existingTelemtMode) {
	case existingTelemtMode:
		return "", nil
	case managedTelemtMode:
		host := strings.ToLower(os.Getenv("NX_OPT_WEB_HOST"))
		if !validWebHostname(host) || host == adminHost {
			return "", errors.New("managed Telemt requires an NX_OPT_WEB_HOST DNS hostname different from the admin hostname")
		}
		return host, nil
	default:
		return "", errors.New("NX_OPT_TELEMT_MODE must be existing or new")
	}
}

func credential(name string) (string, error) {
	dir := os.Getenv("CREDENTIALS_DIRECTORY")
	if dir == "" {
		return "", errors.New("systemd credentials directory is missing")
	}
	file, err := os.Open(filepath.Join(dir, name))
	if err != nil {
		return "", fmt.Errorf("required credential %s is missing", name)
	}
	defer file.Close()
	const limit = 4096
	raw, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || len(raw) > limit || len(bytes.TrimSpace(raw)) == 0 {
		return "", fmt.Errorf("required credential %s is empty or invalid", name)
	}
	return strings.TrimSpace(string(raw)), nil
}

func loadGitHubOAuth(redirectURI string) (*githubOAuth, error) {
	raw, err := credential("github_oauth")
	if err != nil {
		return nil, err
	}
	var credentials struct {
		ClientID      string `json:"clientId"`
		ClientSecret  string `json:"clientSecret"`
		AllowedUserID int64  `json:"allowedUserId"`
	}
	if json.Unmarshal([]byte(raw), &credentials) != nil ||
		strings.TrimSpace(credentials.ClientID) == "" || strings.TrimSpace(credentials.ClientSecret) == "" || credentials.AllowedUserID <= 0 {
		return nil, errors.New("GitHub OAuth credential is invalid")
	}
	return newGitHubOAuth(credentials.ClientID, credentials.ClientSecret, credentials.AllowedUserID, redirectURI), nil
}

func loadRuntimeConfig() (runtimeConfig, error) {
	var config runtimeConfig
	origin, err := adminOrigin(os.Getenv("NX_OPT_PUBLIC_URL"))
	if err != nil {
		return config, err
	}
	port, err := portNumber(optionOr("NX_OPT_PORT", "8090"))
	if err != nil {
		return config, fmt.Errorf("NX_OPT_PORT: %w", err)
	}
	httpsMode := optionOr("NX_OPT_HTTPS", web.HTTPSOff)
	defaultAddress := "127.0.0.1"
	switch httpsMode {
	case web.HTTPSOff:
	case web.HTTPSPanel, web.HTTPSACMEHTTP:
		publicPort := origin.Port()
		if publicPort == "" {
			publicPort = "443"
		}
		if publicPort != strconv.Itoa(port) {
			return config, errors.New("NX_OPT_PUBLIC_URL port must match NX_OPT_PORT when the addon serves HTTPS")
		}
		defaultAddress = "0.0.0.0"
	default:
		return config, errors.New("NX_OPT_HTTPS must be panel, acme-http or off")
	}
	address, err := netip.ParseAddr(optionOr("NX_OPT_LISTEN", defaultAddress))
	if err != nil || address.Zone() != "" {
		return config, errors.New("NX_OPT_LISTEN must be an IP address without a port")
	}
	if httpsMode == web.HTTPSOff && !address.IsLoopback() {
		return config, errors.New("NX_OPT_LISTEN must be a loopback address when NX_OPT_HTTPS is off")
	}
	webHost, err := managedWebHost(origin.Hostname())
	if err != nil {
		return config, err
	}
	var acmeConfig acmeOptions
	if httpsMode == web.HTTPSACMEHTTP {
		if webHost == "" || port == 80 {
			return config, errors.New("acme-http requires managed Telemt and an admin port other than TCP 80")
		}
		acmeConfig, err = loadACMEOptions()
		if err != nil {
			return config, err
		}
	}
	var webUpstream *url.URL
	if webHost != "" {
		if httpsMode == web.HTTPSOff || port == managedWebPort {
			return config, errors.New("managed Telemt requires panel or acme-http HTTPS and an admin port other than TCP 443")
		}
		webUpstream, err = loopbackHTTPOrigin(os.Getenv("NX_OPT_TELEMT_WEB_UPSTREAM"))
		if err != nil || webUpstream.Hostname() != "127.0.0.1" {
			return config, errors.New("NX_OPT_TELEMT_WEB_UPSTREAM must be an HTTP origin on 127.0.0.1 with an explicit port")
		}
	}
	timeZone, err := time.LoadLocation(optionOr("NX_OPT_TIME_ZONE", "UTC"))
	if err != nil || timeZone == time.Local {
		return config, errors.New("NX_OPT_TIME_ZONE must be an IANA time zone such as UTC or Europe/Paris")
	}
	passwordEnabled, githubEnabled, err := loginMethods()
	if err != nil {
		return config, err
	}
	var password *passwordAuth
	if passwordEnabled {
		password, err = loadPasswordAuth()
		if err != nil {
			return config, err
		}
	}
	var github *githubOAuth
	if githubEnabled {
		github, err = loadGitHubOAuth(origin.String() + githubCallbackPath)
		if err != nil {
			return config, err
		}
	}
	key, err := credential("telemt_auth")
	if err != nil {
		return config, err
	}
	telemt := newTelemt(os.Getenv("NX_OPT_TELEMT_API_URL"), key, os.Getenv("NX_OPT_WEB_HOST"))
	if telemt.configErr != nil {
		return config, telemt.configErr
	}
	if webUpstream != nil {
		control, err := loopbackHTTPOrigin(telemt.baseURL)
		if err != nil {
			return config, err
		}
		controlPort, _ := portNumber(control.Port())
		webPort, _ := portNumber(webUpstream.Port())
		if webPort == controlPort {
			return config, errors.New("the managed Telemt WEB upstream and Control API must use different ports")
		}
	}
	return runtimeConfig{
		bind: net.JoinHostPort(address.String(), strconv.Itoa(port)), timeZone: timeZone,
		httpsMode: httpsMode, publicHost: origin.Hostname(),
		github: github, password: password, telemt: telemt, webUpstream: webUpstream, acme: acmeConfig,
	}, nil
}
