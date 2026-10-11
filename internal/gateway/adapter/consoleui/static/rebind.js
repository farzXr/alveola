// Принудительная перепривязка устройства в карточке раздела «Устройство»
// (FR-34, US-702; R1.4.5): POST /support/devices/{deviceId}/force-rebind
// с ожидаемой текущей организацией из карточки — сервер перепривязывает
// только то устройство, которое оператор видел. Новый код привязки
// показывается один раз.
"use strict";

(() => {
  Devices.onShow((d) => {
    document.getElementById("force-rebind").hidden = d.status !== "bound";
    document.getElementById("rebind-result").hidden = true;
  });

  document.addEventListener("DOMContentLoaded", () => {
    document.getElementById("force-rebind").addEventListener("submit", async (ev) => {
      ev.preventDefault();
      const d = Devices.current();
      if (!d || !d.organizationId) {
        return;
      }
      const form = new FormData(ev.target);
      const body = {
        expectedOrgId: d.organizationId, newOrgId: form.get("newOrgId").trim(), reason: form.get("reason").trim(),
      };
      if (!window.confirm("Перепривязать устройство " + d.serialNumber + " из «" + (d.organizationName || d.organizationId) +
        "» в " + body.newOrgId + "? Сертификат будет отозван.")) {
        return;
      }
      try {
        const r = await Console.call("POST", "/support/devices/" + encodeURIComponent(d.deviceId) + "/force-rebind", body);
        ev.target.reset();
        await Devices.search(d.serialNumber);
        const box = document.getElementById("rebind-result");
        box.textContent = "Устройство перепривязано. Новый код привязки: " + r.claimCode +
          " — показывается один раз. Устройство подключится не раньше чем через 5 минут (запрет после отзыва сертификата).";
        box.hidden = false;
      } catch (e) {
        Console.showError(e);
      }
    });
  });
})();
