// Раздел «Журнал аудита» консоли поддержки (FR-35, NFR-AUD-1; R1.4.2):
// GET /support/audit-log — действия сотрудников платформы, новые первыми.
// Просмотр журнала сам записывается в журнал.
"use strict";

(() => {
  const phaseLabel = { single: "", begin: "начало", complete: "завершение" };
  const outcomeLabel = { succeeded: "успех", failed: "отказ" };
  let filter = {};
  let cursor = null;

  // isoOrUndefined — значение поля datetime-local в RFC 3339 (время
  // браузера), пусто — без границы.
  function isoOrUndefined(value) {
    return value ? new Date(value).toISOString() : undefined;
  }

  function row(e) {
    const tr = document.createElement("tr");
    Console.cell(tr, Console.formatTime(e.occurredAt));
    Console.cell(tr, e.actorId).className = "id";
    Console.cell(tr, e.action);
    Console.cell(tr, phaseLabel[e.phase] || "");
    Console.cell(tr, e.outcome ? outcomeLabel[e.outcome] : "исход неизвестен");
    Console.cell(tr, e.orgName || e.orgId || "—");
    Console.cell(tr, e.targetType + (e.targetId ? " " + e.targetId : ""));
    Console.cell(tr, e.reasonCode);
    return tr;
  }

  async function load(append) {
    Console.clearError();
    const body = document.querySelector("#audit-table tbody");
    try {
      const page = await Console.call("GET", "/support/audit-log", undefined,
        Object.assign({ limit: 50, cursor: append ? cursor : undefined }, filter));
      if (!append) {
        body.replaceChildren();
      }
      page.items.forEach((e) => body.appendChild(row(e)));
      cursor = page.nextCursor || null;
      document.getElementById("audit-more").hidden = !cursor;
    } catch (e) {
      Console.showError(e);
    }
  }

  document.addEventListener("DOMContentLoaded", () => {
    document.getElementById("audit-filter").addEventListener("submit", (ev) => {
      ev.preventDefault();
      const form = new FormData(ev.target);
      filter = {
        orgId: form.get("orgId").trim(), operatorId: form.get("operatorId").trim(),
        from: isoOrUndefined(form.get("from")), to: isoOrUndefined(form.get("to")),
      };
      load(false);
    });
    document.getElementById("audit-more").addEventListener("click", () => load(true));
  });

  Console.section("audit", { open: () => load(false) });
})();
