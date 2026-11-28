"use strict";

const messages = document.documentElement.lang === "ru" ? {
  locale: "ru-RU",
  linkCopied: "Ссылка скопирована",
  linkSelected: "Ссылка выделена для копирования",
  confirmDisable: (name) => `Отключить профиль «${name}»? Открытые соединения оборвутся.`,
  sessionWords: { one: "сеанс", few: "сеанса", many: "сеансов", other: "сеанса" },
  units: ["Б", "КБ", "МБ", "ГБ", "ТБ", "ПБ", "ЭБ"],
  noSessions: "Нет сеансов",
  unavailable: "Недоступно",
  historyUnavailable: "История трафика пока недоступна",
  historySince: (start) => `Учёт с ${start}`,
  historyLastSaved: (time, timeZone) => `Последняя запись ${time} ${timeZone}`,
  invalidPeriods: "Проверьте формат дня и месяца",
  refreshed: "Данные обновлены",
  refreshedAt: (time, timeZone) => `Обновлено в ${time} ${timeZone}`,
  signInAgain: "Войдите снова, чтобы обновить данные",
  refreshFailed: "Не удалось обновить данные",
} : {
  locale: "en-US",
  linkCopied: "Link copied",
  linkSelected: "Link selected for copying",
  confirmDisable: (name) => `Disable profile “${name}”? Open connections will be dropped.`,
  sessionWords: { one: "session", other: "sessions" },
  units: ["B", "KB", "MB", "GB", "TB", "PB", "EB"],
  noSessions: "No sessions",
  unavailable: "Unavailable",
  historyUnavailable: "Traffic history is not available yet",
  historySince: (start) => `Tracking since ${start}`,
  historyLastSaved: (time, timeZone) => `Last saved ${time} ${timeZone}`,
  invalidPeriods: "Check the day and month formats",
  refreshed: "Data refreshed",
  refreshedAt: (time, timeZone) => `Updated at ${time} ${timeZone}`,
  signInAgain: "Sign in again to refresh the data",
  refreshFailed: "Could not refresh the data",
};

const copyButton = document.getElementById("copy-link");
const issuedLink = document.getElementById("issued-link");
const copyStatus = document.getElementById("copy-status");

if (copyButton && issuedLink && copyStatus) {
  copyButton.hidden = false;
  copyButton.addEventListener("click", async () => {
    try {
      await navigator.clipboard.writeText(issuedLink.value);
      copyStatus.textContent = messages.linkCopied;
    } catch {
      issuedLink.focus();
      issuedLink.select();
      copyStatus.textContent = messages.linkSelected;
    }
  });
}

for (const form of document.querySelectorAll("form[data-disable-profile]")) {
  form.addEventListener("submit", (event) => {
    const name = form.dataset.disableProfile;
    if (!window.confirm(messages.confirmDisable(name))) {
      event.preventDefault();
    }
  });
}

const statsStatus = document.getElementById("stats-status");
const profileRows = Array.from(document.querySelectorAll("[data-profile]"));
const statsPeriods = document.getElementById("stats-periods");

