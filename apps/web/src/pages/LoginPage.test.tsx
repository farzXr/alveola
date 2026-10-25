import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { loginUrl } from '../session.ts';
import { SSO_ALIAS_KEY } from '../sso.ts';
import { json, mockApi, problem } from '../test/api.ts';
import { ORG_ID, owner } from '../test/fixtures.ts';
import { renderAt } from '../test/render.tsx';

afterEach(() => {
  vi.unstubAllGlobals();
  localStorage.clear();
});

const ALIAS = `sso-${ORG_ID}`;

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

  it('ссылка на политику обработки персональных данных (R1.8.6) — в новой вкладке', async () => {
    mockApi({ 'GET /me': () => problem(401, 'unauthorized') });

    renderAt('/login');

    const policy = await screen.findByRole('link', { name: 'Политика обработки персональных данных' });
    expect(policy).toHaveAttribute('href', 'https://alveola.ru/privacy');
    expect(policy).toHaveAttribute('target', '_blank');
    expect(policy).toHaveAttribute('rel', 'noopener noreferrer');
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

// US-102 (R1.8.3): «Войти через SSO» ведёт на вход через провайдера
// организации — startLogin с idpAlias.
describe('LoginPage: вход через корпоративный SSO', () => {
  it('ссылка организации (?sso=) — кнопка «Войти через SSO» и запоминание провайдера', async () => {
    mockApi({ 'GET /me': () => problem(401, 'unauthorized') });

    renderAt(`/login?sso=${ALIAS}`);

    const sso = await screen.findByRole('link', { name: 'Войти через SSO' });
    expect(sso).toHaveAttribute('href', `/api/v1/auth/login?idpAlias=${ALIAS}`);
    expect(screen.getByRole('link', { name: 'Войти' })).toHaveAttribute('href', '/api/v1/auth/login');
    expect(localStorage.getItem(SSO_ALIAS_KEY)).toBe(ALIAS);
  });

  it('запомненный провайдер — кнопка без ссылки; «Это не моя организация» забывает его', async () => {
    localStorage.setItem(SSO_ALIAS_KEY, ALIAS);
    mockApi({ 'GET /me': () => problem(401, 'unauthorized') });

    renderAt('/login');

    expect(await screen.findByRole('link', { name: 'Войти через SSO' })).toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Это не моя организация' }));
    expect(localStorage.getItem(SSO_ALIAS_KEY)).toBeNull();
    expect(screen.queryByRole('link', { name: 'Войти через SSO' })).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Войти через SSO' })).toBeInTheDocument();
  });

  it('без ссылки — поле для ссылки входа администратора', async () => {
    mockApi({ 'GET /me': () => problem(401, 'unauthorized') });
    renderAt('/login');

    await userEvent.click(await screen.findByRole('button', { name: 'Войти через SSO' }));
    const field = screen.getByRole('textbox', { name: 'Ссылка для входа через SSO' });
    await userEvent.type(field, 'https://example.com/login');
    expect(screen.getByText('Это не ссылка для входа через SSO')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Продолжить' })).toBeDisabled();

    await userEvent.clear(field);
    await userEvent.type(field, `https://app.alveola.ru/login?sso=${ALIAS}`);
    await userEvent.click(screen.getByRole('button', { name: 'Продолжить' }));
    expect(screen.getByRole('link', { name: 'Войти через SSO' })).toHaveAttribute(
      'href',
      `/api/v1/auth/login?idpAlias=${ALIAS}`,
    );
    expect(localStorage.getItem(SSO_ALIAS_KEY)).toBe(ALIAS);
  });

  it.each([
    ['sso_unavailable', 'Вход через SSO недоступен'],
    ['sso_denied', 'Вход через SSO не выполнен'],
  ])('отказ сервера ?error=%s — причина на странице входа', async (error, title) => {
    mockApi({ 'GET /me': () => problem(401, 'unauthorized') });
    renderAt(`/login?error=${error}`);

    expect(await screen.findByRole('alert')).toHaveTextContent(title);
  });
});

describe('loginUrl', () => {
  it('с провайдером организации — idpAlias после returnTo', () => {
    expect(loginUrl('/alerts', ALIAS)).toBe(`/api/v1/auth/login?returnTo=%2Falerts&idpAlias=${ALIAS}`);
  });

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
