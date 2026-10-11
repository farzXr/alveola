import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { loginUrl } from '../session.ts';
import { json, mockApi, problem } from '../test/api.ts';
import { owner } from '../test/fixtures.ts';
import { renderAt } from '../test/render.tsx';

afterEach(() => {
  vi.unstubAllGlobals();
});

describe('LoginPage', () => {
  it('кнопка «Войти» ведёт на вход через BFF с адресом возврата', async () => {
    mockApi({ 'GET /me': () => problem(401, 'unauthorized') });

    renderAt('/devices?sort=name');

    const login = await screen.findByRole('link', { name: 'Войти' });
    // Обычная ссылка, а не fetch: ответ сервера — перенаправление на
    // страницу Keycloak, которое должен выполнить сам браузер.
    expect(login).toHaveAttribute('href', '/api/v1/auth/login?returnTo=%2Fdevices%3Fsort%3Dname');
    expect(screen.getByRole('link', { name: 'Зарегистрировать организацию' })).toHaveAttribute(
      'href',
      '/api/v1/auth/login?returnTo=%2Fregister',
    );
  });

  it('при открытии /login напрямую возвращает на корень без returnTo', async () => {
    mockApi({ 'GET /me': () => problem(401, 'unauthorized') });

    renderAt('/login');

    expect(await screen.findByRole('link', { name: 'Войти' })).toHaveAttribute('href', '/api/v1/auth/login');
  });

  it('ссылка «Забыли пароль?» открывает восстановление доступа', async () => {
    mockApi({ 'GET /me': () => problem(401, 'unauthorized') });
    const { router } = renderAt('/login');

    await userEvent.click(await screen.findByRole('link', { name: 'Забыли пароль?' }));

    expect(router.state.location.pathname).toBe('/password-reset');
    expect(screen.getByRole('heading', { name: 'Восстановление доступа' })).toBeInTheDocument();
  });

  it('с действующей сессией уводит на дашборд', async () => {
    mockApi({ 'GET /me': () => json(200, owner) });

    const { router } = renderAt('/login');

    expect(await screen.findByRole('navigation', { name: 'Разделы' })).toBeInTheDocument();
    expect(router.state.location.pathname).toBe('/');
  });
});

describe('loginUrl', () => {
  it.each([
    [undefined, '/api/v1/auth/login'],
    ['/', '/api/v1/auth/login'],
    ['/alerts/42', '/api/v1/auth/login?returnTo=%2Falerts%2F42'],
    // Адрес другого сайта: «//host» и «/\host» браузер разрешает как
    // абсолютный — такой returnTo не передаётся (сервер его и не примет).
    ['//evil.example/path', '/api/v1/auth/login'],
    ['/\\evil.example', '/api/v1/auth/login'],
    ['https://evil.example/', '/api/v1/auth/login'],
  ])('%s → %s', (returnTo, url) => {
    expect(loginUrl(returnTo)).toBe(url);
  });
});
