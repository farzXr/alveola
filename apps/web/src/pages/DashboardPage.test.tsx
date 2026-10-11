import type { Schema } from '@alveola/api-client';
import { act, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { json, mockApi, problem } from '../test/api.ts';
import { ORG_ID, SITE_A, member, owner, siteMember } from '../test/fixtures.ts';
import { renderAt } from '../test/render.tsx';

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

const ROOM = '0192f0c8-0000-7000-8000-0000000000a1';
const HALL = '0192f0c8-0000-7000-8000-0000000000a2';
const NEW = '0192f0c8-0000-7000-8000-0000000000a3';

const DEVICES = `/organizations/${ORG_ID}/devices`;
const LATEST = `/organizations/${ORG_ID}/telemetry/latest`;
const STATUS = `/organizations/${ORG_ID}/devices/status`;

const devices: Schema<'Device'>[] = [
  { deviceId: ROOM, serialNumber: 'ALV-0001', room: 'Переговорная', status: 'bound', siteId: null, bindingGeneration: 1 },
  { deviceId: HALL, serialNumber: 'ALV-0002', status: 'bound', siteId: null, bindingGeneration: 1 },
  { deviceId: NEW, serialNumber: 'ALV-0003', room: 'Склад', status: 'bound', siteId: null, bindingGeneration: 1 },
];

const fresh: Schema<'LatestReading'> = {
  deviceId: ROOM,
  room: 'Переговорная',
  observedAt: '2026-10-04T11:03:15Z',
  co2Ppm: 1012,
  temperatureC: 22.399999618530273,
  humidityPct: 41.6,
  aqi: 72,
  aqiCategory: 'acceptable',
  aqiFormulaVersion: 2,
  stale: false,
  activeAlertCount: 2,
  connectivity: { deviceId: ROOM, status: 'online' },
};

const stale: Schema<'LatestReading'> = {
  deviceId: HALL,
  observedAt: '2026-10-04T09:00:00Z',
  co2Ppm: 640,
  temperatureC: 20.1,
  humidityPct: 35,
  aqi: 20,
  aqiCategory: 'good',
  stale: true,
  activeAlertCount: 0,
  connectivity: { deviceId: HALL, status: 'offline', lastSeenAt: '2026-10-04T09:00:05Z' },
};

const statuses: Schema<'DeviceStatusList'> = {
  items: [
    { deviceId: ROOM, status: 'online' },
    { deviceId: HALL, status: 'offline', lastSeenAt: '2026-10-04T09:00:05Z' },
    { deviceId: NEW, status: 'unknown' },
  ],
};

function dashboardApi(readings: Schema<'LatestReading'>[] = [fresh, stale], user: Schema<'CurrentUser'> = owner) {
  return mockApi({
    'GET /me': () => json(200, user),
    [`GET ${DEVICES}`]: () => json(200, { items: devices, nextCursor: null }),
    [`GET ${LATEST}`]: () => json(200, { items: readings }),
    [`GET ${STATUS}`]: () => json(200, statuses),
  });
}

function rowOf(name: string): HTMLElement {
  const row = screen.getByRole('link', { name }).closest('tr');
  if (row === null) throw new Error(`нет строки ${name}`);
  return row;
}

describe('DashboardPage', () => {
  it('показывает по строке на устройство: значения, индекс, связь, устаревание, тревоги', async () => {
    const api = dashboardApi();
    renderAt('/');

    expect(await screen.findByRole('link', { name: 'Переговорная' })).toBeInTheDocument();

    const room = within(rowOf('Переговорная'));
    expect(room.getByText('ALV-0001')).toBeInTheDocument();
    expect(room.getByText('в сети')).toBeInTheDocument();
    // Разряды разделены неразрывным пробелом; Testing Library сводит
    // пробельные символы к обычному пробелу.
    expect(room.getByText('1 012')).toBeInTheDocument();
    // float32 сервера округлён до десятых.
    expect(room.getByText('22,4')).toBeInTheDocument();
    expect(room.getByText('42')).toBeInTheDocument();
    expect(room.getByText('72')).toBeInTheDocument();
    expect(room.getByText('Приемлемое')).toBeInTheDocument();
    expect(room.getByText('04.10.2026, 11:03:15')).toBeInTheDocument();
    expect(room.queryByText('устарело')).not.toBeInTheDocument();
    expect(room.getByRole('link', { name: 'Открытых тревог: 2' })).toHaveAttribute('href', '/alerts');
    expect(screen.getByRole('link', { name: 'Переговорная' })).toHaveAttribute('href', `/devices/${ROOM}`);

    // Без помещения подпись — серийный номер.
    const hall = within(rowOf('ALV-0002'));
    // Текст значка — во вложенном элементе, подсказка title — на самом значке.
    expect(hall.getByText('не в сети').closest('[title]')).toHaveAttribute('title', 'Последний сигнал: 04.10.2026, 09:00:05');
    expect(hall.getByText('устарело')).toBeInTheDocument();
    expect(hall.getByText('Хорошее')).toBeInTheDocument();

    // Показаний ещё нет — строка есть, состояние «нет сведений», а не «не в сети».
    const fresh = within(rowOf('Склад'));
    expect(fresh.getByText('Показаний ещё не было')).toBeInTheDocument();
    expect(fresh.getByText('нет сведений')).toBeInTheDocument();

    // Порядок строк — по подписи (кириллица раньше латиницы).
    const names = screen.getAllByRole('row').slice(1).map((r) => within(r).getAllByRole('link')[0]!.textContent);
    expect(names).toEqual(['Переговорная', 'Склад', 'ALV-0002']);

    expect(api.calls(`GET ${DEVICES}`)[0]?.query.get('limit')).toBe('200');
    expect(api.unhandled).toEqual([]);
  });

  it('собирает все страницы списка устройств', async () => {
    const api = dashboardApi([]);
    api.on(`GET ${DEVICES}`, (request) =>
      new URL(request.url).searchParams.get('cursor') === 'page-2'
        ? json(200, { items: [devices[2]], nextCursor: null })
        : json(200, { items: devices.slice(0, 2), nextCursor: 'page-2' }),
    );
    renderAt('/');

    expect(await screen.findByRole('link', { name: 'Склад' })).toBeInTheDocument();
    expect(screen.getAllByRole('row')).toHaveLength(4);
    expect(api.calls(`GET ${DEVICES}`).map((c) => c.query.get('cursor'))).toEqual([null, 'page-2']);
  });

  it('без устройств предлагает привязать устройство', async () => {
    const api = dashboardApi([]);
    api.on(`GET ${DEVICES}`, () => json(200, { items: [], nextCursor: null }));
    api.on(`GET ${STATUS}`, () => json(200, { items: [] }));
    renderAt('/');

    expect(await screen.findByText('В организации пока нет устройств')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Привязать устройство' })).toHaveAttribute('href', '/devices/bind');
    expect(screen.queryByRole('table')).not.toBeInTheDocument();
  });

  it('US-904: роль только на площадке — строки, отданные сервером, без привязки при пустом перечне', async () => {
    const engineer = siteMember([{ siteId: SITE_A, siteName: 'Корпус А', role: 'viewer' }]);
    // Сервер сужает перечни до площадок пользователя (FR-10a): клиент
    // показывает то, что пришло, и не дозапрашивает организацию.
    const api = dashboardApi([fresh], engineer);
    api.on(`GET ${DEVICES}`, () => json(200, { items: [{ ...devices[0]!, siteId: SITE_A }], nextCursor: null }));
    api.on(`GET ${STATUS}`, () => json(200, { items: [statuses.items[0]] }));
    renderAt('/');

    expect(await screen.findByRole('link', { name: 'Переговорная' })).toBeInTheDocument();
    expect(screen.getAllByRole('row')).toHaveLength(2);
    expect(api.calls(`GET ${DEVICES}`)[0]?.query.has('includeUnassigned')).toBe(false);

    api.on(`GET ${DEVICES}`, () => json(200, { items: [], nextCursor: null }));
    api.on(`GET ${LATEST}`, () => json(200, { items: [] }));
    api.on(`GET ${STATUS}`, () => json(200, { items: [] }));
    await userEvent.click(screen.getByRole('button', { name: 'Обновить' }));
    expect(await screen.findByText('На ваших площадках пока нет устройств')).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Привязать устройство' })).not.toBeInTheDocument();
  });

  it('наблюдатель организации без устройств — без кнопки привязки', async () => {
    const api = dashboardApi([], member('viewer'));
    api.on(`GET ${DEVICES}`, () => json(200, { items: [], nextCursor: null }));
    api.on(`GET ${STATUS}`, () => json(200, { items: [] }));
    renderAt('/');

    expect(await screen.findByText(/Привязать устройство может владелец или администратор/)).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Привязать устройство' })).not.toBeInTheDocument();
  });

  it('обновляется каждые 30 с', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const api = dashboardApi();
    renderAt('/');
    expect(await screen.findByText('1 012')).toBeInTheDocument();
    expect(api.calls(`GET ${LATEST}`)).toHaveLength(1);

    api.on(`GET ${LATEST}`, () => json(200, { items: [{ ...fresh, co2Ppm: 1340 }, stale] }));
    await act(() => vi.advanceTimersByTimeAsync(30_000));

    expect(await screen.findByText('1 340')).toBeInTheDocument();
    expect(api.calls(`GET ${LATEST}`)).toHaveLength(2);
    expect(api.calls(`GET ${DEVICES}`)).toHaveLength(2);
    expect(api.calls(`GET ${STATUS}`)).toHaveLength(2);
  });

  it('при ошибке первой загрузки показывает пояснение и даёт повторить', async () => {
    const api = dashboardApi();
    api.on(`GET ${LATEST}`, () => problem(403, 'forbidden', { detail: 'Операция не разрешена.' }));
    renderAt('/');

    const alert = await screen.findByRole('alert');
    expect(alert).toHaveTextContent('Не удалось загрузить показания');
    expect(alert).toHaveTextContent('Операция не разрешена.');

    api.on(`GET ${LATEST}`, () => json(200, { items: [fresh, stale] }));
    await userEvent.click(screen.getByRole('button', { name: 'Повторить' }));
    expect(await screen.findByRole('link', { name: 'Переговорная' })).toBeInTheDocument();
  });

  it('при ошибке фонового обновления оставляет прежние данные с пометкой', async () => {
    const api = dashboardApi();
    renderAt('/');
    expect(await screen.findByText('1 012')).toBeInTheDocument();

    api.on(`GET ${STATUS}`, () => problem(403, 'forbidden', { detail: 'Операция не разрешена.' }));
    await userEvent.click(screen.getByRole('button', { name: 'Обновить' }));

    expect(await screen.findByText('Данные не обновились')).toBeInTheDocument();
    expect(screen.getByText(/Операция не разрешена\. Показаны данные на/)).toBeInTheDocument();
    expect(screen.getByText('1 012')).toBeInTheDocument();
  });
});
