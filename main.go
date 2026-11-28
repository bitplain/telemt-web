package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nx-panel/addon-kit/addon"
	"github.com/nx-panel/addon-kit/auth"
	"github.com/nx-panel/addon-kit/manifest"
	"github.com/nx-panel/addon-kit/web"
	"github.com/skip2/go-qrcode"
)

//go:embed nx-addon.json templates/*.html templates/admin.js
var assets embed.FS

const (
	sessionCookie = "__Host-telemt-admin"
	sessionTTL    = 8 * time.Hour
)

var shortName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

type session struct {
	csrf    string
	expires time.Time
}

type view struct {
	WebHost       string
	TimeZone      string
	CSRF          string
	Rows          []telemtProfile
	Error         string
	IssuedLink    template.URL
	IssuedName    string
	QRCode        template.URL
	Today         string
	ThisMonth     string
	GitHubLogin   bool
	PasswordLogin bool
}

type application struct {
	telemt   *telemtClient
	pages    *template.Template
	mu       sync.Mutex
	sessions map[string]session
	traffic  *trafficHistory
	github   *githubOAuth
	password *passwordAuth
	timeZone *time.Location
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		log.Fatal(err)
	}
}

func run(args []string, out io.Writer) error {
	if len(args) == 1 && args[0] == "hash-password" {
		return hashAdminPassword(os.Stdin, out)
	}
	if len(args) == 1 && args[0] == "version" {
		raw, err := assets.ReadFile("nx-addon.json")
		if err != nil {
			return err
		}
		value, err := manifest.Parse(raw)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, value.Version)
		return err
	}
	if len(args) == 2 && args[0] == "check-certificate" {
		return checkPanelCertificateFile(args[1])
	}
	checkConfig := len(args) == 1 && args[0] == "check-config"
	if len(args) != 0 && !checkConfig {
		return errors.New("usage: telemt-web [check-config|check-certificate FILE|hash-password|version]")
	}
	config, err := loadRuntimeConfig()
	if err != nil {
		return err
	}
	if checkConfig {
		return nil
	}
	return serve(config)
}

func serve(config runtimeConfig) error {
	stateDir := os.Getenv("STATE_DIRECTORY")
	if stateDir == "" {
		return errors.New("systemd state directory is missing")
	}
	pages, err := template.ParseFS(assets, "templates/*.html")
	if err != nil {
		return err
	}
	js, err := assets.ReadFile("templates/admin.js")
	if err != nil {
		return err
	}
	rawManifest, err := assets.ReadFile("nx-addon.json")
	if err != nil {
		return err
	}

	app := &application{
		telemt:   config.telemt,
		pages:    pages,
		github:   config.github,
		password: config.password,
		sessions: make(map[string]session),
		timeZone: config.timeZone,
	}
	if history, err := openTrafficHistory(stateDir); err != nil {
		log.Print("Traffic history could not be opened; existing data was left intact")
	} else {
		app.traffic = history
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go app.telemt.collectTraffic(ctx, history, app.timeZone)
	}
	extension, err := addon.New(addon.Config{
		Manifest: rawManifest,
		DataDir:  stateDir,
		Healthy: func() error {
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			if config.webUpstream != nil {
				if err := app.telemt.checkWriteAccess(ctx); err != nil {
					return err
				}
			}
			if _, err := app.telemt.List(ctx); err != nil {
				return errors.New("Telemt API unavailable")
			}
			return nil
		},
		// The kit's setup logs may include a one-time claim code.
		Logf: func(string, ...any) {},
	}.FromEnv())
	if err != nil {
		return err
	}
	extension.OnEventErr(func(event addon.Event) error {
		if event.Event == "panel.addon_removed" {
			return extension.Forget()
		}
		return nil
	})

	mux := http.NewServeMux()
	extension.Mount(mux)
	mux.HandleFunc("GET /{$}", app.home)
	mux.HandleFunc("GET /profile-stats", app.profileStats)
	app.mountLogin(mux)
	mux.HandleFunc("POST /logout", app.logout)
	mux.HandleFunc("POST /issue", app.issue)
	mux.HandleFunc("POST /existing-link", app.existingLink)
	mux.HandleFunc("POST /disable", app.disable)
	mux.HandleFunc("GET /static/admin.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		_, _ = w.Write(js)
	})
	handler := securityHeaders(mux)
	if config.httpsMode != web.HTTPSOff {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		handler = directHTTPSHandler(handler)
		if config.httpsMode == web.HTTPSACMEHTTP {
			return serveManagedACME(ctx, config, stateDir, handler)
		}
		webHost := ""
		if config.webUpstream != nil {
			webHost = config.telemt.webHost
		}
		listener := panelHTTPS(config.publicHost, webHost, stateDir, extension)
		if config.webUpstream != nil {
			return serveManagedHTTPS(ctx, listener, config, handler)
		}
		return listener.Serve(ctx, config.bind, handler)
	}
	server := &http.Server{
		Addr:              config.bind,
		Handler:           handler,
		ReadHeaderTimeout: 6 * time.Second,
		ReadTimeout:       12 * time.Second,
		WriteTimeout:      55 * time.Second,
		IdleTimeout:       35 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	return server.ListenAndServe()
}

