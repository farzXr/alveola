import type { Schema } from '@alveola/api-client';
import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { json, mockApi } from '../test/api.ts';
import { ORG_ID, SITES, SITE_A, USER_ID, member, owner, siteA, siteB, siteMember, sitesList } from '../test/fixtures.ts';
import { renderAt } from '../test/render.tsx';

afterEach(() => {
  vi.unstubAllGlobals();
});

const LOG = `/organizations/${ORG_ID}/notifications/log`;
const MEMBERS = `/organizations/${ORG_ID}/members`;
const ALERT = '0192f0c8-0000-7000-8000-0000000000e1';
const GONE_USER = '0192f0c8-0000-7000-8000-000000000019';

const people: Schema<'Member'>[] = [
  { userId: USER_ID, email: 'owner@example.com', displayName: 'Ольга Петрова', role: 'owner', status: 'active' },
];

const sent: Schema<'NotificationDelivery'> = {
  id: '0192f0c8-0000-7000-8000-0000000000d1',
  alertId: ALERT,
  siteId: null,
  repeatIndex: 0,
  userId: USER_ID,
  channel: 'email',
  maskedAddress: 'o***@example.com',
  status: 'sent',
  suppressionReason: null,
  failureReason: null,
  attempt: 1,
  sentAt: '2026-10-04T10:00:05Z',
  deliveredAt: null,
};

const suppressed: Schema<'NotificationDelivery'> = {
  ...sent,
  id: '0192f0c8-0000-7000-8000-0000000000d2',
  repeatIndex: 1,
  status: 'suppressed',
  suppressionReason: 'alertAcknowledged',
  sentAt: null,
};

const failed: Schema<'NotificationDelivery'> = {
  ...sent,
  id: '0192f0c8-0000-7000-8000-0000000000d3',
  userId: GONE_USER,
  channel: 'push',
  maskedAddress: 'fcm.googleapis.com/…3f9a',
  status: 'failed',
  failureReason: 'push 410',
  attempt: 3,
  sentAt: null,
};

const invitation: Schema<'NotificationDelivery'> = {
  ...sent,
  id: '0192f0c8-0000-7000-8000-0000000000d4',
  alertId: null,
  repeatIndex: 0,
  userId: null,
  maskedAddress: 'k***@example.com',
  sentAt: '2026-10-03T09:00:00Z',
};

function logApi(user: Schema<'CurrentUser'> = owner) {
  return mockApi({
    'GET /me': () => json(200, user),
    [`GET ${MEMBERS}`]: () => json(200, { items: people, nextCursor: null }),
    [`GET ${LOG}`]: (request) => {
      const cursor = new URL(request.url).searchParams.get('cursor');
      return cursor === null
        ? json(200, { items: [sent, suppressed, failed], nextCursor: 'page-2' })
        : json(200, { items: [invitation], nextCursor: null });
    },
    [`GET ${SITES}`]: () => json(200, sitesList(siteA, siteB)),
  });
}

function rowOf(text: string): HTMLElement {
  const row = screen.getByText(text).closest('tr');
  if (row === null) throw new Error(`нет строки ${text}`);
  return row;
}

