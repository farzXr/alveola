import { act, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { dropSession } from '../session.ts';
import { json, mockApi, noContent, problem } from '../test/api.ts';
import {
  CSRF_TOKEN,
  ORG_ID,
  SITE_A,
  SITE_B,
  clearCsrfCookie,
  member,
  owner,
  setCsrfCookie,
  siteMember,
} from '../test/fixtures.ts';
import { VAPID_KEY, fakePush, unfakePush } from '../test/push.ts';
import { renderAt } from '../test/render.tsx';

beforeEach(() => {
  setCsrfCookie();
});

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
  unfakePush();
  clearCsrfCookie();
});

describe('выход', () => {
  it('завершает сессию на сервере и переводит на вход', async () => {
    const api = mockApi({ 'GET /me': () => json(200, owner), 'POST /auth/logout': () => noContent() });
    const { router, queryClient } = renderAt('/devices');

    await userEvent.click(await screen.findByRole('button', { name: 'Выйти' }));

    expect(await screen.findByRole('heading', { name: 'Вход' })).toBeInTheDocument();
    expect(router.state.location.pathname).toBe('/login');
    const [logout] = api.calls('POST /auth/logout');
    // Изменяющий запрос с кукой сессии: сервер сверяет X-CSRF-Token с
    // кукой __Host-csrf (Origin браузер ставит сам).
    expect(logout?.headers.get('X-CSRF-Token')).toBe(CSRF_TOKEN);
    // Сессия считается завершённой без повторного запроса /me.
    expect(api.calls('GET /me')).toHaveLength(1);
    // В кэше не остаётся данных, кроме пустой сессии.
    expect(queryClient.getQueryCache().getAll().map((q) => q.queryKey)).toEqual([['session']]);
  });

  it('при отказе сервера остаётся в приложении и показывает ошибку', async () => {
    mockApi({
      'GET /me': () => json(200, owner),
      'POST /auth/logout': () => problem(503, 'authz-unavailable', { detail: 'Повторите запрос позже.' }),
    });
    const { router } = renderAt('/devices');

    await userEvent.click(await screen.findByRole('button', { name: 'Выйти' }));

    expect(await screen.findByRole('alert')).toHaveTextContent('Повторите запрос позже.');
    expect(router.state.location.pathname).toBe('/devices');
  });

  it('сброс сессии (401 от любого запроса) — вход, в кэше только session', async () => {
    mockApi({ 'GET /me': () => json(200, owner) });
    const { router, queryClient } = renderAt('/devices');
    expect(await screen.findByRole('navigation', { name: 'Разделы' })).toBeInTheDocument();

    // Данные экрана в кэше и 401 запроса: createQueryClient сбрасывает
    // сессию так же, как здесь dropSession.
    act(() => {
      queryClient.setQueryData(['devices', owner.organizationId], []);
      dropSession(queryClient);
    });

    expect(await screen.findByRole('heading', { name: 'Вход' })).toBeInTheDocument();
    expect(router.state.location.pathname).toBe('/login');
    expect(queryClient.getQueryCache().getAll().map((q) => q.queryKey)).toEqual([['session']]);
  });

  it('401 при выходе (сессия уже завершена) тоже переводит на вход', async () => {
    mockApi({ 'GET /me': () => json(200, owner), 'POST /auth/logout': () => problem(401, 'unauthorized') });
    const { router } = renderAt('/devices');

    await userEvent.click(await screen.findByRole('button', { name: 'Выйти' }));

    expect(await screen.findByRole('heading', { name: 'Вход' })).toBeInTheDocument();
    expect(router.state.location.pathname).toBe('/login');
  });
});

describe('политика обработки персональных данных (R1.8.6)', () => {
  it('ссылка — в навигации приложения после входа', async () => {
    mockApi({ 'GET /me': () => json(200, owner) });
    renderAt('/devices');

    const nav = await screen.findByRole('navigation', { name: 'Разделы' });
    const policy = within(nav).getByRole('link', { name: 'Политика обработки персональных данных' });
    expect(policy).toHaveAttribute('href', 'https://alveola.ru/privacy');
    expect(policy).toHaveAttribute('rel', 'noopener noreferrer');
  });
});

