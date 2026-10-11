import type { Schema } from '@alveola/api-client';
import { fireEvent, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { json, mockApi, problem } from '../test/api.ts';
import {
  CSRF_TOKEN,
  ORG_ID,
  SITES,
  SITE_A,
  SITE_B,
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

beforeEach(() => {
  setCsrfCookie();
});

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
  clearCsrfCookie();
});

const ROOM = '0192f0c8-0000-7000-8000-0000000000a1';
const HALL = '0192f0c8-0000-7000-8000-0000000000a2';
/** Устройство, отвязанное от организации: его тревоги остаются в журнале. */
const GONE = '0192f0c8-0000-7000-8000-0000000000a9';
const DEVICES = `/organizations/${ORG_ID}/devices`;
const STATUS = `/organizations/${ORG_ID}/devices/status`;
const ALERTS = `/organizations/${ORG_ID}/alerts`;

const devices: Schema<'Device'>[] = [
  { deviceId: ROOM, serialNumber: 'ALV-0001', room: 'Переговорная', status: 'bound', siteId: null, bindingGeneration: 1 },
  { deviceId: HALL, serialNumber: 'ALV-0002', status: 'bound', siteId: null, bindingGeneration: 1 },
];

const breach: Schema<'Alert'> = {
  id: '0192f0c8-0000-7000-8000-0000000000e1',
  deviceId: ROOM,
  siteId: null,
  ruleId: '0192f0c8-0000-7000-8000-0000000000b1',
  kind: 'thresholdBreach',
  state: 'firing',
  severity: 'critical',
  metric: 'co2Ppm',
  value: 1240,
  threshold: 1000,
  repeatIndex: 2,
  triggeredAt: '2026-10-04T10:00:00Z',
};

const offline: Schema<'Alert'> = {
  id: '0192f0c8-0000-7000-8000-0000000000e2',
  deviceId: HALL,
  siteId: null,
  ruleId: null,
  kind: 'deviceOffline',
  state: 'acknowledged',
  severity: 'warning',
  metric: null,
  value: null,
  threshold: null,
  repeatIndex: 0,
  triggeredAt: '2026-10-04T09:00:00Z',
  acknowledgedAt: '2026-10-04T09:05:00Z',
  acknowledgedByUserId: '0192f0c8-0000-7000-8000-000000000010',
};

const closed: Schema<'Alert'> = {
  ...breach,
  id: '0192f0c8-0000-7000-8000-0000000000e3',
  deviceId: GONE,
  metric: 'aqi',
  value: 160,
  threshold: 150,
  state: 'resolved',
  resolution: 'deviceUnbound',
  triggeredAt: '2026-10-03T08:00:00Z',
  resolvedAt: '2026-10-03T12:00:00Z',
};

function alertsApi(user: Schema<'CurrentUser'> = owner, items: Schema<'Alert'>[] = [breach, offline, closed]) {
  return mockApi({
    'GET /me': () => json(200, user),
    [`GET ${DEVICES}`]: () => json(200, { items: devices, nextCursor: null }),
    [`GET ${STATUS}`]: () => json(200, { items: [] }),
    [`GET ${ALERTS}`]: () => json(200, { items, nextCursor: null }),
    [`GET ${SITES}`]: () => json(200, sitesList(siteA, siteB)),
  });
}

function rowOf(text: string): HTMLElement {
  const row = screen.getByText(text).closest('tr');
  if (row === null) throw new Error(`нет строки ${text}`);
  return row;
}

