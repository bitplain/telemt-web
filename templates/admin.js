"use strict";

const copyButton = document.getElementById("copy-link");
const issuedLink = document.getElementById("issued-link");
const copyStatus = document.getElementById("copy-status");

if (copyButton && issuedLink && copyStatus) {
  copyButton.hidden = false;
  copyButton.addEventListener("click", async () => {
    try {
      await navigator.clipboard.writeText(issuedLink.value);
      copyStatus.textContent = "Ссылка скопирована";
    } catch {
      issuedLink.focus();
      issuedLink.select();
      copyStatus.textContent = "Ссылка выделена для копирования";
    }
  });
}

for (const form of document.querySelectorAll("form[data-disable-profile]")) {
  form.addEventListener("submit", (event) => {
    const name = form.dataset.disableProfile;
    if (!window.confirm(`Отключить профиль «${name}»? Открытые соединения оборвутся.`)) {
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
  const number = new Intl.NumberFormat("ru-RU", { maximumFractionDigits: 1 });
  const integer = new Intl.NumberFormat("ru-RU");
  let timeZone = statsPeriods.dataset.timeZone;
  try {
    new Intl.DateTimeFormat("ru-RU", { timeZone });
  } catch {
    timeZone = "UTC";
  }
  const clock = new Intl.DateTimeFormat("ru-RU", { timeStyle: "medium", timeZone });
  const dateAndTime = new Intl.DateTimeFormat("ru-RU", { dateStyle: "short", timeStyle: "medium", timeZone });
  const plural = new Intl.PluralRules("ru-RU");
  const sessionWords = { one: "сеанс", few: "сеанса", many: "сеансов", other: "сеанса" };
  const units = ["Б", "КБ", "МБ", "ГБ", "ТБ", "ПБ", "ЭБ"];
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
    element.title = `${integer.format(bytes)} Б`;
  }

  function showSessions(element, count) {
    const active = Number.isInteger(count) && count > 0;
    element.dataset.active = active;
    if (active) {
      element.textContent = `${integer.format(count)} ${sessionWords[plural.select(count)]}`;
    } else if (count === 0) {
      element.textContent = "Нет сеансов";
    } else {
      element.textContent = "Недоступно";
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
    if (typeof since !== "string" || !/^\d{4}-\d{2}-\d{2}$/.test(since)) {
      statsHistory.textContent = "История трафика пока недоступна";
      return;
    }
    const start = since.split("-").reverse().join(".");
    const saved = typeof updatedAt === "string" ? Date.parse(updatedAt) : NaN;
    if (!Number.isFinite(saved)) {
      statsHistory.textContent = "История трафика пока недоступна";
    } else if (Date.now() - saved > 60000) {
      statsHistory.textContent = `Учёт с ${start}. Последняя запись ${dateAndTime.format(saved)} ${timeZone}`;
    } else {
      statsHistory.textContent = `Учёт с ${start}`;
    }
  }

  async function refreshStats() {
    if (document.hidden || inFlight || sessionExpired) {
      return;
    }
    if (periods.some(({ input }) => !input.checkValidity())) {
      statsStatus.textContent = "Проверь формат дня и месяца";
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
      statsStatus.textContent = Number.isNaN(time.getTime()) ? "Данные обновлены" : `Обновлено в ${clock.format(time)} ${timeZone}`;
    } catch {
      if (version !== selectionVersion && !sessionExpired) {
        return;
      }
      for (const row of metrics) {
        showSessions(row.sessions, null);
      }
      statsStatus.textContent = sessionExpired ? "Войди снова для обновления данных" : "Не удалось обновить данные";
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
