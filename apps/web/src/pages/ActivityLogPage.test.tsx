import type { Schema } from '@alveola/api-client';
import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { json, mockApi, problem } from '../test/api.ts';
import { ORG_ID, SITES, SITE_A, USER_ID, owner, siteA, sitesList } from '../test/fixtures.ts';
import { renderAt } from '../test/render.tsx';

afterEach(() => {
  vi.unstubAllGlobals();
});

const LOG = `/organizations/${ORG_ID}/audit-log`;
const MEMBERS = `/organizations/${ORG_ID}/members`;
const ANNA = '0192f0c8-0000-7000-8000-000000000011';
const GONE_USER = '0192f0c8-0000-7000-8000-000000000019';

const people: Schema<'Member'>[] = [
  { userId: USER_ID, email: 'owner@example.com', displayName: 'Ольга Петрова', role: 'owner', status: 'active' },
  { userId: ANNA, email: 'anna@example.com', displayName: 'Анна Смирнова', role: 'operator', status: 'active' },
];

const granted: Schema<'ActivityLogEntry'> = {
  id: '0192f0c8-0000-7000-8000-0000000000f1',
  actorType: 'user',
  actorId: ANNA,
  actorDisplayName: 'Анна Смирнова',
  action: 'site_role.granted',
  targetType: 'member',
  targetId: GONE_USER,
  siteId: SITE_A,
  reasonCode: null,
  occurredAt: '2026-10-25T10:00:00Z',
};

const resolved: Schema<'ActivityLogEntry'> = {
  id: '0192f0c8-0000-7000-8000-0000000000f2',
  actorType: 'system',
  actorId: 'monitoring',
  actorDisplayName: null,
  action: 'alert.resolved',
  targetType: 'alert',
  targetId: '0192f0c8-0000-7000-8000-0000000000e1',
  siteId: null,
  reasonCode: 'RULE_DELETED',
  occurredAt: '2026-10-25T09:00:00Z',
};

const removed: Schema<'ActivityLogEntry'> = {
  ...granted,
  id: '0192f0c8-0000-7000-8000-0000000000f3',
  actorId: GONE_USER,
  actorDisplayName: null,
  action: 'rule.created',
  targetType: 'rule',
  siteId: null,
  occurredAt: '2026-10-24T08:00:00Z',
};

function logApi(log: () => Response = () => json(200, { items: [granted, resolved], nextCursor: 'page-2' })) {
  return mockApi({
    'GET /me': () => json(200, owner),
    [`GET ${MEMBERS}`]: () => json(200, { items: people, nextCursor: null }),
    [`GET ${SITES}`]: () => json(200, sitesList(siteA)),
    [`GET ${LOG}`]: (request) =>
      new URL(request.url).searchParams.get('cursor') === null ? log() : json(200, { items: [removed], nextCursor: null }),
  });
}

function rowOf(text: string): HTMLElement {
  const row = screen.getByText(text).closest('tr');
  if (row === null) throw new Error(`нет строки ${text}`);
  return row;
}

describe('ActivityLogPage', () => {
  it('кто, что, над чем и когда — участник и автоматика (US-705)', async () => {
    const api = logApi();
    renderAt('/activity-log');

    expect(await screen.findByText('25.10.2026, 10:00:00')).toBeInTheDocument();
    const first = within(rowOf('25.10.2026, 10:00:00'));
    expect(first.getByText('Назначена роль на площадке')).toBeInTheDocument();
    expect(first.getByText('Анна Смирнова')).toBeInTheDocument();
    expect(first.getByText('Участник')).toBeInTheDocument();
    expect(first.getByRole('link', { name: 'Корпус А' })).toHaveAttribute('href', `/sites/${SITE_A}`);

    const second = within(rowOf('25.10.2026, 09:00:00'));
    expect(second.getByText('Тревога закрыта')).toBeInTheDocument();
    expect(second.getByText('Мониторинг')).toBeInTheDocument();
    expect(second.getByText('автоматика')).toBeInTheDocument();
    expect(second.getByText('основание: правило удалено')).toBeInTheDocument();

    expect(api.calls(`GET ${LOG}`)[0]?.query.get('limit')).toBe('50');
    expect(api.unhandled).toEqual([]);
  });

  it('«Показать ещё» — следующая страница; исключённый участник — «Бывший участник»', async () => {
    const api = logApi();
    renderAt('/activity-log');

    await userEvent.click(await screen.findByRole('button', { name: 'Показать ещё' }));
    expect(await screen.findByText('24.10.2026, 08:00:00')).toBeInTheDocument();
    const row = within(rowOf('24.10.2026, 08:00:00'));
    expect(row.getByText('Создано правило')).toBeInTheDocument();
    expect(row.getByText('Бывший участник')).toBeInTheDocument();
    expect(row.getByText('исключён из организации')).toBeInTheDocument();
    expect(api.calls(`GET ${LOG}`)[1]?.query.get('cursor')).toBe('page-2');
  });

  it('отбор по действию и участнику — в запросе и в адресе', async () => {
    const api = logApi();
    const { router } = renderAt('/activity-log');

    await userEvent.selectOptions(await screen.findByRole('combobox', { name: 'Действие' }), 'rule.created');
    await vi.waitFor(() => {
      expect(api.calls(`GET ${LOG}`).at(-1)?.query.get('action')).toBe('rule.created');
    });
    const actor = screen.getByRole('combobox', { name: /Участник/ });
    await vi.waitFor(() => {
      expect(within(actor).getByRole('option', { name: 'Анна Смирнова' })).toBeInTheDocument();
    });
    await userEvent.selectOptions(actor, ANNA);
    await vi.waitFor(() => {
      expect(api.calls(`GET ${LOG}`).at(-1)?.query.get('actorUserId')).toBe(ANNA);
    });
    expect(router.state.location.search).toBe(`?action=rule.created&actorUserId=${ANNA}`);
    // Зарезервированных видов действия в отборе нет.
    expect(screen.queryByRole('option', { name: 'Изменён тариф' })).not.toBeInTheDocument();

    await userEvent.click(screen.getByRole('button', { name: 'Сбросить отбор' }));
    expect(router.state.location.search).toBe('');
  });

  it('тариф без журнала — пояснение сервера и ссылка на тариф', async () => {
    logApi(() =>
      problem(403, 'plan-feature-unavailable', {
        detail: 'Журнал действий в организации доступен на тарифах Pro и Enterprise.',
      }),
    );
    renderAt('/activity-log');

    expect(
      await screen.findByText('Журнал действий в организации доступен на тарифах Pro и Enterprise.'),
    ).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Тариф организации' })).toHaveAttribute('href', '/organization');
    expect(screen.queryByRole('combobox', { name: 'Действие' })).not.toBeInTheDocument();
  });
});
