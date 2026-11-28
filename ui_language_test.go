package main

import (
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nx-panel/addon-kit/auth"
)

func TestUILanguagePersistsAcrossLoginAndAdmin(t *testing.T) {
	telemt := httptest.NewServer(newMockTelemt())
	defer telemt.Close()

	app := passwordTestApp(t, true)
	app.telemt = newTelemt(telemt.URL, "test-auth", "web.example.org")
	app.timeZone = time.UTC
	const sessionToken = "fixture-localized-session"
	app.sessions[auth.HashToken(sessionToken)] = session{csrf: "fixture-csrf", expires: time.Now().Add(time.Minute)}

	panel := httptest.NewTLSServer(loginTestHandler(app))
	defer panel.Close()

	client := panel.Client()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client.Jar = jar

	getPage := func(path string, labels ...string) {
		t.Helper()
		request, err := http.NewRequest(http.MethodGet, panel.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Accept-Language", "ru-RU,ru;q=0.9")
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != http.StatusOK {
			t.Fatalf("GET %s returned %d", path, response.StatusCode)
		}
		for _, label := range labels {
			if !strings.Contains(string(body), label) {
				t.Errorf("GET %s is missing %q", path, label)
			}
		}
	}

	getPage("/login", `<html lang="en">`, "Sign in with GitHub", `href="/login?lang=ru"`, "Русский")
	getPage("/login?lang=ru", `<html lang="ru">`, "Войти через GitHub", "Имя пользователя", `href="/login?lang=en"`)
	response, err := client.PostForm(panel.URL+"/login", url.Values{})
	if err != nil {
		t.Fatal(err)
	}
	errorPage, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusForbidden || !strings.Contains(string(errorPage), "Обновите страницу и попробуйте снова.") {
		t.Fatal("an invalid login form did not keep the selected language")
	}

	origin, err := url.Parse(panel.URL)
	if err != nil {
		t.Fatal(err)
	}
	jar.SetCookies(origin, []*http.Cookie{{Name: sessionCookie, Value: sessionToken, Secure: true, Path: "/"}})
	getPage("/", `<html lang="ru">`, "Профили доступа", "Трафик и сеансы", `href="/?lang=en"`)
	getPage("/?lang=invalid", `<html lang="ru">`, "Профили доступа")
	getPage("/?lang=en", `<html lang="en">`, "Access profiles", "Traffic and sessions", `href="/?lang=ru"`)
	getPage("/login", `<html lang="en">`, "Sign in with GitHub")

	jar.SetCookies(origin, []*http.Cookie{{Name: "__Host-telemt-lang", Value: "unsupported", Secure: true, Path: "/"}})
	getPage("/login", `<html lang="en">`, "Sign in with GitHub")
}
