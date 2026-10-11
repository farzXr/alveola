import { act, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { dropSession } from '../session.ts';
import { json, mockApi, noContent, problem } from '../test/api.ts';
import { CSRF_TOKEN, clearCsrfCookie, owner, setCsrfCookie } from '../test/fixtures.ts';
import { renderAt } from '../test/render.tsx';

beforeEach(() => {
  setCsrfCookie();
});

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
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
