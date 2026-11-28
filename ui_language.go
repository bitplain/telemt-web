package main

import (
	"fmt"
	"net/http"
	"time"
)

const languageCookie = "__Host-telemt-lang"

func requestLanguage(r *http.Request) string {
	if cookie, err := r.Cookie(languageCookie); err == nil && cookie.Value == "ru" {
		return "ru"
	}
	return "en"
}

func setLanguagePreference(w http.ResponseWriter, r *http.Request, page string) bool {
	values := r.URL.Query()["lang"]
	if len(values) != 1 || (values[0] != "en" && values[0] != "ru") {
		return false
	}
	http.SetCookie(w, &http.Cookie{
		Name: languageCookie, Value: values[0], Path: "/",
		MaxAge: int((365 * 24 * time.Hour).Seconds()),
		Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, page, http.StatusSeeOther)
	return true
}

type uiText struct {
	en string
	ru string
}

func (text uiText) localized(language string) string {
	if language == "ru" {
		return text.ru
	}
	return text.en
}

func (v view) T(key string, args ...any) (string, error) {
	text, ok := uiMessages[key]
	if !ok {
		return "", fmt.Errorf("missing UI message %q", key)
	}
	message := text.localized(v.Language)
	if len(args) > 0 {
		message = fmt.Sprintf(message, args...)
	}
	return message, nil
}

var uiMessages = map[string]uiText{
	"language":             {"Language", "Язык"},
	"signIn":               {"Sign in", "Вход"},
	"signInButton":         {"Sign in", "Войти"},
	"signInGitHub":         {"Sign in with GitHub", "Войти через GitHub"},
	"username":             {"Username", "Имя пользователя"},
	"password":             {"Password", "Пароль"},
	"signOut":              {"Sign out", "Выйти"},
	"profilesTitle":        {"Access profiles", "Профили доступа"},
	"newProfile":           {"New profile", "Новый профиль"},
	"profileName":          {"Profile name", "Имя профиля"},
	"issueLink":            {"Issue WEB link", "Выдать WEB-ссылку"},
	"linkFor":              {"Link for", "Ссылка для"},
	"webLink":              {"WEB link", "WEB-ссылка"},
	"copy":                 {"Copy", "Скопировать"},
	"openTelegram":         {"Open in Telegram", "Открыть в Telegram"},
	"linkAccess":           {"The link and QR code grant access to the proxy.", "Ссылка и QR-код дают доступ к прокси."},
	"qrFor":                {"QR code for profile %s", "QR-код для профиля %s"},
	"scanQR":               {"Scan with your phone camera", "Отсканируйте камерой телефона"},
	"trafficAndSessions":   {"Traffic and sessions", "Трафик и сеансы"},
	"loadingSessions":      {"Loading session data…", "Получаем данные о подключениях…"},
	"trafficPeriod":        {"Traffic period in %s", "Период трафика по времени %s"},
	"day":                  {"Day", "День"},
	"month":                {"Month", "Месяц"},
	"dateFormat":           {"YYYY-MM-DD", "ГГГГ-ММ-ДД"},
	"monthFormat":          {"YYYY-MM", "ГГГГ-ММ"},
	"profile":              {"Profile", "Профиль"},
	"connection":           {"Connection", "Подключение"},
	"total":                {"Total", "Всего"},
	"daily":                {"Daily", "За день"},
	"monthly":              {"Monthly", "За месяц"},
	"actions":              {"Actions", "Действия"},
	"enabled":              {"Enabled", "Включён"},
	"disabled":             {"Disabled", "Отключён"},
	"showLinkAndQR":        {"Show link and QR code for %s", "Показать ссылку и QR-код для %s"},
	"linkAndQR":            {"Link and QR", "Ссылка и QR"},
	"disable":              {"Disable", "Отключить"},
	"protected":            {"Protected", "Защищён"},
	"noProfiles":           {"No profiles yet.", "Профилей пока нет."},
	"pageError":            {"Could not load the page.", "Не удалось загрузить страницу."},
	"sessionLimit":         {"Too many active sessions.", "Слишком много активных сеансов."},
	"refreshPage":          {"Refresh the page and try again.", "Обновите страницу и попробуйте снова."},
	"telemtUnavailable":    {"Telemt is temporarily unavailable. Refresh the page.", "Telemt временно недоступен. Обновите страницу."},
	"invalidProfileName":   {"Enter a name of up to 32 characters. Start with a lowercase Latin letter or digit. Use only lowercase Latin letters, digits, and hyphens.", "Введите имя до 32 символов. Начните со строчной латинской буквы или цифры. Допустимы строчные латинские буквы, цифры и дефис."},
	"issueFailed":          {"Could not issue the link. Check the profile name and status in the list.", "Ссылка не выдана. Проверьте имя профиля и его состояние в списке."},
	"profileProtected":     {"This profile is protected from changes through the add-on.", "Этот профиль защищён от изменений через аддон."},
	"disableFailed":        {"Could not confirm that access was disabled. Check the profile status.", "Не удалось подтвердить отключение доступа. Проверьте статус профиля."},
	"readLinkFailed":       {"Could not retrieve the link. Check the profile status.", "Не удалось прочитать ссылку. Проверьте статус профиля."},
	"qrFailed":             {"Could not generate the QR code. You can still copy the link.", "Не удалось построить QR-код. Ссылку можно скопировать."},
	"loginRateLimit":       {"Too many sign-in attempts. Try again later.", "Слишком много попыток входа. Попробуйте чуть позже."},
	"incorrectCredentials": {"Incorrect username or password.", "Неверное имя пользователя или пароль."},
	"githubStartFailed":    {"Could not start GitHub sign-in. Try again later.", "Не удалось начать вход через GitHub. Попробуйте ещё раз чуть позже."},
	"githubInvalidRequest": {"Could not verify the sign-in request. Start GitHub sign-in again.", "Не удалось подтвердить запрос входа. Начните вход через GitHub заново."},
	"githubExpired":        {"The sign-in request expired. Start GitHub sign-in again.", "Запрос входа истёк. Начните вход через GitHub заново."},
	"githubIncomplete":     {"GitHub sign-in was not completed. Try again.", "Вход через GitHub не завершён. Попробуйте ещё раз."},
	"githubMissingCode":    {"GitHub did not return a sign-in code. Try again.", "GitHub не передал код входа. Попробуйте ещё раз."},
	"githubCheckFailed":    {"Could not verify the GitHub account. Try again.", "Не удалось проверить учётную запись GitHub. Попробуйте ещё раз."},
	"githubForbidden":      {"Only the linked GitHub account is allowed to sign in.", "Доступ разрешён только для привязанной учётной записи GitHub."},
}