func panelHTTPS(adminHost, webHost, stateDir string, extension *addon.Addon) *web.TLS {
	return &web.TLS{
		Mode: web.HTTPSPanel, Dir: stateDir,
		Panel: panelCertificateSource{source: extension, adminHost: adminHost, webHost: webHost},
		Host:  func() string { return adminHost },
	}
}

// The kit bounds header reads and idle connections. Keep the addon's
// shorter per-request body and response deadlines on the HTTPS listener.
func directHTTPSHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		control := http.NewResponseController(w)
		now := time.Now()
		_ = control.SetReadDeadline(now.Add(12 * time.Second))
		_ = control.SetWriteDeadline(now.Add(55 * time.Second))
		next.ServeHTTP(w, r)
	})
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'unsafe-inline'; img-src data:; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
		next.ServeHTTP(w, r)
	})
}

func setSessionCookie(w http.ResponseWriter, value string, ttl time.Duration) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: value, Path: "/", MaxAge: int(ttl.Seconds()),
		Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode,
	})
}

func (a *application) render(w http.ResponseWriter, status int, page string, data view) {
	if a.telemt != nil {
		data.WebHost = a.telemt.webHost
	}
	var content bytes.Buffer
	if err := a.pages.ExecuteTemplate(&content, page, data); err != nil {
		log.Print("could not render the admin interface")
		http.Error(w, "Ошибка страницы", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = content.WriteTo(w)
}

func (a *application) loginPage(w http.ResponseWriter, status int, message string) {
	data := view{Error: message, GitHubLogin: a.github != nil, PasswordLogin: a.password != nil}
	if data.PasswordLogin {
		data.CSRF = auth.RandomToken()
		setLoginCSRFCookie(w, data.CSRF, int(loginCSRFTTL.Seconds()))
	}
	a.render(w, status, "login.html", data)
}

func (a *application) signIn(w http.ResponseWriter, r *http.Request) {
	token := auth.RandomToken()
	now := time.Now()
	a.mu.Lock()
	for key, value := range a.sessions {
		if !value.expires.After(now) {
			delete(a.sessions, key)
		}
	}
	if current, err := r.Cookie(sessionCookie); err == nil {
		delete(a.sessions, auth.HashToken(current.Value))
	}
	if len(a.sessions) >= 64 {
		a.mu.Unlock()
		a.loginPage(w, http.StatusTooManyRequests, "Слишком много активных сеансов.")
		return
	}
	a.sessions[auth.HashToken(token)] = session{csrf: auth.RandomToken(), expires: now.Add(sessionTTL)}
	a.mu.Unlock()
	setSessionCookie(w, token, sessionTTL)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (a *application) sessionFor(r *http.Request) (session, bool) {
	if cookie, err := r.Cookie(sessionCookie); err == nil {
		key := auth.HashToken(cookie.Value)
		a.mu.Lock()
		value, ok := a.sessions[key]
		if ok && !value.expires.After(time.Now()) {
			delete(a.sessions, key)
			ok = false
		}
		a.mu.Unlock()
		if ok {
			return value, true
		}
	}
	return session{}, false
}

func (a *application) current(w http.ResponseWriter, r *http.Request) (session, bool) {
	if value, ok := a.sessionFor(r); ok {
		return value, true
	}
	http.Redirect(w, r, "/login", http.StatusSeeOther)
	return session{}, false
}

func same(left, right string) bool {
	return left != "" && subtle.ConstantTimeCompare([]byte(left), []byte(right)) == 1
}

func (a *application) action(w http.ResponseWriter, r *http.Request) (session, bool) {
	value, ok := a.current(w, r)
	if !ok {
		return session{}, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if r.ParseForm() != nil || !same(value.csrf, r.PostForm.Get("csrf")) {
		http.Error(w, "Обновите страницу и попробуйте снова.", http.StatusForbidden)
		return session{}, false
	}
	return value, true
}

func (a *application) adminPage(w http.ResponseWriter, r *http.Request, value session, status int, data view) {
	data.CSRF = value.csrf
	data.TimeZone = a.timeZone.String()
	now := time.Now().In(a.timeZone)
	data.Today = now.Format(trafficDayLayout)
	data.ThisMonth = now.Format(trafficMonthLayout)
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	rows, err := a.telemt.List(ctx)
	if err != nil {
		data.Error = "Telemt временно недоступен. Обновите страницу."
		status = http.StatusServiceUnavailable
	}
	data.Rows = rows
	a.render(w, status, "index.html", data)
}

func (a *application) home(w http.ResponseWriter, r *http.Request) {
	if value, ok := a.sessionFor(r); ok {
		a.adminPage(w, r, value, http.StatusOK, view{})
		return
	}
	if a.password != nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/auth/github", http.StatusSeeOther)
}

type profileMetrics struct {
	Bytes      uint64  `json:"bytes"`
	Sessions   *int    `json:"sessions"`
	TotalBytes *uint64 `json:"totalBytes"`
	DayBytes   *uint64 `json:"dayBytes"`
	MonthBytes *uint64 `json:"monthBytes"`
}

func (a *application) profileStats(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.sessionFor(r); !ok {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	query := r.URL.Query()
	now := time.Now().In(a.timeZone)
	day, dayOK := trafficPeriod(query.Get("day"), trafficDayLayout, now)
	month, monthOK := trafficPeriod(query.Get("month"), trafficMonthLayout, now)
	if !dayOK || !monthOK {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	rows, err := a.telemt.List(ctx)
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	sessions, err := a.telemt.webSessionCounts(ctx)
	var totals map[string]trafficTotals
	var historySince string
	var historyUpdatedAt *time.Time
	if a.traffic != nil {
		names := make([]string, 0, len(rows))
		for _, row := range rows {
			names = append(names, row.Name)
		}
		var last time.Time
		totals, historySince, last = a.traffic.totals(names, day, month)
		if !last.IsZero() {
			historyUpdatedAt = &last
		}
	}
	profiles := make(map[string]profileMetrics, len(rows))
	for _, row := range rows {
		value := profileMetrics{Bytes: row.TotalOctets}
		if err == nil {
			count := sessions[row.Name]
			value.Sessions = &count
		}
		if rowTotals, ok := totals[row.Name]; ok {
			value.TotalBytes = &rowTotals.Total
			value.DayBytes = rowTotals.Day
			value.MonthBytes = rowTotals.Month
		}
		profiles[row.Name] = value
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Profiles         map[string]profileMetrics `json:"profiles"`
		UpdatedAt        time.Time                 `json:"updatedAt"`
		Day              string                    `json:"day"`
		Month            string                    `json:"month"`
		HistorySince     string                    `json:"historySince"`
		HistoryUpdatedAt *time.Time                `json:"historyUpdatedAt"`
	}{Profiles: profiles, UpdatedAt: time.Now().UTC(), Day: day, Month: month,
		HistorySince: historySince, HistoryUpdatedAt: historyUpdatedAt})
}

func (a *application) logout(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.action(w, r); !ok {
		return
	}
	if cookie, err := r.Cookie(sessionCookie); err == nil {
		a.mu.Lock()
		delete(a.sessions, auth.HashToken(cookie.Value))
		a.mu.Unlock()
	}
	setSessionCookie(w, "", -time.Second)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (a *application) issue(w http.ResponseWriter, r *http.Request) {
	value, ok := a.action(w, r)
	if !ok {
		return
	}
	name := strings.TrimSpace(r.PostForm.Get("name"))
	if !shortName.MatchString(name) {
		a.adminPage(w, r, value, http.StatusBadRequest, view{Error: "Введите имя до 32 символов. Допустимы строчные латинские буквы, цифры и дефис."})
		return
	}
	name = "nx-" + name
	ctx, cancel := context.WithTimeout(r.Context(), 35*time.Second)
	defer cancel()
	link, err := a.telemt.Issue(ctx, name)
	if err != nil {
		log.Printf("Telemt issuance: %v", err)
		a.adminPage(w, r, value, http.StatusConflict, view{Error: "Ссылка не выдана. Проверьте имя профиля и его состояние в списке."})
		return
	}
	a.linkPage(w, r, value, http.StatusCreated, name, link)
}

func (a *application) disable(w http.ResponseWriter, r *http.Request) {
	value, ok := a.action(w, r)
	if !ok {
		return
	}
	name := strings.TrimSpace(r.PostForm.Get("name"))
	if !managedNamePattern.MatchString(name) {
		a.adminPage(w, r, value, http.StatusForbidden, view{Error: "Этот профиль защищён от изменений через аддон."})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if err := a.telemt.Disable(ctx, name); err != nil {
		log.Printf("Telemt disable: %v", err)
		a.adminPage(w, r, value, http.StatusConflict, view{Error: "Не удалось подтвердить отключение доступа. Проверьте статус профиля."})
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (a *application) existingLink(w http.ResponseWriter, r *http.Request) {
	value, ok := a.action(w, r)
	if !ok {
		return
	}
	name := r.PostForm.Get("name")
	ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
	defer cancel()
	link, err := a.telemt.ProfileLink(ctx, name)
	if err != nil {
		log.Printf("Telemt profile link: %v", err)
		a.adminPage(w, r, value, http.StatusConflict, view{Error: "Не удалось прочитать ссылку. Проверьте статус профиля."})
		return
	}
	a.linkPage(w, r, value, http.StatusOK, name, link)
}

func (a *application) linkPage(w http.ResponseWriter, r *http.Request, value session, status int, name, link string) {
	data := view{IssuedName: name, IssuedLink: template.URL(link)}
	png, err := qrcode.Encode(link, qrcode.Medium, 256)
	if err != nil {
		log.Print("Could not encode a Telegram WEB QR code")
		data.Error = "Не удалось построить QR-код. Ссылку можно скопировать."
	} else {
		data.QRCode = template.URL("data:image/png;base64," + base64.StdEncoding.EncodeToString(png))
	}
	a.adminPage(w, r, value, status, data)
}
