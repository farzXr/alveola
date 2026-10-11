// Консоль поддержки Alveola (R1.4): общая часть страницы — вызов API
// консоли, вход и выход, вкладки, сообщения об ошибках. Разделы консоли —
// отдельные файлы (orgs.js и следующие), регистрирующие себя через
// Console.section.
//
// Страница работает только со своим источником: API — /api/v1 того же
// слушателя (http.support_addr), сессия — кука консоли, недоступная
// сценарию (HttpOnly); сценарий читает только куку CSRF и повторяет её в
// заголовке X-CSRF-Token изменяющих запросов (двойная отправка). Данные
// организаций выводятся только через textContent: название организации
// задаёт клиент, и разметка из него не должна исполняться.
"use strict";

const Console = (() => {
  const base = "/api/v1";
  const sections = new Map();
  const $ = (id) => document.getElementById(id);

  // csrf — значение куки CSRF консоли: __Host-support-csrf, в dev без
  // Secure — support-csrf (session.NewConsoleCookies).
  function csrf() {
    for (const part of document.cookie.split(";")) {
      const [name, ...rest] = part.trim().split("=");
      if (name === "__Host-support-csrf" || name === "support-csrf") {
        return decodeURIComponent(rest.join("="));
      }
    }
    return "";
  }

  // ApiError — отказ API: статус и тело RFC 9457.
  class ApiError extends Error {
    constructor(status, problem, stepUp) {
      super((problem && (problem.detail || problem.title)) || "HTTP " + status);
      this.status = status;
      this.problem = problem || {};
      this.stepUp = stepUp;
    }
  }

  // call — запрос к API консоли. Изменяющий запрос несёт X-CSRF-Token и
  // новый Idempotency-Key (каждое нажатие — новая операция; повтор того
  // же запроса после потери ответа повторяет и ключ — retry ниже).
  async function call(method, path, body, query) {
    const url = new URL(base + path, location.origin);
    for (const [k, v] of Object.entries(query || {})) {
      if (Array.isArray(v)) {
        v.forEach((x) => url.searchParams.append(k, x));
      } else if (v !== undefined && v !== null && v !== "") {
        url.searchParams.set(k, v);
      }
    }
    const headers = { Accept: "application/json, application/problem+json" };
    if (method !== "GET") {
      headers["Content-Type"] = "application/json";
      headers["X-CSRF-Token"] = csrf();
      headers["Idempotency-Key"] = crypto.randomUUID();
    }
    const resp = await fetch(url, {
      method, headers, credentials: "same-origin", cache: "no-store",
      body: body === undefined ? undefined : JSON.stringify(body),
    });
    const text = await resp.text();
    const data = text ? JSON.parse(text) : null;
    if (!resp.ok) {
      const challenge = resp.headers.get("WWW-Authenticate") || "";
      throw new ApiError(resp.status, data, challenge.includes("acr_values"));
    }
    loggedIn();
    return data;
  }

  // showError — отказ операции. 401 — нет сессии либо второй фактор
  // подтверждён больше 15 минут назад: страница предлагает войти снова.
  function showError(err) {
    const box = $("error");
    if (err instanceof ApiError && err.status === 401) {
      needLogin(err.stepUp
        ? "Подтверждение второго фактора старше 15 минут — войдите снова."
        : "Сессии нет или она истекла — войдите.");
      return;
    }
    let text = err.message;
    if (err instanceof ApiError && err.status === 403) {
      text = "Нет роли platform:support или операция запрещена: " + err.message;
    }
    if (err instanceof ApiError && err.problem.errors) {
      text += " — " + err.problem.errors.map((v) => v.pointer + ": " + v.detail).join("; ");
    }
    box.textContent = text;
    box.hidden = false;
  }

  function clearError() {
    $("error").hidden = true;
  }

  function needLogin(reason) {
    $("login-reason").textContent = reason;
    $("login").hidden = false;
    $("tabs").hidden = true;
    $("logout").hidden = true;
    document.querySelectorAll("[data-panel]").forEach((p) => { p.hidden = true; });
  }

  function loggedIn() {
    $("login").hidden = true;
    $("tabs").hidden = false;
    $("logout").hidden = false;
  }

  function openTab(name) {
    document.querySelectorAll("#tabs [data-tab]").forEach((b) => {
      b.setAttribute("aria-pressed", String(b.dataset.tab === name));
    });
    document.querySelectorAll("[data-panel]").forEach((p) => { p.hidden = p.dataset.panel !== name; });
    clearError();
    const s = sections.get(name);
    if (s && s.open) {
      s.open();
    }
  }

  // section регистрирует раздел консоли: open вызывается при открытии
  // вкладки.
  function section(name, def) {
    sections.set(name, def);
  }

  // cell — ячейка таблицы с текстом (только textContent).
  function cell(row, text) {
    const td = document.createElement("td");
    td.textContent = text === undefined || text === null ? "—" : String(text);
    row.appendChild(td);
    return td;
  }

  function formatTime(iso) {
    return iso ? new Date(iso).toLocaleString("ru-RU") : "—";
  }

  document.addEventListener("DOMContentLoaded", () => {
    $("login-button").addEventListener("click", () => {
      location.assign(base + "/auth/login?returnTo=" + encodeURIComponent("/"));
    });
    $("logout").addEventListener("click", async () => {
      try {
        await call("POST", "/auth/logout");
      } catch (e) {
        // Сессия уже закончилась — выход всё равно состоялся.
      }
      needLogin("Выход выполнен.");
    });
    document.querySelectorAll("#tabs [data-tab]").forEach((b) => {
      b.addEventListener("click", () => openTab(b.dataset.tab));
    });
    // Первая вкладка — перечень организаций. Отдельного запроса «кто я»
    // нет: первый же ответ API показывает, есть ли сессия (401 — форма
    // входа), а лишнее чтение данных организаций попало бы в журнал
    // аудита как просмотр.
    openTab("orgs");
  });

  return { call, showError, clearError, section, cell, formatTime, ApiError };
})();
