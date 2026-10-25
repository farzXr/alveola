import { act, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { json, mockApi, problem } from '../test/api.ts';
import {
  CSRF_TOKEN,
  ORG_ID,
  USER_ID,
  clearCsrfCookie,
  federatedNewcomer,
  newcomer,
  owner,
  setCsrfCookie,
} from '../test/fixtures.ts';
import { renderAt } from '../test/render.tsx';

beforeEach(() => {
  setCsrfCookie();
});

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
  clearCsrfCookie();
});

const TOKEN = 'k3J9xQ2mZ8vB7nL4pR6tY1wE5uI0oA3sD9fG2hJ'; // gitleaks:allow -- токен приглашения тестов
const ACCEPT = `/invitations/${TOKEN}/accept`;
const invited = { ...newcomer, email: 'kate@example.com' };

describe('AcceptInvitationPage', () => {
  it('без сессии — вход с возвратом к приглашению и подсказкой о регистрации', async () => {
    mockApi({ 'GET /me': () => problem(401, 'unauthorized') });
    const { router } = renderAt(`/invitations/${TOKEN}`);

    expect(await screen.findByRole('heading', { name: 'Вход' })).toBeInTheDocument();
    expect(router.state.location.pathname).toBe('/login');
    expect(screen.getByText('Вас пригласили в организацию')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Войти' })).toHaveAttribute(
      'href',
      `/api/v1/auth/login?returnTo=%2Finvitations%2F${TOKEN}`,
    );
    // Регистрировать свою организацию приглашённому незачем.
    expect(screen.queryByRole('link', { name: 'Зарегистрировать организацию' })).not.toBeInTheDocument();
  });

  it('принимает по нажатию, ждёт организацию в /me и открывает дашборд', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const api = mockApi({
      'GET /me': () => json(200, invited),
      [`POST ${ACCEPT}`]: () =>
        json(200, { userId: USER_ID, email: 'kate@example.com', role: 'operator', status: 'active' }),
      [`GET /organizations/${ORG_ID}/devices`]: () => json(200, { items: [], nextCursor: null }),
      [`GET /organizations/${ORG_ID}/telemetry/latest`]: () => json(200, { items: [] }),
      [`GET /organizations/${ORG_ID}/devices/status`]: () => json(200, { items: [] }),
    });
    const { router } = renderAt(`/invitations/${TOKEN}`);

    expect(await screen.findByRole('heading', { name: 'Приглашение в организацию' })).toBeInTheDocument();
    expect(screen.getByText('kate@example.com')).toBeInTheDocument();
    // Открытие ссылки само ничего не принимает.
    expect(api.calls(`POST ${ACCEPT}`)).toHaveLength(0);

    await userEvent.click(screen.getByRole('button', { name: 'Принять приглашение' }));

    expect(await screen.findByRole('heading', { name: 'Приглашение принято' })).toBeInTheDocument();
    expect(screen.getByText('Вы присоединились к организации с ролью «Дежурный».')).toBeInTheDocument();
    const [accept] = api.calls(`POST ${ACCEPT}`);
    expect(accept?.headers.get('X-CSRF-Token')).toBe(CSRF_TOKEN);
    expect(accept?.headers.get('Idempotency-Key')).toMatch(/^[0-9a-f-]{36}$/);

    // Identity & Access привязала учётную запись — /me с организацией.
    api.on('GET /me', () => json(200, { ...owner, email: 'kate@example.com', orgRole: 'operator' }));
    await act(() => vi.advanceTimersByTimeAsync(2_000));

    expect(await screen.findByRole('heading', { name: 'Дашборд' })).toBeInTheDocument();
    expect(router.state.location.pathname).toBe('/');
  });

  it('404 — одно сообщение на все причины: неверная, истёкшая, использованная ссылка, другой адрес', async () => {
    mockApi({ 'GET /me': () => json(200, invited), [`POST ${ACCEPT}`]: () => problem(404, 'not-found') });
    renderAt(`/invitations/${TOKEN}`);

    await userEvent.click(await screen.findByRole('button', { name: 'Принять приглашение' }));

    const alert = await screen.findByRole('alert');
    expect(alert).toHaveTextContent('Приглашение не принято');
    expect(alert).toHaveTextContent('срок приглашения истёк, оно уже принято или отозвано');
    expect(alert).toHaveTextContent('вошли учётной записью с другим адресом');
  });

  it('429 quota-exceeded — предел пользователей по полю quota', async () => {
    mockApi({
      'GET /me': () => json(200, invited),
      [`POST ${ACCEPT}`]: () => problem(429, 'quota-exceeded', { quota: { resource: 'users', current: 5, limit: 5 } }),
    });
    renderAt(`/invitations/${TOKEN}`);

    await userEvent.click(await screen.findByRole('button', { name: 'Принять приглашение' }));

    expect(await screen.findByRole('alert')).toHaveTextContent('пользователей с учётом приглашений — 5 из 5');
  });

  it('учётная запись уже в организации — объяснение без запроса', async () => {
    const api = mockApi({ 'GET /me': () => json(200, owner) });
    renderAt(`/invitations/${TOKEN}`);

    expect(await screen.findByRole('alert')).toHaveTextContent(
      'эта учётная запись уже состоит в организации «ООО «Свежий воздух»»',
    );
    expect(screen.queryByRole('button', { name: 'Принять приглашение' })).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Выйти' })).toBeInTheDocument();
    expect(api.calls(`POST ${ACCEPT}`)).toHaveLength(0);
  });

  // R1.8.3: учётная запись входа через SSO привязана к организации
  // провайдера с первого входа, но приглашение своей организации
  // принимает — экран не считает её участником, пока нет роли.
  it('учётная запись входа через SSO без ролей принимает приглашение', async () => {
    const api = mockApi({ 'GET /me': () => json(200, federatedNewcomer) });
    api.on(`POST ${ACCEPT}`, () =>
      json(200, { userId: USER_ID, email: federatedNewcomer.email, role: 'operator', status: 'active' }),
    );
    renderAt(`/invitations/${TOKEN}`);

    await userEvent.click(await screen.findByRole('button', { name: 'Принять приглашение' }));
    expect(await screen.findByText('Вы присоединились к организации с ролью «Дежурный».')).toBeInTheDocument();
    expect(api.calls(`POST ${ACCEPT}`)).toHaveLength(1);
  });
});
