// Нагрузка интерфейса (10-test-strategy.md, раздел 6, «Профиль нагрузки
// на интерфейс»; R0.10.3): 20 одновременных пользователей на организацию
// по организациям файла подготовки (make load-seed), доли запросов:
//
//   дашборд — текущие показания организации      40 %
//   история одного устройства за сутки, по часам 25 %
//   журнал тревог                                20 %
//   изменение правила (условный запрос, If-Match) 10 %
//   прочее (профиль, использование, журнал доставки, устройства) 5 %
//
// Запуск — make load-api (k6 в контейнере). Параметры — переменные
// окружения k6: SEED (файл подготовки), BASE (адрес API для k6; по
// умолчанию — origin из файла), USERS_PER_ORG (20), DURATION (5m),
// THINK_MIN/THINK_MAX (пауза пользователя между действиями, 1–5 с).
//
// Сессия — кука BFF владельца организации из файла подготовки: 20
// виртуальных пользователей организации работают с одной сессией.
// Путь запроса тот же, что у разных пользователей (сессия разрешается в
// Redis на каждый запрос, роль — из tenants.users на каждый запрос),
// заводить 300 учётных записей ради нагрузки незачем.

import http from 'k6/http';
import { check, sleep } from 'k6';
import { SharedArray } from 'k6/data';

const seed = JSON.parse(open(__ENV.SEED || '/work/seed.json'));
const organizations = new SharedArray('organizations', () => seed.organizations);
const BASE = (__ENV.BASE || seed.origin).replace(/\/$/, '');
const ORIGIN = seed.origin.replace(/\/$/, '');
const USERS_PER_ORG = parseInt(__ENV.USERS_PER_ORG || '20', 10);
const THINK_MIN = parseFloat(__ENV.THINK_MIN || '1');
const THINK_MAX = parseFloat(__ENV.THINK_MAX || '5');

export const options = {
  scenarios: {
    interface: {
      executor: 'ramping-vus',
      startVUs: 0,
      stages: [
        { duration: '30s', target: USERS_PER_ORG * organizations.length },
        { duration: __ENV.DURATION || '5m', target: USERS_PER_ORG * organizations.length },
      ],
      gracefulRampDown: '10s',
    },
  },
  // Цель задержки интерфейса — P95 ≤ 200 мс (07-slo-catalog.md; профиль
  // раздела 6 введён ради неё); изменяющий запрос — условный, с двумя
  // обращениями, порог для него отдельно не задан и отчитывается.
  thresholds: {
    'http_req_duration{kind:read}': ['p(95)<200'],
    'http_req_failed': ['rate<0.01'],
  },
  summaryTrendStats: ['avg', 'med', 'p(90)', 'p(95)', 'p(99)', 'max'],
};

function uuid() {
  return 'xxxxxxxx-xxxx-4xxx-yxxx-xxxxxxxxxxxx'.replace(/[xy]/g, (c) => {
    const r = (Math.random() * 16) | 0;
    return (c === 'x' ? r : (r & 0x3) | 0x8).toString(16);
  });
}

function pick(list) {
  return list[Math.floor(Math.random() * list.length)];
}

function headers(org, write) {
  const h = { Cookie: org.cookie };
  if (write) {
    h['Content-Type'] = 'application/json';
    h.Origin = ORIGIN;
    h['X-CSRF-Token'] = org.csrf;
    h['Idempotency-Key'] = uuid();
  }
  return h;
}

function get(org, path, name) {
  const res = http.get(`${BASE}/api/v1/organizations/${org.id}${path}`, {
    headers: headers(org, false),
    tags: { name, kind: 'read' },
  });
  check(res, { [`${name} 200`]: (r) => r.status === 200 });
  return res;
}

export default function () {
  const org = organizations[(__VU - 1) % organizations.length];
  const device = pick(org.devices);
  const roll = Math.random() * 100;
  if (roll < 40) {
    get(org, '/telemetry/latest', 'dashboard');
  } else if (roll < 65) {
    const to = new Date();
    const from = new Date(to.getTime() - 24 * 3600 * 1000);
    get(org, `/devices/${device.id}/telemetry/history?from=${from.toISOString()}&to=${to.toISOString()}&resolution=hour`,
      'history');
  } else if (roll < 85) {
    get(org, '/alerts?limit=50', 'alerts');
  } else if (roll < 95) {
    // Изменение правила — как на экране: карточка правила с ETag, затем
    // PATCH с If-Match. Значение порога не меняется (1000 ppm): нагрузка
    // интерфейса не должна менять поток тревог MQTT-нагрузки.
    const rule = get(org, `/rules/${device.ruleId}`, 'rule');
    const h = headers(org, true);
    h['If-Match'] = rule.headers.Etag || rule.headers.ETag || '"*"';
    const res = http.patch(`${BASE}/api/v1/organizations/${org.id}/rules/${device.ruleId}`, JSON.stringify({ value: 1000 }), {
      headers: h,
      tags: { name: 'rule_update', kind: 'write' },
      responseCallback: http.expectedStatuses(200, 412),
    });
    // 412 — правило изменил другой пользователь той же организации между
    // чтением и записью: штатный ответ условного запроса, не отказ.
    check(res, { 'rule_update 200/412': (r) => r.status === 200 || r.status === 412 });
  } else {
    const other = pick(['/usage', '/notifications/log?limit=20', '/devices?limit=50']);
    get(org, other, 'other');
  }
  sleep(THINK_MIN + Math.random() * (THINK_MAX - THINK_MIN));
}
