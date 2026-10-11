import type { Schema } from '@alveola/api-client';
import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { json, mockApi, noContent, problem } from '../test/api.ts';
import {
  CSRF_TOKEN,
  ORG_ID,
  SITES,
  SITE_A,
  SITE_B,
  USER_ID,
  clearCsrfCookie,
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
  vi.unstubAllGlobals();
  clearCsrfCookie();
});

const DEVICES = `/organizations/${ORG_ID}/devices`;
const STATUS = `/organizations/${ORG_ID}/devices/status`;
const MEMBERS = `/organizations/${ORG_ID}/members`;
const GRANTS = `${SITES}/${SITE_A}/members`;
const ROOM = '0192f0c8-0000-7000-8000-0000000000a1';
const HALL = '0192f0c8-0000-7000-8000-0000000000a2';
const ANNA = '0192f0c8-0000-7000-8000-000000000011';
const BORIS = '0192f0c8-0000-7000-8000-000000000012';

const devices: Schema<'Device'>[] = [
  { deviceId: ROOM, serialNumber: 'ALV-0001', room: 'Переговорная', status: 'bound', siteId: SITE_A, bindingGeneration: 1 },
  { deviceId: HALL, serialNumber: 'ALV-0002', status: 'bound', siteId: null, bindingGeneration: 1 },
];

const people: Schema<'Member'>[] = [
  { userId: USER_ID, email: 'owner@example.com', displayName: 'Ольга Петрова', role: 'owner', status: 'active' },
  { userId: ANNA, email: 'anna@example.com', displayName: 'Анна Смирнова', status: 'active' },
  { userId: BORIS, email: 'boris@example.com', role: 'viewer', status: 'active' },
];

const annaAdmin: Schema<'SiteRoleGrant'> = {
  userId: ANNA,
  email: 'anna@example.com',
  siteId: SITE_A,
  role: 'admin',
  grantedAt: '2026-10-04T10:00:00Z',
};

function siteApi(user: Schema<'CurrentUser'> = owner, grants: Schema<'SiteRoleGrant'>[] = [annaAdmin]) {
  return mockApi({
    'GET /me': () => json(200, user),
    [`GET ${SITES}`]: () => json(200, sitesList(siteA, siteB)),
    [`GET ${DEVICES}`]: () => json(200, { items: devices, nextCursor: null }),
    [`GET ${STATUS}`]: () => json(200, { items: [{ deviceId: ROOM, status: 'online' }] }),
    [`GET ${MEMBERS}`]: () => json(200, { items: people, nextCursor: null }),
    [`GET ${GRANTS}`]: () => json(200, { items: grants, nextCursor: null }),
  });
}

function grantRow(name: string): HTMLElement {
  const row = screen.getByText(name, { selector: 'p' }).closest('tr');
  if (row === null) throw new Error(`нет строки ${name}`);
  return row;
}

