// Раздел «Организации» консоли поддержки (FR-32, US-701; R1.4.1):
// перечень организаций со статусом, тарифом и счётчиками —
// GET /support/organizations. Только метаданные: показаний и данных
// участников API консоли не отдаёт.
"use strict";

(() => {
  const statusLabel = {
    pendingVerification: "ожидает подтверждения", trial: "пробный период", active: "активна",
    pendingPayment: "ожидает оплаты", suspendedNonPayment: "приостановлена за неоплату",
    blockedAdmin: "заблокирована", pendingDeletion: "ожидает удаления",
  };
  let filter = {};
  let cursor = null;

  function row(org) {
    const tr = document.createElement("tr");
    Console.cell(tr, org.name);
    Console.cell(tr, org.id).className = "id";
    Console.cell(tr, org.plan);
    Console.cell(tr, statusLabel[org.status] || org.status);
    Console.cell(tr, org.deviceCount);
    Console.cell(tr, org.userCount);
    Console.cell(tr, org.limitsOverridden ? "расширены" : "тариф");
    Console.cell(tr, Console.formatTime(org.createdAt));
    return tr;
  }

  async function load(append) {
    Console.clearError();
    const body = document.querySelector("#orgs-table tbody");
    try {
      const page = await Console.call("GET", "/support/organizations", undefined,
        Object.assign({ limit: 50, cursor: append ? cursor : undefined }, filter));
      if (!append) {
        body.replaceChildren();
      }
      page.items.forEach((org) => body.appendChild(row(org)));
      cursor = page.nextCursor || null;
      document.getElementById("orgs-more").hidden = !cursor;
    } catch (e) {
      Console.showError(e);
    }
  }

  document.addEventListener("DOMContentLoaded", () => {
    document.getElementById("orgs-filter").addEventListener("submit", (ev) => {
      ev.preventDefault();
      const form = new FormData(ev.target);
      filter = { query: form.get("query"), status: form.get("status") || undefined };
      load(false);
    });
    document.getElementById("orgs-more").addEventListener("click", () => load(true));
  });

  Console.section("orgs", { open: () => load(false) });
})();
