import type { Schema } from '@alveola/api-client';
import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { json, mockApi, problem } from '../test/api.ts';
import { ORG_ID, clearCsrfCookie, owner, setCsrfCookie } from '../test/fixtures.ts';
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
const ALIAS = `sso-${ORG_ID}`;
const LOGIN_URL = `https://app.alveola.ru/login?sso=${ALIAS}`;

const notConfigured: Schema<'SsoConfig'> = {
  enabled: false,
  allowedEmailDomains: [],
  idpAlias: ALIAS,
  loginUrl: LOGIN_URL,
  status: 'notConfigured',
};

const active: Schema<'SsoConfig'> = {
  enabled: true,
  protocol: 'oidc',
  metadataUrl: 'https://idp.school42.ru/.well-known/openid-configuration',
  clientId: 'alveola',
  allowedEmailDomains: ['school42.ru'],
  idpAlias: ALIAS,
  loginUrl: LOGIN_URL,
  status: 'active',
  verifiedAt: '2026-10-11T09:00:00Z',
};

function ssoApi(config: Schema<'SsoConfig'>) {
  return mockApi({
    'GET /me': () => json(200, owner),
    [`GET ${USAGE}`]: () =>
      json(200, { plan: 'enterprise', deviceCount: 0, deviceLimit: 1000, userCount: 1, userLimit: 100, siteCount: 0, siteLimit: 50, warnings: [] }),
    [`GET ${SUBSCRIPTION}`]: () => json(200, { id: ORG_ID, plan: 'enterprise', status: 'active', periodStart: null, periodEnd: null }),
    [`GET ${SSO}`]: () => json(200, config, { ETag: '"v1"' }),
  });
}

describe('SsoSection (R1.8.3)', () => {
  it('первая настройка OIDC: настройки целиком с If-Match ненастроенной федерации и секретом', async () => {
    const api = ssoApi(notConfigured);
    api.on(`PUT ${SSO}`, () => json(200, { ...active, status: 'pendingVerification', verifiedAt: undefined }, { ETag: '"v2"' }));
    renderAt('/organization');

    expect(await screen.findByText('Не настроен')).toBeInTheDocument();
    await userEvent.type(screen.getByRole('textbox', { name: 'Адрес документа обнаружения OIDC' }), active.metadataUrl ?? '');
    await userEvent.type(screen.getByRole('textbox', { name: 'Идентификатор клиента' }), 'alveola');
    await userEvent.type(screen.getByLabelText('Секрет клиента'), 'top-secret');
    await userEvent.type(screen.getByRole('textbox', { name: 'Домены адресов' }), 'School42.ru');
    await userEvent.click(screen.getByRole('button', { name: 'Сохранить' }));

    expect(await screen.findByText('Настройки сохранены.')).toBeInTheDocument();
    expect(screen.getByText('Ожидает первого входа')).toBeInTheDocument();
    expect(screen.getByText(LOGIN_URL)).toBeInTheDocument();
    const call = api.calls(`PUT ${SSO}`)[0];
    expect(call?.headers.get('If-Match')).toBe('"v1"');
    expect(call?.body).toEqual({
      enabled: true,
      protocol: 'oidc',
      metadataUrl: active.metadataUrl,
      clientId: 'alveola',
      clientSecret: 'top-secret',
      allowedEmailDomains: ['school42.ru'],
    });
  });

  it('изменение без нового секрета — секрет не отправляется (прежний в провайдере идентификации)', async () => {
    const api = ssoApi(active);
    api.on(`PUT ${SSO}`, () => json(200, { ...active, enabled: false }, { ETag: '"v2"' }));
    renderAt('/organization');

    expect(await screen.findByText('Работает')).toBeInTheDocument();
    expect(screen.getByLabelText('Секрет клиента')).toHaveAttribute('placeholder', 'не менять');
    await userEvent.click(screen.getByRole('switch', { name: /Вход через корпоративный SSO включён/ }));
    await userEvent.click(screen.getByRole('button', { name: 'Сохранить' }));

    expect(await screen.findByText('Настройки сохранены.')).toBeInTheDocument();
    const body = api.calls(`PUT ${SSO}`)[0]?.body as Record<string, unknown>;
    expect(body.enabled).toBe(false);
    expect(body).not.toHaveProperty('clientSecret');
  });

  it('SAML: без клиента OIDC', async () => {
    const api = ssoApi(notConfigured);
    api.on(`PUT ${SSO}`, () => json(200, { ...notConfigured, protocol: 'saml', status: 'pendingVerification' }, { ETag: '"v2"' }));
    renderAt('/organization');

    await userEvent.selectOptions(await screen.findByRole('combobox', { name: 'Протокол' }), 'saml');
    expect(screen.queryByRole('textbox', { name: 'Идентификатор клиента' })).not.toBeInTheDocument();
    await userEvent.type(screen.getByRole('textbox', { name: 'Адрес метаданных SAML' }), 'https://idp.school42.ru/saml/metadata');
    await userEvent.type(screen.getByRole('textbox', { name: 'Домены адресов' }), 'school42.ru');
    await userEvent.click(screen.getByRole('button', { name: 'Сохранить' }));

    expect(await screen.findByText('Настройки сохранены.')).toBeInTheDocument();
    expect(api.calls(`PUT ${SSO}`)[0]?.body).toEqual({
      enabled: true,
      protocol: 'saml',
      metadataUrl: 'https://idp.school42.ru/saml/metadata',
      allowedEmailDomains: ['school42.ru'],
    });
  });

  it('отказ Keycloak в регистрации — состояние «Ошибка регистрации» с причиной', async () => {
    ssoApi({ ...active, status: 'error', lastError: 'метаданные по адресу не получены', verifiedAt: undefined });
    renderAt('/organization');

    expect(await screen.findByText('Ошибка регистрации')).toBeInTheDocument();
    expect(screen.getByRole('alert')).toHaveTextContent('метаданные по адресу не получены');
  });

  it('422 — нарушения под полями', async () => {
    const api = ssoApi(notConfigured);
    api.on(`PUT ${SSO}`, () =>
      problem(422, 'validation-failed', {
        errors: [{ pointer: '/allowedEmailDomains', detail: 'нужен хотя бы один домен адресов', code: 'required' }],
      }),
    );
    renderAt('/organization');

    await userEvent.click(await screen.findByRole('button', { name: 'Сохранить' }));
    expect(await screen.findByText('нужен хотя бы один домен адресов')).toBeInTheDocument();
  });

  it('412 — настройки перечитываются', async () => {
    const api = ssoApi(notConfigured);
    api.on(`PUT ${SSO}`, () => problem(412, 'precondition-failed'));
    renderAt('/organization');

    await userEvent.click(await screen.findByRole('button', { name: 'Сохранить' }));
    expect(await screen.findByText('Настройки изменены в другом окне')).toBeInTheDocument();
    expect(api.calls(`GET ${SSO}`).length).toBeGreaterThanOrEqual(2);
  });

  it('тариф без федерации или признак выключен — пояснение сервера вместо формы', async () => {
    const api = ssoApi(notConfigured);
    api.on(`GET ${SSO}`, () =>
      problem(403, 'plan-feature-unavailable', { detail: 'Вход через корпоративный SSO доступен на тарифе Enterprise.' }),
    );
    renderAt('/organization');

    expect(await screen.findByText('Вход через корпоративный SSO доступен на тарифе Enterprise.')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Сохранить' })).not.toBeInTheDocument();
    expect(api.calls(`GET ${SSO}`)).toHaveLength(1);
  });
});
