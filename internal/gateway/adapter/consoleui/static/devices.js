// Раздел «Устройство» консоли поддержки (FR-34a, US-704; R1.4.4): поиск
// по серийному номеру с корпуса — GET /support/devices — и перевыпуск
// кода привязки непривязанного устройства — POST
// /support/devices/{deviceId}/reset-claim-code. Кода привязки в карточке
// нет (T-77); новый код показывается один раз.
"use strict";

const Devices = (() => {
  const statusLabel = {
    provisioned: "выпущено, не привязано", bound: "привязано", unbound: "отвязано", blocked: "заблокировано",
  };
  const certLabel = {
    issued: "выпущен, не применён", active: "действует", rotating: "ротация", revoked: "отозван", expired: "истёк",
  };
  let current = null;
  const hooks = [];

  function term(dl, name, value) {
    const dt = document.createElement("dt");
    dt.textContent = name;
    const dd = document.createElement("dd");
    dd.textContent = value === undefined || value === null || value === "" ? "—" : String(value);
    dl.append(dt, dd);
  }

  function show(d) {
    current = d;
    const dl = document.getElementById("device-card");
    dl.replaceChildren();
    term(dl, "Устройство", d.deviceId);
    term(dl, "Серийный номер", d.serialNumber);
    term(dl, "Состояние", statusLabel[d.status] || d.status);
    term(dl, "Организация", d.organizationName ? d.organizationName + " (" + d.organizationId + ")" : d.organizationId);
    term(dl, "Номер привязки", d.bindingGeneration);
    term(dl, "Последний признак живости", Console.formatTime(d.lastSeenAt));
    term(dl, "Попытки привязки заблокированы до", d.claimLockedUntil ? Console.formatTime(d.claimLockedUntil) : "не заблокированы");
    const c = d.certificate;
    term(dl, "Сертификат", c ? (certLabel[c.status] || c.status) + ", № " + c.serialHex : "не выпускался");
    if (c) {
      term(dl, "Сертификат действует до", Console.formatTime(c.expiresAt));
      term(dl, "Причина отзыва", c.revocationReason);
    }
    dl.hidden = false;

    const table = document.getElementById("device-failures");
    const body = table.querySelector("tbody");
    body.replaceChildren();
    (d.recentFailures || []).forEach((f) => {
      const tr = document.createElement("tr");
      Console.cell(tr, f.failureClass);
      Console.cell(tr, Console.formatTime(f.occurredAt));
      Console.cell(tr, f.count);
      body.appendChild(tr);
    });
    table.hidden = body.children.length === 0;
    document.getElementById("claim-reset").hidden = d.status === "bound";
    document.getElementById("claim-code").hidden = true;
    hooks.forEach((h) => h(d));
  }

  async function search(serial) {
    Console.clearError();
    try {
      show(await Console.call("GET", "/support/devices", undefined, { serialNumber: serial }));
    } catch (e) {
      document.getElementById("device-card").hidden = true;
      Console.showError(e);
    }
  }

  document.addEventListener("DOMContentLoaded", () => {
    document.getElementById("device-search").addEventListener("submit", (ev) => {
      ev.preventDefault();
      search(new FormData(ev.target).get("serial").trim());
    });
    document.getElementById("claim-reset").addEventListener("submit", async (ev) => {
      ev.preventDefault();
      if (!current) {
        return;
      }
      const form = new FormData(ev.target);
      const body = { reason: form.get("reason").trim() };
      if (form.get("orgId").trim()) {
        body.orgId = form.get("orgId").trim();
      }
      try {
        const r = await Console.call("POST", "/support/devices/" + encodeURIComponent(current.deviceId) + "/reset-claim-code", body);
        const box = document.getElementById("claim-code");
        box.textContent = "Новый код привязки: " + r.claimCode + " — показывается один раз.";
        box.hidden = false;
        ev.target.reset();
      } catch (e) {
        Console.showError(e);
      }
    });
  });

  // onShow регистрирует действие, вызываемое при показе карточки
  // устройства (следующие разделы консоли).
  return { search, onShow: (h) => hooks.push(h), current: () => current };
})();
