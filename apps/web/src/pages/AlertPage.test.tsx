import type { Schema } from '@alveola/api-client';
import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { json, mockApi, problem } from '../test/api.ts';
import { ORG_ID, clearCsrfCookie, member, owner, setCsrfCookie } from '../test/fixtures.ts';
import { renderAt } from '../test/render.tsx';

beforeEach(() => {
  setCsrfCookie();
});

afterEach(() => {
  vi.unstubAllGlobals();
  clearCsrfCookie();
});

const ALERT_ID = '0192f0c8-0000-7000-8000-0000000000e1';
const DEVICE_ID = '0192f0c8-0000-7000-8000-0000000000a1';
const ALERT = `/organizations/${ORG_ID}/alerts/${ALERT_ID}`;

const firing: Schema<'Alert'> = {
  id: ALERT_ID,
  deviceId: DEVICE_ID,
  siteId: null,
  ruleId: '0192f0c8-0000-7000-8000-0000000000b1',
  kind: 'thresholdBreach',
  state: 'firing',
  severity: 'warning',
  metric: 'humidityPct',
  value: 22.399999618530273,
  threshold: 30,
  repeatIndex: 1,
  triggeredAt: '2026-10-04T10:00:00Z',
};

describe('AlertPage', () => {
  it('карточка: что, когда, сколько напоминаний; подтверждение', async () => {
    const api = mockApi({
      'GET /me': () => json(200, owner),
      [`GET ${ALERT}`]: () => json(200, firing),
    });
    api.on(`POST ${ALERT}/ack`, () => {
      const acked = { ...firing, state: 'acknowledged', acknowledgedAt: '2026-10-04T10:07:00Z' };
      api.on(`GET ${ALERT}`, () => json(200, acked));
      return json(200, acked);
    });
    renderAt(`/alerts/${ALERT_ID}`);

    expect(await screen.findByRole('heading', { name: 'Влажность 22 %, порог 30 %' })).toBeInTheDocument();
    expect(screen.getByText('Активна')).toBeInTheDocument();
    expect(screen.getByText('04.10.2026, 10:00:00')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Страница устройства' })).toHaveAttribute('href', `/devices/${DEVICE_ID}`);

    await userEvent.click(screen.getByRole('button', { name: 'Подтвердить' }));

    expect(await screen.findByText('04.10.2026, 10:07:00')).toBeInTheDocument();
    expect(screen.getByText('Подтверждена')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Подтвердить' })).not.toBeInTheDocument();
  });

  it('наблюдателю кнопки «Подтвердить» нет', async () => {
    mockApi({ 'GET /me': () => json(200, member('viewer')), [`GET ${ALERT}`]: () => json(200, firing) });
    renderAt(`/alerts/${ALERT_ID}`);

    expect(await screen.findByText('Активна')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Подтвердить' })).not.toBeInTheDocument();
  });

  it('403 — роль сменили, пока страница открыта', async () => {
    const api = mockApi({ 'GET /me': () => json(200, owner), [`GET ${ALERT}`]: () => json(200, firing) });
    api.on(`POST ${ALERT}/ack`, () => problem(403, 'forbidden', { detail: 'Операция не разрешена.' }));
    renderAt(`/alerts/${ALERT_ID}`);

    await userEvent.click(await screen.findByRole('button', { name: 'Подтвердить' }));

    expect(await screen.findByRole('alert')).toHaveTextContent('Подтверждать тревоги могут владелец, администраторы и операторы');
  });

  it('404 — тревоги нет или устройство отвязано; ведёт в журнал', async () => {
    mockApi({
      'GET /me': () => json(200, owner),
      [`GET ${ALERT}`]: () => problem(404, 'not-found', { detail: 'Ресурс не найден или недоступен.' }),
    });
    renderAt(`/alerts/${ALERT_ID}`);

    const alert = await screen.findByRole('alert');
    expect(alert).toHaveTextContent('Тревога недоступна');
    expect(alert).toHaveTextContent('отвязано от организации');
    expect(screen.getByRole('link', { name: '← Журнал тревог' })).toHaveAttribute('href', '/alerts');
  });
});
