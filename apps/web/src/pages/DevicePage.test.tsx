import type { Schema } from '@alveola/api-client';
import { fireEvent, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { ThresholdRule } from '../rules.ts';
import { json, mockApi, problem } from '../test/api.ts';
import {
  CSRF_TOKEN,
  ORG_ID,
  SITES,
  SITE_A,
  clearCsrfCookie,
  member,
  owner,
  setCsrfCookie,
  siteA,
  siteB,
  siteMember,
  sitesList,
} from '../test/fixtures.ts';
import { renderAt } from '../test/render.tsx';

afterEach(() => {
  vi.unstubAllGlobals();
});

const DEVICE_ID = '0192f0c8-0000-7000-8000-0000000000a1';
const DEVICE = `/organizations/${ORG_ID}/devices/${DEVICE_ID}`;
const HISTORY = `${DEVICE}/telemetry/history`;
const RULES = `/organizations/${ORG_ID}/rules`;
const T0 = Date.UTC(2026, 9, 3, 0, 0, 0);

const device: Schema<'Device'> = {
  deviceId: DEVICE_ID,
  serialNumber: 'ALV-0001',
  room: 'Переговорная',
  status: 'bound',
  siteId: null,
  bindingGeneration: 1,
};

function hourly(count: number, version = 2): Schema<'AggregatePoint'>[] {
  return Array.from({ length: count }, (_, i) => ({
    timestamp: new Date(T0 + i * 3_600_000).toISOString(),
    samples: 120,
    co2Ppm: { avg: 600 + i, max: 700 + i },
    temperatureC: { avg: 21, max: 22 },
    humidityPct: { avg: 40, max: 42 },
    aqi: { avg: 30, max: 35 },
    aqiFormulaVersion: version,
  }));
}

function rawPoints(count: number): Schema<'RawPoint'>[] {
  return Array.from({ length: count }, (_, i) => ({
    timestamp: new Date(T0 + i * 10_000).toISOString(),
    co2Ppm: 600,
    temperatureC: 21.5,
    humidityPct: 40,
    aqi: 30,
    aqiFormulaVersion: 2,
  }));
}

function historyOf(
  resolution: Schema<'TelemetryHistory'>['resolution'],
  points: Schema<'TelemetryHistory'>['points'],
  extra: Partial<Schema<'TelemetryHistory'>> = {},
): Schema<'TelemetryHistory'> {
  return { deviceId: DEVICE_ID, resolution, aqiFormulaVersions: points.length ? [2] : [], comparable: true, points, ...extra };
}

function deviceApi(
  respond: (resolution: string | null, query: URLSearchParams) => Response,
  user: Schema<'CurrentUser'> = owner,
) {
  return mockApi({
    'GET /me': () => json(200, user),
    [`GET ${DEVICE}`]: () => json(200, device),
    // Правила устройства (R0.9.5) — над графиком.
    [`GET ${RULES}`]: () => json(200, { items: [], nextCursor: null }),
    [`GET ${HISTORY}`]: (request) => {
      const query = new URL(request.url).searchParams;
      return respond(query.get('resolution'), query);
    },
    // Площадки (R1.3.12) — подпись площадки устройства и её выбор.
    [`GET ${SITES}`]: () => json(200, sitesList(siteA, siteB)),
  });
}

/** Подписи рядов в легенде uPlot (первая — ось времени). */
function legendLabels(): string[] {
  const chart = screen.getByTestId('history-chart');
  return [...chart.querySelectorAll('.u-legend .u-label')].map((l) => l.textContent);
}

describe('DevicePage', () => {
  it('по умолчанию — неделя по часам: среднее, максимум и число показаний', async () => {
    const api = deviceApi(() => json(200, historyOf('hour', hourly(168))));
    renderAt(`/devices/${DEVICE_ID}`);

    expect(await screen.findByRole('heading', { name: 'Переговорная' })).toBeInTheDocument();
    expect(await screen.findByText(/^168 точек · По часам/)).toBeInTheDocument();
    expect(legendLabels()).toEqual(['Время', 'CO₂, среднее', 'CO₂, максимум', 'Показаний в интервале']);

    const [call] = api.calls(`GET ${HISTORY}`);
    expect(call?.query.get('resolution')).toBe('hour');
    expect(call?.query.get('maxPoints')).toBe('20000');
    const from = Date.parse(call?.query.get('from') ?? '');
    const to = Date.parse(call?.query.get('to') ?? '');
    expect(to - from).toBe(7 * 86_400_000);
    expect(api.unhandled).toEqual([]);
  });

  it('сырые показания — другая схема точки и один ряд', async () => {
    const api = deviceApi((resolution) =>
      resolution === 'raw' ? json(200, historyOf('raw', rawPoints(8640))) : json(200, historyOf('hour', hourly(24))),
    );
    renderAt(`/devices/${DEVICE_ID}`);
    await screen.findByText(/точек · По часам/);

    await userEvent.click(within(screen.getByRole('radiogroup', { name: 'Период' })).getByLabelText('24 ч'));
    await userEvent.click(within(screen.getByRole('radiogroup', { name: 'Разрешение' })).getByLabelText('Показания'));

    expect(await screen.findByText(/^8640 точек · Показания/)).toBeInTheDocument();
    expect(legendLabels()).toEqual(['Время', 'CO₂']);
    const last = api.calls(`GET ${HISTORY}`).at(-1);
    expect(Date.parse(last?.query.get('to') ?? '') - Date.parse(last?.query.get('from') ?? '')).toBe(86_400_000);
  });

  it('на 400 с allowedResolution перезапрашивает в допустимом разрешении и сообщает об этом', async () => {
    const api = deviceApi((resolution) =>
      resolution === 'raw'
        ? problem(400, 'bad-request', {
            detail: 'Окно шире допустимого для разрешения raw.',
            allowedResolution: 'hour',
            maxWindowSeconds: 86_400,
          })
        : json(200, historyOf('hour', hourly(168))),
    );
    renderAt(`/devices/${DEVICE_ID}`);
    await screen.findByText(/точек · По часам/);

    await userEvent.click(within(screen.getByRole('radiogroup', { name: 'Разрешение' })).getByLabelText('Показания'));

    expect(await screen.findByText('Разрешение изменено')).toBeInTheDocument();
    expect(
      screen.getByText(/Разрешение «Показания» недоступно для выбранного периода \(окно не шире 24 ч\)/),
    ).toHaveTextContent('показаны данные «По часам»');
    expect(api.calls(`GET ${HISTORY}`).map((c) => c.query.get('resolution'))).toEqual(['hour', 'raw', 'hour']);
    expect(screen.queryByText('Не удалось загрузить историю')).not.toBeInTheDocument();
  });

  it('пустой ряд с availableFrom — «данные доступны с …», а не «показаний не было»', async () => {
    deviceApi(() => json(200, historyOf('day', [], { availableFrom: '2026-07-06T00:00:00Z' })));
    renderAt(`/devices/${DEVICE_ID}`);

    expect(await screen.findByText(/Данные доступны с 06\.07\.2026, 00:00:00/)).toBeInTheDocument();
    expect(screen.getByText('За доступную часть периода показаний нет.')).toBeInTheDocument();
    expect(screen.queryByTestId('history-chart')).not.toBeInTheDocument();
  });

  it('пустой ряд без availableFrom — показаний за период не было', async () => {
    deviceApi(() => json(200, historyOf('hour', [])));
    renderAt(`/devices/${DEVICE_ID}`);

    expect(await screen.findByText('За выбранный период показаний нет.')).toBeInTheDocument();
    expect(screen.queryByText(/Данные доступны с/)).not.toBeInTheDocument();
  });

  it('смена методики индекса: ряды по версиям и отметка границы', async () => {
    const points = [...hourly(3, 1), ...hourly(3, 2).map((p, i) => ({ ...p, timestamp: new Date(T0 + (i + 3) * 3_600_000).toISOString() }))];
    deviceApi(() => json(200, historyOf('hour', points, { aqiFormulaVersions: [1, 2], comparable: false })));
    renderAt(`/devices/${DEVICE_ID}`);
    await screen.findByText(/точек · По часам/);

    // Для CO₂ смена методики индекса не важна — пояснения нет.
    expect(screen.queryByText('Смена методики расчёта индекса')).not.toBeInTheDocument();

    await userEvent.click(within(screen.getByRole('radiogroup', { name: 'Показатель' })).getByLabelText('Индекс'));

    expect(await screen.findByText('Смена методики расчёта индекса')).toBeInTheDocument();
    expect(screen.getByText('Смена методики 1 → 2: 03.10.2026, 03:00:00')).toBeInTheDocument();
    expect(legendLabels()).toEqual([
      'Время',
      'Индекс, методика 1, среднее',
      'Индекс, методика 1, максимум',
      'Индекс, методика 2, среднее',
      'Индекс, методика 2, максимум',
      'Показаний в интервале',
    ]);
  });

  it('свой период: проверяет границы и запрашивает заданное окно', async () => {
    const api = deviceApi(() => json(200, historyOf('hour', hourly(3))));
    renderAt(`/devices/${DEVICE_ID}`);
    await screen.findByText(/точек · По часам/);

    await userEvent.click(within(screen.getByRole('radiogroup', { name: 'Период' })).getByLabelText('Свой'));
    fireEvent.change(screen.getByLabelText('Начало'), { target: { value: '2026-10-02T10:00' } });
    fireEvent.change(screen.getByLabelText('Конец'), { target: { value: '2026-10-02T09:00' } });
    await userEvent.click(screen.getByRole('button', { name: 'Показать' }));
    expect(screen.getByText('Начало периода должно быть раньше конца')).toBeInTheDocument();

    fireEvent.change(screen.getByLabelText('Конец'), { target: { value: '2026-10-02T13:00' } });
    await userEvent.click(screen.getByRole('button', { name: 'Показать' }));

    await vi.waitFor(() => {
      expect(api.calls(`GET ${HISTORY}`).at(-1)?.query.get('from')).toBe('2026-10-02T10:00:00.000Z');
    });
    expect(api.calls(`GET ${HISTORY}`).at(-1)?.query.get('to')).toBe('2026-10-02T13:00:00.000Z');
  });

  it('прочие отказы — сообщение с пояснением сервера', async () => {
    deviceApi(() => problem(400, 'bad-request', { detail: 'Начало периода должно быть раньше конца.' }));
    renderAt(`/devices/${DEVICE_ID}`);

    const alert = await screen.findByRole('alert');
    expect(alert).toHaveTextContent('Не удалось загрузить историю');
    expect(alert).toHaveTextContent('Начало периода должно быть раньше конца.');
  });

  it('чужое или несуществующее устройство — 404 без истории', async () => {
    const api = mockApi({
      'GET /me': () => json(200, owner),
      [`GET ${DEVICE}`]: () => problem(404, 'not-found', { detail: 'Ресурс не найден или недоступен.' }),
    });
    renderAt(`/devices/${DEVICE_ID}`);

    expect(await screen.findByRole('alert')).toHaveTextContent('Ресурс не найден или недоступен.');
    expect(api.calls(`GET ${HISTORY}`)).toHaveLength(0);
  });
});

describe('DevicePage — правила устройства', () => {
  beforeEach(() => {
    setCsrfCookie();
  });

  afterEach(() => {
    clearCsrfCookie();
  });

  const created: ThresholdRule = {
    id: '0192f0c8-0000-7000-8000-0000000000b1',
    scope: 'device',
    deviceId: DEVICE_ID,
    metric: 'co2Ppm',
    operator: 'gt',
    value: 1000,
    hysteresisValue: null,
    forDurationSec: 60,
    repeatIntervalSec: 900,
    severity: 'warning',
    enabled: true,
    effectiveSiteId: null,
    createdAt: '2026-10-04T10:00:00Z',
  };

  it('NFR-USAB-1: правило «CO₂ > 1000» (US-501) — два действия от открытия страницы', async () => {
    const api = deviceApi(() => json(200, historyOf('hour', hourly(3))));
    let rules: ThresholdRule[] = [];
    api.on(`GET ${RULES}`, () => json(200, { items: rules, nextCursor: null }));
    api.on(`POST ${RULES}`, () => {
      rules = [created];
      return json(201, created);
    });
    renderAt(`/devices/${DEVICE_ID}`);

    expect(await screen.findByText(/Правил нет: тревоги по показаниям не создаются/)).toBeInTheDocument();
    // Действие 1.
    await userEvent.click(screen.getByRole('button', { name: 'Добавить правило' }));
    // Устройство задано страницей — поля выбора нет.
    expect(within(screen.getByRole('dialog')).queryByLabelText('Устройство')).not.toBeInTheDocument();
    // Действие 2.
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Сохранить' }));

    expect(await screen.findByText('CO₂ > 1 000 ppm')).toBeInTheDocument();
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    const [post] = api.calls(`POST ${RULES}`);
    expect(post?.body).toEqual({
      scope: 'device',
      deviceId: DEVICE_ID,
      metric: 'co2Ppm',
      operator: 'gt',
      value: 1000,
      hysteresisValue: null,
      forDurationSec: null,
      repeatIntervalSec: null,
      severity: 'warning',
    });
    expect(post?.headers.get('X-CSRF-Token')).toBe(CSRF_TOKEN);
    // Перечень — только правила этого устройства.
    expect(api.calls(`GET ${RULES}`).every((c) => c.query.get('deviceId') === DEVICE_ID)).toBe(true);
  });

  it('наблюдатель видит правила без кнопок изменения', async () => {
    const api = deviceApi(() => json(200, historyOf('hour', hourly(3))), member('viewer'));
    api.on(`GET ${RULES}`, () => json(200, { items: [created], nextCursor: null }));
    renderAt(`/devices/${DEVICE_ID}`);

    expect(await screen.findByText('CO₂ > 1 000 ppm')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Добавить правило' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /^Изменить правило/ })).not.toBeInTheDocument();
  });
});

describe('DevicePage — площадка устройства (US-206)', () => {
  beforeEach(() => {
    setCsrfCookie();
  });

  afterEach(() => {
    clearCsrfCookie();
  });

  it('владелец закрепляет устройство за площадкой; площадка — ссылка на её страницу', async () => {
    const api = deviceApi(() => json(200, historyOf('hour', hourly(3))));
    api.on(`PUT ${DEVICE}/site`, () => json(200, { ...device, siteId: SITE_A }));
    renderAt(`/devices/${DEVICE_ID}`);

    expect(await screen.findByText('Площадка: не закреплено')).toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Изменить площадку' }));
    const dialog = screen.getByRole('dialog', { name: 'Площадка устройства' });
    await userEvent.selectOptions(within(dialog).getByRole('combobox', { name: 'Площадка' }), SITE_A);
    api.on(`GET ${DEVICE}`, () => json(200, { ...device, siteId: SITE_A }));
    await userEvent.click(within(dialog).getByRole('button', { name: 'Закрепить' }));

    expect(await screen.findByRole('link', { name: 'Корпус А' })).toHaveAttribute('href', `/sites/${SITE_A}`);
    expect(api.calls(`PUT ${DEVICE}/site`)[0]?.body).toEqual({ siteId: SITE_A });
  });

  it('администратор площадки открепляет своё устройство и уходит к перечню: доступа больше нет', async () => {
    const api = deviceApi(
      () => json(200, historyOf('hour', hourly(3))),
      siteMember([{ siteId: SITE_A, siteName: 'Корпус А', role: 'admin' }]),
    );
    api.on(`GET ${DEVICE}`, () => json(200, { ...device, siteId: SITE_A }));
    api.on(`DELETE ${DEVICE}/site`, () => json(200, { ...device, siteId: null }));
    api.on(`GET /organizations/${ORG_ID}/devices`, () => json(200, { items: [], nextCursor: null }));
    api.on(`GET /organizations/${ORG_ID}/devices/status`, () => json(200, { items: [] }));
    const { router } = renderAt(`/devices/${DEVICE_ID}`);

    await userEvent.click(await screen.findByRole('button', { name: 'Изменить площадку' }));
    const dialog = screen.getByRole('dialog', { name: 'Площадка устройства' });
    expect(within(dialog).getByRole('alert')).toHaveTextContent('Вы потеряете доступ к устройству');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Открепить' }));

    expect(await screen.findByRole('heading', { name: 'Устройства' })).toBeInTheDocument();
    expect(router.state.location.pathname).toBe('/devices');
    expect(api.calls(`DELETE ${DEVICE}/site`)).toHaveLength(1);
  });

  it('наблюдатель площадки — без «Изменить площадку»', async () => {
    const api = deviceApi(
      () => json(200, historyOf('hour', hourly(3))),
      siteMember([{ siteId: SITE_A, siteName: 'Корпус А', role: 'viewer' }]),
    );
    api.on(`GET ${DEVICE}`, () => json(200, { ...device, siteId: SITE_A }));
    renderAt(`/devices/${DEVICE_ID}`);

    expect(await screen.findByRole('link', { name: 'Корпус А' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Изменить площадку' })).not.toBeInTheDocument();
  });
});
