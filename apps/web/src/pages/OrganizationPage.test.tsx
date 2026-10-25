import type { Schema } from '@alveola/api-client';
import { screen } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { json, mockApi, problem } from '../test/api.ts';
import { ORG_ID, member, owner } from '../test/fixtures.ts';
import { renderAt } from '../test/render.tsx';

afterEach(() => {
  vi.unstubAllGlobals();
});

const USAGE = `/organizations/${ORG_ID}/usage`;
const SUBSCRIPTION = `/organizations/${ORG_ID}/subscription`;
const SSO = `/organizations/${ORG_ID}/sso`;

// US-202: Basic, 10 устройств, подключено 8 — «80 % лимита»; US-214:
// пятый пользователь из пяти — предел достигнут.
const usage: Schema<'UsageReport'> = {
  plan: 'basic',
  deviceCount: 8,
  deviceLimit: 10,
  rulesPerDeviceLimit: 10,
  maxRulesOnSingleDevice: 4,
  totalRuleCount: 12,
  userCount: 5,
  userLimit: 5,
  pendingInvitationCount: 2,
  siteCount: 0,
  siteLimit: 1,
  historyRetentionDays: 90,
  limitsOverridden: false,
  warnings: [
    { resource: 'devices', current: 8, limit: 10, utilization: 0.8, exhausted: false },
    { resource: 'users', current: 5, limit: 5, utilization: 1, exhausted: true },
  ],
};

const trial: Schema<'Subscription'> = {
  id: ORG_ID,
  plan: 'trial',
  status: 'trial',
  periodStart: null,
  periodEnd: null,
};

function orgApi(user: Schema<'CurrentUser'> = owner) {
  return mockApi({
    'GET /me': () => json(200, user),
    [`GET ${USAGE}`]: () => json(200, usage),
    [`GET ${SUBSCRIPTION}`]: () => json(200, trial),
    // Федерация SSO (R1.8.3) — не Enterprise: 403 plan-feature-unavailable.
    [`GET ${SSO}`]: () =>
      problem(403, 'plan-feature-unavailable', { detail: 'Вход через корпоративный SSO доступен на тарифе Enterprise.' }),
  });
}

describe('OrganizationPage', () => {
  it('использование: 80 % лимита и достигнутый предел — по warnings сервера (US-202, US-214)', async () => {
    orgApi(member('viewer'));
    renderAt('/organization');

    expect(await screen.findByText('Использовано 80 % лимита: 8 из 10.')).toBeInTheDocument();
    expect(screen.getByText(/^Достигнут предел тарифа: 5 из 5/)).toBeInTheDocument();
    expect(screen.getByText('участники и приглашения, ожидающие ответа (2)')).toBeInTheDocument();
    expect(screen.getByText('0 из 1')).toBeInTheDocument();
    expect(screen.getByText('Basic')).toBeInTheDocument();
    expect(screen.getByText('до 10 (больше всего — 4)')).toBeInTheDocument();
    expect(screen.getByText('90 сут')).toBeInTheDocument();
    expect(screen.getAllByRole('progressbar').map((p) => p.getAttribute('aria-valuenow'))).toEqual(['80', '100', '0']);
  });

  it('владелец видит подписку: пробный период не начат — period null', async () => {
    const api = orgApi();
    renderAt('/organization');

    expect(await screen.findByRole('heading', { name: 'Подписка' })).toBeInTheDocument();
    expect(await screen.findByText('Пробный период', { selector: 'span' })).toBeInTheDocument();
    expect(screen.getByText('не начат: пробный период начнётся после подтверждения адреса владельца')).toBeInTheDocument();
    expect(api.calls(`GET ${SUBSCRIPTION}`)).toHaveLength(1);
  });

  it('период подписки и льготный период', async () => {
    const api = orgApi();
    api.on(`GET ${SUBSCRIPTION}`, () =>
      json(200, {
        ...trial,
        status: 'pendingPayment',
        periodStart: '2026-09-01T00:00:00Z',
        periodEnd: '2026-09-15T00:00:00Z',
        gracePeriodEndsAt: '2026-09-22T00:00:00Z',
      }),
    );
    renderAt('/organization');

    expect(await screen.findByText('Ожидает оплаты')).toBeInTheDocument();
    expect(screen.getByText('01.09.2026, 00:00:00 — 15.09.2026, 00:00:00')).toBeInTheDocument();
    expect(screen.getByText('22.09.2026, 00:00:00')).toBeInTheDocument();
  });

  it.each<[Schema<'Role'>]>([['admin'], ['operator'], ['viewer']])(
    '%s: раздела подписки нет и запроса тоже (403 у сервера)',
    async (role) => {
      const api = orgApi(member(role));
      renderAt('/organization');

      expect(await screen.findByText('Использовано 80 % лимита: 8 из 10.')).toBeInTheDocument();
      expect(screen.queryByRole('heading', { name: 'Подписка' })).not.toBeInTheDocument();
      expect(api.calls(`GET ${SUBSCRIPTION}`)).toHaveLength(0);
      expect(screen.queryByRole('heading', { name: 'Вход через корпоративный SSO' })).not.toBeInTheDocument();
      expect(api.calls(`GET ${SSO}`)).toHaveLength(0);
    },
  );
});
