import type { Schema } from '@alveola/api-client';
import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { json, mockApi, noContent, problem } from '../test/api.ts';
import { CSRF_TOKEN, ORG_ID, USER_ID, clearCsrfCookie, member, owner, setCsrfCookie } from '../test/fixtures.ts';
import { renderAt } from '../test/render.tsx';

beforeEach(() => {
  setCsrfCookie();
});

afterEach(() => {
  vi.unstubAllGlobals();
  clearCsrfCookie();
});

const MEMBERS = `/organizations/${ORG_ID}/members`;
const INVITATIONS = `/organizations/${ORG_ID}/invitations`;
const USAGE = `/organizations/${ORG_ID}/usage`;
const ANNA = '0192f0c8-0000-7000-8000-000000000011';
const BORIS = '0192f0c8-0000-7000-8000-000000000012';

const people: Schema<'Member'>[] = [
  {
    userId: USER_ID,
    email: 'owner@example.com',
    displayName: 'Ольга Петрова',
    role: 'owner',
    status: 'active',
    joinedAt: '2026-09-01T08:00:00Z',
  },
  { userId: ANNA, email: 'anna@example.com', displayName: 'Анна Смирнова', role: 'admin', status: 'active', joinedAt: '2026-09-02T08:00:00Z' },
  { userId: BORIS, email: 'boris@example.com', role: 'viewer', status: 'active', joinedAt: '2026-09-03T08:00:00Z' },
];

const pending: Schema<'Invitation'> = {
  id: '0192f0c8-0000-7000-8000-0000000000c1',
  email: 'new@example.com',
  role: 'operator',
  status: 'pending',
  expiresAt: '2026-10-11T08:00:00Z',
};

const usage: Schema<'UsageReport'> = {
  plan: 'trial',
  deviceCount: 1,
  deviceLimit: 3,
  userCount: 4,
  userLimit: 5,
  pendingInvitationCount: 1,
  siteCount: 0,
  siteLimit: 1,
  warnings: [{ resource: 'users', current: 4, limit: 5, utilization: 0.8, exhausted: false }],
};

function membersApi(user: Schema<'CurrentUser'> = owner) {
  return mockApi({
    'GET /me': () => json(200, user),
    [`GET ${MEMBERS}`]: () => json(200, { items: people, nextCursor: null }),
    [`GET ${INVITATIONS}`]: () => json(200, { items: [pending], nextCursor: null }),
    [`GET ${USAGE}`]: () => json(200, usage),
  });
}

function rowOf(text: string): HTMLElement {
  const row = screen.getByText(text).closest('tr');
  if (row === null) throw new Error(`нет строки ${text}`);
  return row;
}