describe('SitePage', () => {
  it('US-206: устройства площадки и роли на ней', async () => {
    const api = siteApi();
    renderAt(`/sites/${SITE_A}`);

    expect(await screen.findByRole('heading', { name: 'Корпус А' })).toBeInTheDocument();
    // Только устройства этой площадки.
    expect(await screen.findByRole('link', { name: 'Переговорная' })).toHaveAttribute('href', `/devices/${ROOM}`);
    expect(screen.queryByRole('link', { name: 'ALV-0002' })).not.toBeInTheDocument();
    expect(screen.getByText('в сети')).toBeInTheDocument();

    const role = await screen.findByRole('combobox', { name: 'Роль Анна Смирнова на площадке' });
    expect(role).toHaveValue('admin');
    expect(within(grantRow('Анна Смирнова')).getByText('04.10.2026, 10:00:00')).toBeInTheDocument();
    // Кому выдать: участники без роли на площадке, с их ролью в организации.
    expect(
      within(screen.getByRole('combobox', { name: 'Участник' }))
        .getAllByRole('option')
        .map((o) => o.textContent),
    ).toEqual(['Ольга Петрова — Владелец', 'boris@example.com — Наблюдатель']);
    expect(api.unhandled).toEqual([]);
  });

  it('US-207: выдаёт роль на площадке, меняет и отзывает', async () => {
    const api = siteApi();
    api.on(`PUT ${GRANTS}/${BORIS}`, () =>
      json(200, { userId: BORIS, siteId: SITE_A, role: 'operator', grantedAt: '2026-10-05T10:00:00Z' }),
    );
    api.on(`PUT ${GRANTS}/${ANNA}`, () => json(200, { ...annaAdmin, role: 'viewer' }));
    api.on(`DELETE ${GRANTS}/${ANNA}`, () => noContent());
    renderAt(`/sites/${SITE_A}`);

    // Выбор участника заполняется, когда придёт перечень участников.
    expect(await screen.findByRole('option', { name: 'boris@example.com — Наблюдатель' })).toBeInTheDocument();
    await userEvent.selectOptions(screen.getByRole('combobox', { name: 'Участник' }), BORIS);
    await userEvent.selectOptions(screen.getByRole('combobox', { name: 'Роль на площадке' }), 'operator');
    expect(screen.getByText('просмотр и подтверждение тревог площадки')).toBeInTheDocument();
    api.on(`GET ${GRANTS}`, () =>
      json(200, {
        items: [
          annaAdmin,
          { userId: BORIS, email: 'boris@example.com', siteId: SITE_A, role: 'operator', grantedAt: '2026-10-05T10:00:00Z' },
        ],
        nextCursor: null,
      }),
    );
    await userEvent.click(screen.getByRole('button', { name: 'Выдать роль' }));

    expect(await screen.findByRole('combobox', { name: 'Роль boris@example.com на площадке' })).toHaveValue('operator');
    const [put] = api.calls(`PUT ${GRANTS}/${BORIS}`);
    expect(put?.body).toEqual({ role: 'operator' });
    expect(put?.headers.get('X-CSRF-Token')).toBe(CSRF_TOKEN);
    expect(put?.headers.get('Idempotency-Key')).toMatch(/^[0-9a-f-]{36}$/);

    // Повторная выдача заменяет роль (тот же PUT).
    await userEvent.selectOptions(screen.getByRole('combobox', { name: 'Роль Анна Смирнова на площадке' }), 'viewer');
    await vi.waitFor(() => {
      expect(api.calls(`PUT ${GRANTS}/${ANNA}`)).toHaveLength(1);
    });
    expect(api.calls(`PUT ${GRANTS}/${ANNA}`)[0]?.body).toEqual({ role: 'viewer' });

    await userEvent.click(screen.getByRole('button', { name: 'Отозвать роль Анна Смирнова' }));
    await vi.waitFor(() => {
      expect(api.calls(`DELETE ${GRANTS}/${ANNA}`)).toHaveLength(1);
    });
    expect(api.calls(`DELETE ${GRANTS}/${ANNA}`)[0]?.headers.get('X-CSRF-Token')).toBe(CSRF_TOKEN);
  });

  it('404 при выдаче — участника или площадки уже нет', async () => {
    const api = siteApi();
    api.on(`PUT ${GRANTS}/${USER_ID}`, () => problem(404, 'not-found', { detail: 'Ресурс не найден или недоступен.' }));
    renderAt(`/sites/${SITE_A}`);

    expect(await screen.findByRole('option', { name: 'Ольга Петрова — Владелец' })).toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Выдать роль' }));
    expect(await screen.findByText('Участника или площадки уже нет. Перечень обновлён.')).toBeInTheDocument();
  });

  it('администратор площадки видит роли на ней, но не выдаёт их; участники не запрашиваются', async () => {
    const api = siteApi(siteMember([{ siteId: SITE_A, siteName: 'Корпус А', role: 'admin' }]));
    renderAt(`/sites/${SITE_A}`);

    expect(await screen.findByText('Ваша роль на площадке: администратор площадки')).toBeInTheDocument();
    expect(await screen.findByText('anna@example.com', { selector: 'p' })).toBeInTheDocument();
    expect(within(grantRow('anna@example.com')).getByText('Администратор площадки')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Выдать роль' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /^Отозвать роль/ })).not.toBeInTheDocument();
    expect(api.calls(`GET ${MEMBERS}`)).toHaveLength(0);
  });

  it('наблюдатель площадки: устройства без раздела ролей (listSiteRoles не запрашивается)', async () => {
    const api = siteApi(siteMember([{ siteId: SITE_A, siteName: 'Корпус А', role: 'viewer' }]));
    renderAt(`/sites/${SITE_A}`);

    expect(await screen.findByRole('link', { name: 'Переговорная' })).toBeInTheDocument();
    expect(screen.queryByRole('heading', { name: 'Роли на площадке' })).not.toBeInTheDocument();
    expect(api.calls(`GET ${GRANTS}`)).toHaveLength(0);
  });

  it('площадки нет в перечне — «недоступна», без различия причин (FR-51)', async () => {
    siteApi(siteMember([{ siteId: SITE_A, siteName: 'Корпус А', role: 'viewer' }]));
    renderAt(`/sites/${SITE_B}x`);

    expect(await screen.findByRole('alert')).toHaveTextContent('Площадки нет, либо она вне вашей области действия.');
  });
});