describe('DeliveryLogPage', () => {
  it('адресат, канал, время, результат и причина подавления (US-608)', async () => {
    const api = logApi(member('viewer'));
    renderAt('/delivery-log');

    expect(await screen.findByText('04.10.2026, 10:00:05')).toBeInTheDocument();
    const first = within(rowOf('04.10.2026, 10:00:05'));
    expect(first.getByText('Ольга Петрова')).toBeInTheDocument();
    expect(first.getByText('Эл. почта')).toBeInTheDocument();
    expect(first.getByText('o***@example.com')).toBeInTheDocument();
    expect(first.getByText('Отправлено')).toBeInTheDocument();
    expect(first.getByText('первичное оповещение')).toBeInTheDocument();
    expect(first.getByRole('link', { name: 'Тревога' })).toHaveAttribute('href', `/alerts/${ALERT}`);

    const second = within(rowOf('тревога подтверждена до отправки'));
    expect(second.getByText('Не отправлено')).toBeInTheDocument();
    expect(second.getByText('не отправлялось')).toBeInTheDocument();
    expect(second.getByText('напоминание 1')).toBeInTheDocument();

    // Исключённый участник — не в перечне; отказ — с текстом сервера и попытками.
    const third = within(rowOf('push 410'));
    expect(third.getByText('Бывший участник')).toBeInTheDocument();
    expect(third.getByText('Push')).toBeInTheDocument();
    expect(third.getByText('Не доставлено')).toBeInTheDocument();
    expect(third.getByText('попыток: 3')).toBeInTheDocument();

    const [first_] = api.calls(`GET ${LOG}`);
    expect(first_?.query.get('limit')).toBe('50');
    expect(first_?.query.has('alertId')).toBe(false);
    expect(api.unhandled).toEqual([]);
  });

  it('«Показать ещё» — следующая страница по nextCursor; приглашённый адресат, системное уведомление', async () => {
    const api = logApi();
    renderAt('/delivery-log');

    await userEvent.click(await screen.findByRole('button', { name: 'Показать ещё' }));

    expect(await screen.findByText('k***@example.com')).toBeInTheDocument();
    const row = within(rowOf('k***@example.com'));
    expect(row.getByText('Приглашённый')).toBeInTheDocument();
    expect(row.getByText('ещё не участник организации')).toBeInTheDocument();
    expect(row.getByText('Системное уведомление')).toBeInTheDocument();
    expect(api.calls(`GET ${LOG}`)[1]?.query.get('cursor')).toBe('page-2');
    expect(screen.queryByRole('button', { name: 'Показать ещё' })).not.toBeInTheDocument();
  });

  it('фильтр по тревоге: из адреса и из поля', async () => {
    const api = logApi();
    const { router } = renderAt(`/delivery-log?alertId=${ALERT}`);

    expect(await screen.findByRole('textbox', { name: 'Тревога' })).toHaveValue(ALERT);
    await vi.waitFor(() => {
      expect(api.calls(`GET ${LOG}`)[0]?.query.get('alertId')).toBe(ALERT);
    });

    await userEvent.click(screen.getByRole('button', { name: 'Все оповещения' }));
    expect(router.state.location.search).toBe('');
    await vi.waitFor(() => {
      expect(api.calls(`GET ${LOG}`).some((r) => !r.query.has('alertId'))).toBe(true);
    });

    await userEvent.type(screen.getByRole('textbox', { name: 'Тревога' }), ' other-alert ');
    await userEvent.click(screen.getByRole('button', { name: 'Показать' }));
    expect(router.state.location.search).toBe('?alertId=other-alert');
  });

  it('отбор по площадке тревоги — siteIds в запросе и ?siteId= в адресе', async () => {
    const api = logApi();
    const { router } = renderAt('/delivery-log?alertId=a7');

    const filter = await screen.findByRole('combobox', { name: 'Площадка' });
    await userEvent.selectOptions(filter, SITE_A);
    await vi.waitFor(() => {
      expect(api.calls(`GET ${LOG}`).at(-1)?.query.get('siteIds')).toBe(SITE_A);
    });
    expect(api.calls(`GET ${LOG}`).at(-1)?.query.get('alertId')).toBe('a7');
    expect(router.state.location.search).toBe(`?alertId=a7&siteId=${SITE_A}`);

    await userEvent.click(screen.getByRole('button', { name: 'Все оповещения' }));
    expect(router.state.location.search).toBe(`?siteId=${SITE_A}`);
  });

  it('роль только на площадках: перечень участников не запрашивается, адресаты без имён', async () => {
    const api = logApi(siteMember([{ siteId: SITE_A, siteName: 'Корпус А', role: 'viewer' }]));
    renderAt('/delivery-log');

    expect(await screen.findByText('04.10.2026, 10:00:05')).toBeInTheDocument();
    expect(within(rowOf('04.10.2026, 10:00:05')).getByText('Вы')).toBeInTheDocument();
    expect(within(rowOf('push 410')).getByText('Участник организации')).toBeInTheDocument();
    // listMembers требует organization.view: роли площадки сервер ответил бы 404.
    expect(api.calls(`GET ${MEMBERS}`)).toHaveLength(0);
  });

  it('карточка тревоги ведёт в журнал доставки по ней', async () => {
    mockApi({
      'GET /me': () => json(200, owner),
      [`GET /organizations/${ORG_ID}/alerts/${ALERT}`]: () =>
        json(200, {
          id: ALERT,
          deviceId: '0192f0c8-0000-7000-8000-0000000000a1',
          siteId: null,
          ruleId: null,
          kind: 'deviceOffline',
          state: 'firing',
          severity: 'critical',
          metric: null,
          value: null,
          threshold: null,
          repeatIndex: 0,
          triggeredAt: '2026-10-04T10:00:00Z',
        }),
    });
    renderAt(`/alerts/${ALERT}`);

    expect(await screen.findByRole('link', { name: 'Журнал доставки по тревоге' })).toHaveAttribute(
      'href',
      `/delivery-log?alertId=${ALERT}`,
    );
  });
});
