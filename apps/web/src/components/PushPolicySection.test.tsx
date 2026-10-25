import type { Schema } from '@alveola/api-client';
import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { json, mockApi, problem } from '../test/api.ts';
import { ORG_ID, USER_ID, clearCsrfCookie, member, owner, setCsrfCookie } from '../test/fixtures.ts';
import { renderAt } from '../test/render.tsx';

beforeEach(() => {
  setCsrfCookie();
});

afterEach(() => {
  vi.unstubAllGlobals();
  clearCsrfCookie();
});

const USAGE = `/organizations/${ORG_ID}/usage`;
const SUBSCRIPTION = `/organizations/${ORG_ID}/subscription`;
const SSO = `/organizations/${ORG_ID}/sso`;
const POLICY = `/organizations/${ORG_ID}/notifications/push-policy`;
const NOTICE_TEXT = 'Организация — оператор персональных данных: подайте уведомление в Роскомнадзор по ст. 12.';
const NOTICE = { version: '2026-10-owner-push-1', text: NOTICE_TEXT };

const undecided: Schema<'PushPolicy'> = { enabled: false, decided: false, ownerNotice: NOTICE };
const enabled: Schema<'PushPolicy'> = {
  enabled: true,
  decided: true,
  acceptedNoticeVersion: NOTICE.version,
  changedAt: '2026-10-25T09:00:00Z',
  changedBy: USER_ID,
  ownerNotice: NOTICE,
};

function policyApi(policy: Schema<'PushPolicy'>) {
  return mockApi({
    'GET /me': () => json(200, owner),
    [`GET ${USAGE}`]: () =>
      json(200, { plan: 'basic', deviceCount: 0, deviceLimit: 10, userCount: 1, userLimit: 5, siteCount: 0, siteLimit: 3, warnings: [] }),
    [`GET ${SUBSCRIPTION}`]: () => json(200, { id: ORG_ID, plan: 'basic', status: 'active', periodStart: null, periodEnd: null }),
    [`GET ${SSO}`]: () => problem(403, 'plan-feature-unavailable', { detail: 'Федерация недоступна на тарифе.' }),
    [`GET ${POLICY}`]: () => json(200, policy),
  });
}

describe('PushPolicySection — push-уведомления организации (EN-R2.7c, R2.7.3)', () => {
  it('включение только после предупреждения владельцу: версия текста уходит с запросом', async () => {
    const api = policyApi(undecided);
    api.on(`PUT ${POLICY}`, () => json(200, enabled));
    renderAt('/organization');

    expect(await screen.findByText('Не включены')).toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Включить push-уведомления' }));
    const dialog = screen.getByRole('dialog', { name: 'Обязанности организации при push-уведомлениях' });
    expect(dialog).toHaveTextContent(NOTICE_TEXT);
    expect(dialog).toHaveTextContent('Версия предупреждения: 2026-10-owner-push-1');
    expect(api.calls(`PUT ${POLICY}`)).toHaveLength(0);

    await userEvent.click(within(dialog).getByRole('button', { name: 'Принимаю, включить' }));
    expect(await screen.findByText('Push-уведомления включены.')).toBeInTheDocument();
    expect(screen.getByText('Включены')).toBeInTheDocument();
    expect(api.calls(`PUT ${POLICY}`)[0]?.body).toEqual({ enabled: true, ownerNoticeVersion: '2026-10-owner-push-1' });
  });

  it('выключение подтверждается: подписки участников отзываются', async () => {
    const api = policyApi(enabled);
    api.on(`PUT ${POLICY}`, () => json(200, { ...enabled, enabled: false }));
    renderAt('/organization');

    await userEvent.click(await screen.findByRole('button', { name: 'Выключить push-уведомления' }));
    const dialog = screen.getByRole('dialog', { name: 'Выключить push-уведомления?' });
    expect(dialog).toHaveTextContent('Push-подписки всех участников организации будут отозваны');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Выключить' }));

    expect(await screen.findByText('Push-уведомления выключены, подписки участников отозваны.')).toBeInTheDocument();
    expect(screen.getByText('Выключены')).toBeInTheDocument();
    expect(api.calls(`PUT ${POLICY}`)[0]?.body).toEqual({ enabled: false });
  });

  it('подписки до настройки — «Разрешены»: можно включить явно или выключить', async () => {
    policyApi({ ...undecided, enabled: true });
    renderAt('/organization');

    expect(await screen.findByText('Разрешены')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Включить push-уведомления' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Выключить push-уведомления' })).toBeInTheDocument();
  });

  it('администратору раздел не показывается и настройка не запрашивается', async () => {
    const api = mockApi({
      'GET /me': () => json(200, member('admin')),
      [`GET ${USAGE}`]: () =>
        json(200, { plan: 'basic', deviceCount: 0, deviceLimit: 10, userCount: 1, userLimit: 5, siteCount: 0, siteLimit: 3, warnings: [] }),
    });
    renderAt('/organization');

    expect(await screen.findByText('Использование тарифа')).toBeInTheDocument();
    expect(screen.queryByText('Push-уведомления организации')).not.toBeInTheDocument();
    expect(api.calls(`GET ${POLICY}`)).toHaveLength(0);
  });
});