describe('AlertsPage', () => {
  it('по умолчанию — открытые тревоги; потеря связи без метрики; отвязанное устройство без ссылок', async () => {
    const api = alertsApi();
    renderAt('/alerts');

    expect(await screen.findByText('CO₂ 1 240 ppm, порог 1 000 ppm')).toBeInTheDocument();
    const first = within(rowOf('CO₂ 1 240 ppm, порог 1 000 ppm'));
    expect(first.getByRole('link', { name: 'Переговорная' })).toHaveAttribute('href', `/devices/${ROOM}`);
    expect(first.getByRole('link', { name: '04.10.2026, 10:00:00' })).toHaveAttribute('href', `/alerts/${breach.id}`);
    expect(first.getByText('Критично')).toBeInTheDocument();
    expect(first.getByText('Активна')).toBeInTheDocument();

    const second = within(rowOf('Нет связи с устройством'));
    expect(second.getByText('Подтверждена')).toBeInTheDocument();
    expect(second.getByText('подтверждена 04.10.2026, 09:05:00')).toBeInTheDocument();
    // Подтверждать уже подтверждённую незачем.
    expect(second.queryByRole('button', { name: 'Подтвердить' })).not.toBeInTheDocument();

    // Тревога отвязанного устройства — в журнале, но карточкой не открыть (404).
    const third = within(screen.getByText('Отвязанное устройство').closest('tr')!);
    expect(third.getByText('закрыта 03.10.2026, 12:00:00: устройство отвязано')).toBeInTheDocument();
    expect(third.queryByRole('link')).not.toBeInTheDocument();

    const [call] = api.calls(`GET ${ALERTS}`);
    expect(call?.query.getAll('state')).toEqual(['firing', 'acknowledged']);
    expect(call?.query.get('limit')).toBe('50');
    expect(api.unhandled).toEqual([]);
  });

  it('оператор подтверждает активную тревогу; журнал перечитывается', async () => {
    const api = alertsApi(member('operator'));
    const acked: Schema<'Alert'> = {
      ...breach,
      state: 'acknowledged',
      acknowledgedAt: '2026-10-04T10:02:00Z',
      acknowledgedByUserId: '0192f0c8-0000-7000-8000-000000000010',
    };
    api.on(`POST ${ALERTS}/${breach.id}/ack`, () => {
      api.on(`GET ${ALERTS}`, () => json(200, { items: [acked, offline], nextCursor: null }));
      return json(200, acked);
    });
    renderAt('/alerts');

    await screen.findByText('CO₂ 1 240 ppm, порог 1 000 ppm');
    await userEvent.click(within(rowOf('CO₂ 1 240 ppm, порог 1 000 ppm')).getByRole('button', { name: 'Подтвердить' }));

    expect(await screen.findByText('подтверждена 04.10.2026, 10:02:00')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Подтвердить' })).not.toBeInTheDocument();
    const [ack] = api.calls(`POST ${ALERTS}/${breach.id}/ack`);
    expect(ack?.headers.get('X-CSRF-Token')).toBe(CSRF_TOKEN);
    expect(ack?.headers.get('Idempotency-Key')).toMatch(/^[0-9a-f-]{36}$/);
  });

  it('409 — «тревога уже закрыта», журнал перечитывается', async () => {
    const api = alertsApi();
    api.on(`POST ${ALERTS}/${breach.id}/ack`, () => {
      api.on(`GET ${ALERTS}`, () => json(200, { items: [offline], nextCursor: null }));
      return problem(409, 'conflict', { detail: 'Операция нарушает ограничение.' });
    });
    renderAt('/alerts');

    await screen.findByText('CO₂ 1 240 ppm, порог 1 000 ppm');
    await userEvent.click(screen.getByRole('button', { name: 'Подтвердить' }));

    expect(await screen.findByRole('alert')).toHaveTextContent('Тревога уже закрыта — подтверждать нечего.');
    await vi.waitFor(() => {
      expect(screen.queryByText('CO₂ 1 240 ppm, порог 1 000 ppm')).not.toBeInTheDocument();
    });
  });

  it('наблюдатель видит журнал без кнопки «Подтвердить»', async () => {
    alertsApi(member('viewer'));
    renderAt('/alerts');

    expect(await screen.findByText('CO₂ 1 240 ppm, порог 1 000 ppm')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Подтвердить' })).not.toBeInTheDocument();
  });

  it('фильтры: состояние, устройство, готовый и свой период', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true, toFake: ['Date'] });
    vi.setSystemTime(Date.UTC(2026, 9, 4, 12, 0, 0));
    const api = alertsApi();
    renderAt('/alerts');
    await screen.findByText('CO₂ 1 240 ppm, порог 1 000 ppm');
    const last = () => api.calls(`GET ${ALERTS}`).at(-1)!.query;

    // Добавить закрытые: все три состояния.
    await userEvent.click(screen.getByRole('checkbox', { name: 'Закрыта' }));
    await vi.waitFor(() => {
      expect(last().getAll('state')).toEqual(['firing', 'acknowledged', 'resolved']);
    });
    // Снять все — параметр state не передаётся.
    await userEvent.click(screen.getByRole('checkbox', { name: 'Активна' }));
    await userEvent.click(screen.getByRole('checkbox', { name: 'Подтверждена' }));
    await userEvent.click(screen.getByRole('checkbox', { name: 'Закрыта' }));
    await vi.waitFor(() => {
      expect(last().has('state')).toBe(false);
    });
    expect(screen.getByText('Состояние не выбрано — показаны тревоги во всех состояниях.')).toBeInTheDocument();

    await userEvent.selectOptions(screen.getByLabelText('Устройство'), 'ALV-0002');
    await vi.waitFor(() => {
      expect(last().get('deviceId')).toBe(HALL);
    });

    // Окно «за 24 ч» отсчитывается от момента выбора (часы в тесте идут
    // от 04.10.2026 12:00 UTC); конец открыт — новые тревоги попадут в
    // журнал при автообновлении.
    await userEvent.selectOptions(screen.getByLabelText('Период'), 'За 24 ч');
    await vi.waitFor(() => {
      expect(last().has('from')).toBe(true);
    });
    const lag = Date.parse(last().get('from')!) - (Date.UTC(2026, 9, 4, 12, 0, 0) - 86_400_000);
    expect(lag).toBeGreaterThanOrEqual(0);
    expect(lag).toBeLessThan(5_000);
    expect(last().has('to')).toBe(false);

    await userEvent.selectOptions(screen.getByLabelText('Период'), 'Свой период');
    fireEvent.change(screen.getByLabelText('С'), { target: { value: '2026-10-01T00:00' } });
    fireEvent.change(screen.getByLabelText('По'), { target: { value: '2026-09-30T00:00' } });
    await userEvent.click(screen.getByRole('button', { name: 'Показать' }));
    expect(screen.getByText('Начало периода должно быть раньше конца')).toBeInTheDocument();

    fireEvent.change(screen.getByLabelText('По'), { target: { value: '2026-10-02T00:00' } });
    await userEvent.click(screen.getByRole('button', { name: 'Показать' }));
    await vi.waitFor(() => {
      expect(last().get('to')).toBe('2026-10-02T00:00:00.000Z');
    });
    expect(last().get('from')).toBe('2026-10-01T00:00:00.000Z');
    expect(last().get('deviceId')).toBe(HALL);
  });

  it('«Показать ещё» запрашивает следующую страницу по nextCursor', async () => {
    const api = alertsApi();
    api.on(`GET ${ALERTS}`, (request) =>
      new URL(request.url).searchParams.get('cursor') === 'page-2'
        ? json(200, { items: [offline], nextCursor: null })
        : json(200, { items: [breach], nextCursor: 'page-2' }),
    );
    renderAt('/alerts');

    await screen.findByText('CO₂ 1 240 ppm, порог 1 000 ppm');
    expect(screen.queryByText('Нет связи с устройством')).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Показать ещё' }));

    expect(await screen.findByText('Нет связи с устройством')).toBeInTheDocument();
    expect(screen.getByText('CO₂ 1 240 ppm, порог 1 000 ppm')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Показать ещё' })).not.toBeInTheDocument();
    expect(api.calls(`GET ${ALERTS}`).map((c) => c.query.get('cursor'))).toEqual([null, 'page-2']);
  });

  it('отбор по площадке — siteIds в запросе (FR-57)', async () => {
    const api = alertsApi();
    renderAt('/alerts');

    const filter = await screen.findByRole('combobox', { name: 'Площадка' });
    expect(within(filter).getAllByRole('option').map((o) => o.textContent)).toEqual([
      'Все площадки',
      'Корпус А',
      'Корпус Б',
    ]);
    expect(api.calls(`GET ${ALERTS}`)[0]?.query.has('siteIds')).toBe(false);
    await userEvent.selectOptions(filter, SITE_B);
    await vi.waitFor(() => {
      expect(api.calls(`GET ${ALERTS}`).at(-1)?.query.get('siteIds')).toBe(SITE_B);
    });
  });

  it('роль на площадке: «Подтвердить» только у тревог площадки, где дежурный или администратор', async () => {
    const onA: Schema<'Alert'> = { ...breach, siteId: SITE_A };
    const onB: Schema<'Alert'> = {
      ...breach,
      id: '0192f0c8-0000-7000-8000-0000000000e4',
      deviceId: HALL,
      siteId: SITE_B,
      value: 1500,
    };
    alertsApi(
      siteMember([
        { siteId: SITE_A, siteName: 'Корпус А', role: 'operator' },
        { siteId: SITE_B, siteName: 'Корпус Б', role: 'viewer' },
      ]),
      [onA, onB],
    );
    renderAt('/alerts');

    // Значения — с неразрывным пробелом разрядов (formatNumber): поиск по \s.
    const a = (await screen.findByText(/CO₂ 1\s240 ppm/)).closest('tr')!;
    expect(within(a).getByRole('button', { name: 'Подтвердить' })).toBeInTheDocument();
    const b = screen.getByText(/CO₂ 1\s500 ppm/).closest('tr')!;
    expect(within(b).queryByRole('button', { name: 'Подтвердить' })).not.toBeInTheDocument();
  });

  it('пустой журнал', async () => {
    alertsApi(owner, []);
    renderAt('/alerts');

    expect(await screen.findByText('Тревог с такими условиями нет.')).toBeInTheDocument();
  });
});