describe('доступ по ролям (R1.3.12)', () => {
  it('роль только на площадках: без разделов организации, свои оповещения есть, роли площадок внизу навигации', async () => {
    mockApi({
      'GET /me': () =>
        json(
          200,
          siteMember([
            { siteId: SITE_A, siteName: 'Корпус А', role: 'admin' },
            { siteId: SITE_B, siteName: 'Корпус Б', role: 'viewer' },
          ]),
        ),
    });
    renderAt('/settings/x');

    const nav = await screen.findByRole('navigation', { name: 'Разделы' });
    expect(within(nav).getAllByRole('link').map((link) => link.textContent)).toEqual([
      'Дашборд',
      'Устройства',
      'Площадки',
      'Правила',
      'Тревоги',
      'Журнал доставки',
      'Мои оповещения',
      // Не раздел — ссылка на политику обработки ПДн внизу навигации (R1.8.6).
      'Политика обработки персональных данных',
    ]);
    const access = within(nav).getByLabelText('Ваш доступ');
    expect(access).toHaveTextContent('Ваша роль: только площадки');
    expect(access).toHaveTextContent('Корпус А — администратор площадки');
    expect(access).toHaveTextContent('Корпус Б — наблюдатель площадки');
  });

  it('роль только на площадке: «Мои оповещения» — свои каналы и подписка на push (self, R1.3.8)', async () => {
    fakePush();
    const notifications = `/organizations/${ORG_ID}/notifications`;
    const api = mockApi({
      'GET /me': () => json(200, siteMember([{ siteId: SITE_A, siteName: 'Корпус А', role: 'viewer' }])),
      [`GET ${notifications}/channels`]: () =>
        json(200, {
          items: [{ id: '0192f0c8-0000-7000-8000-0000000000f1', channel: 'email', maskedAddress: 'e***@example.com', verificationStatus: 'verified' }],
          nextCursor: null,
        }),
      [`GET ${notifications}/push-config`]: () =>
        json(200, {
          providers: ['webpush'],
          organizationEnabled: true,
          webPush: { vapidPublicKey: VAPID_KEY },
          crossBorderNotice: { version: '2026-10-01', text: 'Предупреждение' },
        }),
    });
    renderAt('/');

    const nav = await screen.findByRole('navigation', { name: 'Разделы' });
    await userEvent.click(within(nav).getByRole('link', { name: 'Мои оповещения' }));

    expect(await screen.findByRole('heading', { name: 'Мои оповещения' })).toBeInTheDocument();
    expect(await screen.findByText('e***@example.com')).toBeInTheDocument();
    expect(await screen.findByRole('button', { name: 'Включить уведомления' })).toBeInTheDocument();
    expect(api.calls(`GET ${notifications}/push-config`)).toHaveLength(1);
  });

  it('журнал действий в организации — раздел только владельца (R2.7.1)', async () => {
    mockApi({ 'GET /me': () => json(200, owner) });
    renderAt('/settings/x');
    const nav = await screen.findByRole('navigation', { name: 'Разделы' });
    expect(within(nav).getByRole('link', { name: 'Журнал действий' })).toHaveAttribute('href', '/activity-log');
  });

  it.each(['admin', 'operator', 'viewer'] as const)('%s: раздела «Журнал действий» нет', async (role) => {
    mockApi({ 'GET /me': () => json(200, member(role)) });
    renderAt('/settings/x');
    const nav = await screen.findByRole('navigation', { name: 'Разделы' });
    expect(within(nav).getByRole('link', { name: 'Организация' })).toBeInTheDocument();
    expect(within(nav).queryByRole('link', { name: 'Журнал действий' })).not.toBeInTheDocument();
  });

  it('роль организации — внизу навигации', async () => {
    mockApi({ 'GET /me': () => json(200, owner) });
    renderAt('/settings/x');

    const nav = await screen.findByRole('navigation', { name: 'Разделы' });
    expect(within(nav).getByLabelText('Ваш доступ')).toHaveTextContent('Ваша роль: владелец');
  });
});

describe('подтверждение адреса владельца', () => {
  it('напоминает, опрашивает /me и убирает напоминание после подтверждения', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const api = mockApi({ 'GET /me': () => json(200, { ...owner, emailVerified: false }) });
    renderAt('/');

    expect(await screen.findByText('Подтвердите адрес электронной почты')).toBeInTheDocument();
    expect(api.calls('GET /me')).toHaveLength(1);

    api.on('GET /me', () => json(200, owner));
    await act(() => vi.advanceTimersByTimeAsync(10_000));

    expect(screen.queryByText('Подтвердите адрес электронной почты')).not.toBeInTheDocument();
    expect(api.calls('GET /me')).toHaveLength(2);

    // Адрес подтверждён — опрос прекращается.
    await act(() => vi.advanceTimersByTimeAsync(30_000));
    expect(api.calls('GET /me')).toHaveLength(2);
  });

  it('не напоминает участнику, который не владелец', async () => {
    mockApi({ 'GET /me': () => json(200, { ...owner, orgRole: 'operator', emailVerified: false }) });
    renderAt('/');

    expect(await screen.findByRole('navigation', { name: 'Разделы' })).toBeInTheDocument();
    expect(screen.queryByText('Подтвердите адрес электронной почты')).not.toBeInTheDocument();
  });
});

describe('установка на домашний экран (R0.9.7)', () => {
  it('браузер предлагает установку — кнопка «Установить» вызывает системный запрос и исчезает', async () => {
    mockApi({
      'GET /me': () => json(200, owner),
      [`GET /organizations/${owner.organizationId}/devices`]: () => json(200, { items: [], nextCursor: null }),
      [`GET /organizations/${owner.organizationId}/devices/status`]: () => json(200, { items: [] }),
    });
    renderAt('/devices');
    expect(await screen.findByRole('navigation', { name: 'Разделы' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Установить' })).not.toBeInTheDocument();

    const prompt = vi.fn(() => Promise.resolve());
    const event = Object.assign(new Event('beforeinstallprompt', { cancelable: true }), {
      prompt,
      userChoice: Promise.resolve({ outcome: 'accepted' as const }),
    });
    act(() => {
      window.dispatchEvent(event);
    });
    // Своя мини-панель браузера подавлена: установка — по кнопке.
    expect(event.defaultPrevented).toBe(true);

    await userEvent.click(await screen.findByRole('button', { name: 'Установить' }));
    expect(prompt).toHaveBeenCalledOnce();
    await vi.waitFor(() => {
      expect(screen.queryByRole('button', { name: 'Установить' })).not.toBeInTheDocument();
    });
  });
});