if (statsStatus && statsPeriods && profileRows.length > 0) {
  const statsHistory = document.getElementById("stats-history");
  const periods = [
    { key: "day", input: document.getElementById("stats-day"), selected: "" },
    { key: "month", input: document.getElementById("stats-month"), selected: "" },
  ];
  const { locale, sessionWords, units } = messages;
  const number = new Intl.NumberFormat(locale, { maximumFractionDigits: 1 });
  const integer = new Intl.NumberFormat(locale);
  let timeZone = statsPeriods.dataset.timeZone;
  try {
    new Intl.DateTimeFormat(locale, { timeZone });
  } catch {
    timeZone = "UTC";
  }
  const clock = new Intl.DateTimeFormat(locale, { timeStyle: "medium", timeZone });
  const dateAndTime = new Intl.DateTimeFormat(locale, { dateStyle: "short", timeStyle: "medium", timeZone });
  const plural = new Intl.PluralRules(locale);
  const calendarDate = new Intl.DateTimeFormat(locale, {
    year: "numeric", month: "2-digit", day: "2-digit", timeZone: "UTC",
  });
  let refreshTimer;
  let inFlight;
  let selectionVersion = 0;
  let sessionExpired = false;

  function showBytes(element, bytes) {
    if (!Number.isFinite(bytes) || bytes < 0) {
      element.textContent = "—";
      element.title = "";
      return;
    }
    let value = bytes;
    let unit = 0;
    while (value >= 1000 && unit < units.length - 1) {
      value /= 1000;
      unit += 1;
    }
    element.textContent = `${number.format(value)} ${units[unit]}`;
    element.title = `${integer.format(bytes)} ${units[0]}`;
  }

  function showSessions(element, count) {
    const active = Number.isInteger(count) && count > 0;
    element.dataset.active = active;
    if (active) {
      element.textContent = `${integer.format(count)} ${sessionWords[plural.select(count)] ?? sessionWords.other}`;
    } else if (count === 0) {
      element.textContent = messages.noSessions;
    } else {
      element.textContent = messages.unavailable;
    }
  }

  const metrics = profileRows.map((row) => ({
    name: row.dataset.profile,
    total: row.querySelector('[data-traffic="total"]'),
    day: row.querySelector('[data-traffic="day"]'),
    month: row.querySelector('[data-traffic="month"]'),
    sessions: row.querySelector("[data-sessions]"),
  }));

  function showHistory(since, updatedAt) {
    const start = typeof since === "string" && /^\d{4}-\d{2}-\d{2}$/.test(since) ? Date.parse(since) : NaN;
    const saved = typeof updatedAt === "string" ? Date.parse(updatedAt) : NaN;
    if (!Number.isFinite(start) || !Number.isFinite(saved)) {
      statsHistory.textContent = messages.historyUnavailable;
      return;
    }
    const tracking = messages.historySince(calendarDate.format(start));
    if (Date.now() - saved > 60000) {
      statsHistory.textContent = `${tracking}. ${messages.historyLastSaved(dateAndTime.format(saved), timeZone)}`;
    } else {
      statsHistory.textContent = tracking;
    }
  }

  async function refreshStats() {
    if (document.hidden || inFlight || sessionExpired) {
      return;
    }
    if (periods.some(({ input }) => !input.checkValidity())) {
      statsStatus.textContent = messages.invalidPeriods;
      return;
    }
    const controller = new AbortController();
    inFlight = controller;
    const version = selectionVersion;
    const timeout = window.setTimeout(() => controller.abort(), 4500);
    const query = new URLSearchParams();
    for (const period of periods) {
      if (period.selected) {
        query.set(period.key, period.selected);
      }
    }
    const path = query.size ? `/profile-stats?${query}` : "/profile-stats";

    try {
      const response = await fetch(path, {
        credentials: "same-origin", cache: "no-store", redirect: "error", signal: controller.signal,
      });
      if (response.status === 401) {
        sessionExpired = true;
        throw new Error("Session expired");
      }
      if (!response.ok) {
        throw new Error("Could not refresh profile stats");
      }
      const data = await response.json();
      if (version !== selectionVersion) {
        return;
      }
      for (const period of periods) {
        if (!period.selected) {
          period.input.value = data[period.key];
        }
      }
      for (const row of metrics) {
        const profile = data.profiles[row.name];
        showBytes(row.total, profile?.totalBytes);
        showBytes(row.day, profile?.dayBytes);
        showBytes(row.month, profile?.monthBytes);
        showSessions(row.sessions, profile?.sessions);
      }
      showHistory(data.historySince, data.historyUpdatedAt);
      const time = new Date(data.updatedAt);
      statsStatus.textContent = Number.isNaN(time.getTime()) ? messages.refreshed : messages.refreshedAt(clock.format(time), timeZone);
    } catch {
      if (version !== selectionVersion && !sessionExpired) {
        return;
      }
      for (const row of metrics) {
        showSessions(row.sessions, null);
      }
      statsStatus.textContent = sessionExpired ? messages.signInAgain : messages.refreshFailed;
    } finally {
      window.clearTimeout(timeout);
      inFlight = null;
      if (!document.hidden && !sessionExpired) {
        refreshTimer = window.setTimeout(refreshStats, version === selectionVersion ? 5000 : 0);
      }
    }
  }

  statsStatus.hidden = false;
  statsPeriods.hidden = false;
  statsHistory.hidden = false;
  for (const period of periods) {
    period.input.addEventListener("change", () => {
      period.selected = period.input.value;
      selectionVersion += 1;
      window.clearTimeout(refreshTimer);
      for (const row of metrics) {
        showBytes(row[period.key], null);
      }
      if (inFlight) {
        inFlight.abort();
      } else {
        void refreshStats();
      }
    });
  }
  document.addEventListener("visibilitychange", () => {
    window.clearTimeout(refreshTimer);
    if (!document.hidden) {
      void refreshStats();
    }
  });
  void refreshStats();
}