describe('MembersPage', () => {
  it('владелец: участники, роли, приглашения и занятые места с предупреждением 80 %', async () => {
    const api = membersApi();
    renderAt('/members');

    expect(await screen.findByText('Анна Смирнова')).toBeInTheDocument();
    expect(within(rowOf('Ольга Петрова')).getByText('вы')).toBeInTheDocument();
    // Без имени — адрес; с именем — адрес строкой ниже.
    expect(within(rowOf('Анна Смирнова')).getByText('anna@example.com')).toBeInTheDocument();
    expect(screen.getByRole('combobox', { name: 'Роль Анна Смирнова' })).toHaveValue('admin');
    expect(screen.getByRole('combobox', { name: 'Роль boris@example.com' })).toHaveValue('viewer');
    // Владелец назначает и роль владельца; роль организации можно снять.
    expect(
      within(screen.getByRole('combobox', { name: 'Роль boris@example.com' }))
        .getAllByRole('option')
        .map((o) => o.textContent),
    ).toEqual(['Владелец', 'Администратор', 'Дежурный', 'Наблюдатель', 'Без роли организации']);

    expect(await screen.findByText('new@example.com')).toBeInTheDocument();
    expect(within(rowOf('new@example.com')).getByText('Дежурный')).toBeInTheDocument();
    expect(within(rowOf('new@example.com')).getByText('11.10.2026, 08:00:00')).toBeInTheDocument();

    expect(await screen.findByText(/Занято мест пользователей: 4 из 5/)).toHaveTextContent(
      'участники и приглашения, ожидающие ответа (1)',
    );
    expect(screen.getByText('Использовано 80 % лимита: 4 из 5.')).toBeInTheDocument();
    expect(api.unhandled).toEqual([]);
  });

  it('приглашает с выбранной ролью (по умолчанию — наблюдатель)', async () => {
    const api = membersApi();
    api.on(`POST ${INVITATIONS}`, () => json(201, { ...pending, id: 'inv-2', email: 'kate@example.com', role: 'admin' }));
    renderAt('/members');

    const role = await screen.findByRole('combobox', { name: 'Роль' });
    expect(role).toHaveValue('viewer');
    await userEvent.type(screen.getByRole('textbox', { name: 'Адрес электронной почты' }), ' kate@example.com ');
    await userEvent.selectOptions(role, 'admin');
    expect(screen.getByText('устройства, правила, участники (кроме владельцев)')).toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Пригласить' }));

    expect(await screen.findByRole('status')).toHaveTextContent('Приглашение отправлено на kate@example.com');
    const [sent] = api.calls(`POST ${INVITATIONS}`);
    expect(sent?.body).toEqual({ email: 'kate@example.com', role: 'admin' });
    expect(sent?.headers.get('X-CSRF-Token')).toBe(CSRF_TOKEN);
    expect(sent?.headers.get('Idempotency-Key')).toMatch(/^[0-9a-f-]{36}$/);
    // Места и приглашения перечитываются.
    await vi.waitFor(() => {
      expect(api.calls(`GET ${INVITATIONS}`)).toHaveLength(2);
      expect(api.calls(`GET ${USAGE}`)).toHaveLength(2);
    });
    expect(screen.getByRole('textbox', { name: 'Адрес электронной почты' })).toHaveValue('');
  });

  it('пустой адрес — подсказка без запроса; 422 — под полем', async () => {
    const api = membersApi();
    api.on(`POST ${INVITATIONS}`, () =>
      problem(422, 'validation-failed', {
        errors: [{ pointer: '/email', detail: 'неверный адрес электронной почты', code: 'invalid-format' }],
      }),
    );
    renderAt('/members');

    await userEvent.click(await screen.findByRole('button', { name: 'Пригласить' }));
    expect(screen.getByText('Укажите адрес')).toBeInTheDocument();
    expect(api.calls(`POST ${INVITATIONS}`)).toHaveLength(0);

    await userEvent.type(screen.getByRole('textbox', { name: 'Адрес электронной почты' }), 'kate@');
    await userEvent.click(screen.getByRole('button', { name: 'Пригласить' }));
    expect(await screen.findByText('неверный адрес электронной почты')).toBeInTheDocument();
  });

  it('429 quota-exceeded — исчерпанный предел по полю quota, а не 409', async () => {
    const api = membersApi();
    api.on(`POST ${INVITATIONS}`, () =>
      problem(429, 'quota-exceeded', {
        detail: 'Исчерпан предел.',
        quota: { resource: 'users', current: 5, limit: 5 },
      }),
    );
    renderAt('/members');

    await userEvent.type(await screen.findByRole('textbox', { name: 'Адрес электронной почты' }), 'kate@example.com');
    await userEvent.click(screen.getByRole('button', { name: 'Пригласить' }));

    expect(await screen.findByText('Приглашение не отправлено')).toBeInTheDocument();
    expect(screen.getByText(/Достигнут предел тарифа: пользователей с учётом приглашений — 5 из 5/)).toBeInTheDocument();
  });

  it('409 — адрес уже приглашён или принадлежит участнику', async () => {
    const api = membersApi();
    api.on(`POST ${INVITATIONS}`, () => problem(409, 'conflict', { detail: 'Операция нарушает ограничение.' }));
    renderAt('/members');

    await userEvent.type(await screen.findByRole('textbox', { name: 'Адрес электронной почты' }), 'anna@example.com');
    await userEvent.click(screen.getByRole('button', { name: 'Пригласить' }));

    expect(await screen.findByText(/уже действует приглашение в организацию, либо он принадлежит её участнику/)).toBeInTheDocument();
  });

  it('меняет роль; 409 последнего владельца — причина из detail', async () => {
    const api = membersApi();
    api.on(`PATCH ${MEMBERS}/${BORIS}`, () => json(200, { ...people[2], role: 'operator' }));
    api.on(`PATCH ${MEMBERS}/${USER_ID}`, () =>
      problem(409, 'conflict', {
        detail: 'В организации должен остаться хотя бы один владелец: последнего владельца нельзя исключить или понизить.',
      }),
    );
    renderAt('/members');

    const boris = await screen.findByRole('combobox', { name: 'Роль boris@example.com' });
    expect(boris).toHaveValue('viewer');
    api.on(`GET ${MEMBERS}`, () =>
      json(200, { items: [people[0], people[1], { ...people[2], role: 'operator' }], nextCursor: null }),
    );
    await userEvent.selectOptions(boris, 'operator');
    await vi.waitFor(() => {
      expect(screen.getByRole('combobox', { name: 'Роль boris@example.com' })).toHaveValue('operator');
    });
    const [patch] = api.calls(`PATCH ${MEMBERS}/${BORIS}`);
    expect(patch?.body).toEqual({ role: 'operator' });
    expect(patch?.headers.get('X-CSRF-Token')).toBe(CSRF_TOKEN);

    await userEvent.selectOptions(screen.getByRole('combobox', { name: 'Роль Ольга Петрова' }), 'admin');
    expect(await screen.findByText('Роль не изменена')).toBeInTheDocument();
    expect(screen.getByText(/последнего владельца нельзя исключить или понизить/)).toBeInTheDocument();
    // Перечень перечитан: роль в выборе — прежняя.
    expect(screen.getByRole('combobox', { name: 'Роль Ольга Петрова' })).toHaveValue('owner');
  });

  it('снимает роль организации (none) и назначает её участнику только с площадками (FR-55)', async () => {
    const api = membersApi();
    const engineer: Schema<'Member'> = {
      userId: '0192f0c8-0000-7000-8000-000000000013',
      email: 'engineer@example.com',
      status: 'active',
    };
    api.on(`GET ${MEMBERS}`, () => json(200, { items: [...people, engineer], nextCursor: null }));
    api.on(`PATCH ${MEMBERS}/${BORIS}`, () => json(200, { ...people[2], role: undefined }));
    api.on(`PATCH ${MEMBERS}/${engineer.userId}`, () => json(200, { ...engineer, role: 'viewer' }));
    renderAt('/members');

    // Участник без роли организации — значение «Без роли организации».
    const select = await screen.findByRole('combobox', { name: 'Роль engineer@example.com' });
    expect(select).toHaveValue('none');
    expect(screen.getByText(/«Без роли организации» — участнику доступны только площадки/)).toBeInTheDocument();

    await userEvent.selectOptions(screen.getByRole('combobox', { name: 'Роль boris@example.com' }), 'none');
    await vi.waitFor(() => {
      expect(api.calls(`PATCH ${MEMBERS}/${BORIS}`)).toHaveLength(1);
    });
    expect(api.calls(`PATCH ${MEMBERS}/${BORIS}`)[0]?.body).toEqual({ role: 'none' });

    await userEvent.selectOptions(select, 'viewer');
    await vi.waitFor(() => {
      expect(api.calls(`PATCH ${MEMBERS}/${engineer.userId}`)).toHaveLength(1);
    });
    expect(api.calls(`PATCH ${MEMBERS}/${engineer.userId}`)[0]?.body).toEqual({ role: 'viewer' });
  });

  it('исключает после подтверждения', async () => {
    const api = membersApi();
    api.on(`DELETE ${MEMBERS}/${BORIS}`, () => noContent());
    renderAt('/members');

    await userEvent.click(await screen.findByRole('button', { name: 'Исключить boris@example.com' }));
    const dialog = screen.getByRole('dialog', { name: 'Исключение участника' });
    expect(dialog).toHaveTextContent('Исключить boris@example.com (boris@example.com, наблюдатель) из организации?');
    expect(dialog).toHaveTextContent('Учётная запись будет отключена');
    expect(api.calls(`DELETE ${MEMBERS}/${BORIS}`)).toHaveLength(0);

    api.on(`GET ${MEMBERS}`, () => json(200, { items: people.slice(0, 2), nextCursor: null }));
    await userEvent.click(within(dialog).getByRole('button', { name: 'Исключить' }));

    await vi.waitFor(() => {
      expect(screen.queryByText('boris@example.com')).not.toBeInTheDocument();
    });
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(api.calls(`DELETE ${MEMBERS}/${BORIS}`)[0]?.headers.get('X-CSRF-Token')).toBe(CSRF_TOKEN);
  });

  it('отзывает приглашение; 404 — уже не действует', async () => {
    const api = membersApi();
    api.on(`DELETE ${INVITATIONS}/${pending.id}`, () => problem(404, 'not-found'));
    renderAt('/members');

    await userEvent.click(await screen.findByRole('button', { name: 'Отозвать приглашение new@example.com' }));

    expect(await screen.findByText('Приглашение уже принято, отозвано или истекло. Перечень обновлён.')).toBeInTheDocument();
    expect(api.calls(`DELETE ${INVITATIONS}/${pending.id}`)).toHaveLength(1);
    await vi.waitFor(() => {
      expect(api.calls(`GET ${INVITATIONS}`)).toHaveLength(2);
    });
  });

  it('администратор: без роли владельца, роль владельца не меняет и владельца не исключает', async () => {
    membersApi({ ...member('admin'), userId: ANNA });
    renderAt('/members');

    expect(await screen.findByText('Ольга Петрова')).toBeInTheDocument();
    expect(screen.queryByRole('combobox', { name: 'Роль Ольга Петрова' })).not.toBeInTheDocument();
    expect(within(rowOf('Ольга Петрова')).getByText('Владелец')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Исключить Ольга Петрова' })).not.toBeInTheDocument();
    expect(
      within(screen.getByRole('combobox', { name: 'Роль boris@example.com' }))
        .getAllByRole('option')
        .map((o) => o.textContent),
    ).toEqual(['Администратор', 'Дежурный', 'Наблюдатель', 'Без роли организации']);
    // Приглашение роль none не принимает.
    expect(
      within(screen.getByRole('combobox', { name: 'Роль' }))
        .getAllByRole('option')
        .map((o) => o.textContent),
    ).toEqual(['Администратор', 'Дежурный', 'Наблюдатель']);
    expect(
      within(screen.getByRole('combobox', { name: 'Роль' }))
        .getAllByRole('option')
        .map((o) => o.textContent),
    ).not.toContain('Владелец');
  });

  it.each<[Schema<'Role'>]>([['operator'], ['viewer']])('%s: только перечень, приглашения не запрашиваются', async (role) => {
    const api = membersApi(member(role));
    renderAt('/members');

    expect(await screen.findByText('Анна Смирнова')).toBeInTheDocument();
    expect(screen.getByText('Администратор')).toBeInTheDocument();
    expect(screen.queryByRole('combobox')).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /^Исключить/ })).not.toBeInTheDocument();
    expect(screen.queryByRole('heading', { name: 'Пригласить участника' })).not.toBeInTheDocument();
    expect(screen.queryByRole('heading', { name: 'Приглашения' })).not.toBeInTheDocument();
    expect(api.calls(`GET ${INVITATIONS}`)).toHaveLength(0);
  });
});
