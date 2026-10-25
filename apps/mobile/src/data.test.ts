import { createMobileApi } from './api.ts';
import { HISTORY_WINDOW_MS, fetchDashboard, fetchHistory, fetchOpenAlerts } from './data.ts';
import { TEST_BASE_URL, json, mockFetch } from './test/api.ts';

const auth = { accessToken: () => Promise.resolve('t'), expire: () => undefined };

describe('fetchDashboard', () => {
  it('все страницы устройств, показания и состояния — одна строка на устройство', async () => {
    const m = mockFetch({
      'GET /organizations/o/devices': (req) =>
        new URL(req.url).searchParams.get('cursor') === null
          ? json(200, { items: [{ deviceId: 'd1', serialNumber: 'SN-1', siteId: null, status: 'bound', bindingGeneration: 1 }], nextCursor: 'c2' })
          : json(200, { items: [{ deviceId: 'd2', serialNumber: 'SN-2', siteId: null, status: 'bound', bindingGeneration: 1, room: 'Офис' }] }),
      'GET /organizations/o/telemetry/latest': () =>
        json(200, { items: [{ deviceId: 'd1', observedAt: '2026-10-25T10:00:00Z', aqi: 40, connectivity: { deviceId: 'd1', status: 'online' } }] }),
      'GET /organizations/o/devices/status': () => json(200, { items: [{ deviceId: 'd2', status: 'offline' }] }),
    });
    const rows = await fetchDashboard(createMobileApi({ baseUrl: TEST_BASE_URL, auth, fetch: m.fetch }), 'o');
    expect(rows.map((r) => [r.name, r.connectivity.status, r.reading?.aqi])).toEqual([
      ['Офис', 'offline', undefined],
      ['SN-1', 'online', 40],
    ]);
    expect(m.calls('GET /organizations/o/devices').map((r) => r.query.get('limit'))).toEqual(['200', '200']);
  });
});

describe('fetchHistory', () => {
  it('сутки по часам; только точки агрегатов', async () => {
    const m = mockFetch({
      'GET /organizations/o/devices/d1/telemetry/history': () =>
        json(200, {
          deviceId: 'd1',
          resolution: 'hour',
          aqiFormulaVersions: [1],
          points: [{ timestamp: '2026-10-25T09:00:00Z', samples: 120, aqiFormulaVersion: 1, aqi: { avg: 30, max: 45 } }],
        }),
    });
    const now = Date.parse('2026-10-25T10:00:00Z');
    const points = await fetchHistory(createMobileApi({ baseUrl: TEST_BASE_URL, auth, fetch: m.fetch }), 'o', 'd1', now);
    expect(points).toHaveLength(1);
    const q = m.requests[0]!.query;
    expect(q.get('resolution')).toBe('hour');
    expect(q.get('to')).toBe('2026-10-25T10:00:00.000Z');
    expect(Date.parse(q.get('to')!) - Date.parse(q.get('from')!)).toBe(HISTORY_WINDOW_MS);
  });
});

describe('fetchOpenAlerts', () => {
  it('активные и подтверждённые', async () => {
    const m = mockFetch({ 'GET /organizations/o/alerts': () => json(200, { items: [] }) });
    await fetchOpenAlerts(createMobileApi({ baseUrl: TEST_BASE_URL, auth, fetch: m.fetch }), 'o');
    expect(m.requests[0]!.query.getAll('state')).toEqual(['firing', 'acknowledged']);
  });
});
