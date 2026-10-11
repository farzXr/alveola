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

  it('ручное закрытие: комментарий обязателен, после закрытия он в карточке', async () => {
    const api = mockApi({
      'GET /me': () => json(200, owner),
      [`GET ${ALERT}`]: () => json(200, firing),
    });
    api.on(`POST ${ALERT}/resolve`, () => {
      const resolved = {
        ...firing,
        state: 'resolved',
        resolution: 'manual',
        resolvedAt: '2026-10-04T11:00:00Z',
        resolvedByUserId: owner.userId,
        resolutionComment: 'Датчик снят',
      };
      api.on(`GET ${ALERT}`, () => json(200, resolved));
      return json(200, resolved);
    });
    renderAt(`/alerts/${ALERT_ID}`);

    await userEvent.click(await screen.findByRole('button', { name: 'Закрыть' }));
    const submit = await screen.findByRole('button', { name: 'Закрыть тревогу' });
    expect(submit).toBeDisabled();
    await userEvent.type(screen.getByRole('textbox', { name: /Комментарий/ }), 'Датчик снят');
    await userEvent.click(submit);

    expect(await screen.findByText('Датчик снят')).toBeInTheDocument();
    expect(screen.getByText('Закрыта')).toBeInTheDocument();
    expect(screen.getByText('04.10.2026, 11:00:00: закрыта вручную')).toBeInTheDocument();
    expect(api.calls(`POST ${ALERT}/resolve`)[0]?.body).toEqual({ comment: 'Датчик снят' });
    expect(screen.queryByRole('button', { name: 'Закрыть' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Подтвердить' })).not.toBeInTheDocument();
  });

  it('ручное закрытие: 422 — под полем комментария, 409 — своими словами', async () => {
    const api = mockApi({ 'GET /me': () => json(200, owner), [`GET ${ALERT}`]: () => json(200, firing) });
    api.on(`POST ${ALERT}/resolve`, () =>
      problem(422, 'validation-failed', {
        errors: [{ pointer: '/comment', detail: 'комментарий — от 3 до 500 символов', code: 'length' }],
      }),
    );
    renderAt(`/alerts/${ALERT_ID}`);

    await userEvent.click(await screen.findByRole('button', { name: 'Закрыть' }));
    await userEvent.type(screen.getByRole('textbox', { name: /Комментарий/ }), 'abc');
    await userEvent.click(screen.getByRole('button', { name: 'Закрыть тревогу' }));
    expect(await screen.findByText('комментарий — от 3 до 500 символов')).toBeInTheDocument();

    api.on(`POST ${ALERT}/resolve`, () => problem(409, 'conflict', { detail: 'Тревога уже закрыта.' }));
    await userEvent.click(screen.getByRole('button', { name: 'Закрыть тревогу' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('Тревога уже закрыта. Журнал обновлён.');
  });

  it('наблюдателю кнопки «Закрыть» нет; подтверждённую можно закрыть', async () => {
    mockApi({ 'GET /me': () => json(200, member('viewer')), [`GET ${ALERT}`]: () => json(200, firing) });
    renderAt(`/alerts/${ALERT_ID}`);
    expect(await screen.findByText('Активна')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Закрыть' })).not.toBeInTheDocument();
  });

  it('подтверждённую тревогу можно закрыть, подтвердить — нет', async () => {
    mockApi({
      'GET /me': () => json(200, owner),
      [`GET ${ALERT}`]: () => json(200, { ...firing, state: 'acknowledged', acknowledgedAt: '2026-10-04T10:07:00Z' }),
    });
    renderAt(`/alerts/${ALERT_ID}`);
    expect(await screen.findByRole('button', { name: 'Закрыть' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Подтвердить' })).not.toBeInTheDocument();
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
