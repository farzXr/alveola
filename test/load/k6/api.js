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
//
// Профиль R1 (R1.8.6, G6-11) — если у организаций файла подготовки есть
// площадки (LOAD_SITES):
//   - SITE_USERS_PER_ORG (5) из пользователей организации работают
//     сессией участника без роли организации — наблюдателя первой
//     площадки: область действия разрешается по ролям на площадках
//     (FR-55), устройства истории — только его площадки, изменений
//     правил нет (у наблюдателя нет права);
//   - половина списочных запросов (дашборд, тревоги, журнал доставки,
//     устройства) — с фильтром siteIds: владелец — по случайной площадке,
//     участник — по своей; вторая половина — без фильтра.
// Метки запросов: scope (org | site — чья сессия) и filter (site | none).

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
const SITE_USERS_PER_ORG = parseInt(__ENV.SITE_USERS_PER_ORG || '5', 10);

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
    // Отдельно — запросы с фильтром площадки и запросы участника площадки
    // (R1.8.6): у них свой путь разрешения области действия.
    'http_req_duration{kind:read,filter:site}': ['p(95)<200'],
    'http_req_duration{kind:read,scope:site}': ['p(95)<200'],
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

// user — пользователь виртуального пользователя: организация, сессия
// (владельца или участника площадки), площадки фильтра и устройства.
function user() {
  const org = organizations[(__VU - 1) % organizations.length];
  const slot = Math.floor((__VU - 1) / organizations.length);
  const sites = org.sites || [];
  const member = org.siteMember;
  if (member && slot < SITE_USERS_PER_ORG) {
    return {
      org, scope: 'site', cookie: member.cookie, csrf: member.csrf, sites: [member.siteId],
      devices: org.devices.filter((d) => d.siteId === member.siteId), canWrite: false,
    };
  }
  return { org, scope: 'org', cookie: org.cookie, csrf: org.csrf, sites: sites.map((s) => s.id), devices: org.devices, canWrite: true };
}

function headers(u, write) {
  const h = { Cookie: u.cookie };
  if (write) {
    h['Content-Type'] = 'application/json';
    h.Origin = ORIGIN;
    h['X-CSRF-Token'] = u.csrf;
    h['Idempotency-Key'] = uuid();
  }
  return h;
}

function get(u, path, name, filter) {
  const res = http.get(`${BASE}/api/v1/organizations/${u.org.id}${path}`, {
    headers: headers(u, false),
    tags: { name, kind: 'read', scope: u.scope, filter: filter || 'none' },
  });
  check(res, { [`${name} 200`]: (r) => r.status === 200 });
  return res;
}

// list — списочный запрос: при площадках в половине случаев с фильтром
// siteIds по одной из площадок пользователя.
function list(u, path, name) {
  if (u.sites.length > 0 && Math.random() < 0.5) {
    const sep = path.includes('?') ? '&' : '?';
    return get(u, `${path}${sep}siteIds=${pick(u.sites)}`, name, 'site');
  }
  return get(u, path, name, 'none');
}

export default function () {
  const u = user();
  const org = u.org;
  const device = pick(u.devices);
  const roll = Math.random() * 100;
  if (roll < 40) {
    list(u, '/telemetry/latest', 'dashboard');
  } else if (roll < 65) {
    const to = new Date();
    const from = new Date(to.getTime() - 24 * 3600 * 1000);
    get(u, `/devices/${device.id}/telemetry/history?from=${from.toISOString()}&to=${to.toISOString()}&resolution=hour`,
      'history');
  } else if (roll < 85) {
    list(u, '/alerts?limit=50', 'alerts');
  } else if (roll < 95 && u.canWrite) {
    // Изменение правила — как на экране: карточка правила с ETag, затем
    // PATCH с If-Match. Значение порога не меняется (1000 ppm): нагрузка
    // интерфейса не должна менять поток тревог MQTT-нагрузки.
    const rule = get(u, `/rules/${device.ruleId}`, 'rule');
    const h = headers(u, true);
    h['If-Match'] = rule.headers.Etag || rule.headers.ETag || '"*"';
    const res = http.patch(`${BASE}/api/v1/organizations/${org.id}/rules/${device.ruleId}`, JSON.stringify({ value: 1000 }), {
      headers: h,
      tags: { name: 'rule_update', kind: 'write', scope: u.scope, filter: 'none' },
      responseCallback: http.expectedStatuses(200, 412),
    });
    // 412 — правило изменил другой пользователь той же организации между
    // чтением и записью: штатный ответ условного запроса, не отказ.
    check(res, { 'rule_update 200/412': (r) => r.status === 200 || r.status === 412 });
  } else if (roll < 95) {
    // Участник площадки (наблюдатель) правило не меняет — читает его.
    get(u, `/rules/${device.ruleId}`, 'rule');
  } else if (u.scope === 'org' && Math.random() < 1 / 3) {
    // Использование тарифа — сводка организации, участнику площадки
    // недоступна.
    get(u, '/usage', 'other');
  } else {
    list(u, pick(['/notifications/log?limit=20', '/devices?limit=50']), 'other');
  }
  sleep(THINK_MIN + Math.random() * (THINK_MAX - THINK_MIN));
}
