import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { json, mockApi, problem } from '../test/api.ts';
import { CSRF_TOKEN, ORG_ID, clearCsrfCookie, newcomer, owner, setCsrfCookie } from '../test/fixtures.ts';
import { renderAt } from '../test/render.tsx';

beforeEach(() => {
  setCsrfCookie();
});

afterEach(() => {
  vi.unstubAllGlobals();
  clearCsrfCookie();
});

const created = { id: ORG_ID, name: 'ООО «Свежий воздух»', plan: 'trial', status: 'pendingVerification' };

describe('RegisterPage', () => {
  it('пользователя без организации уводит с экранов организации на регистрацию', async () => {
    mockApi({ 'GET /me': () => json(200, newcomer) });

    const { router } = renderAt('/devices');

    expect(await screen.findByRole('heading', { name: 'Регистрация организации' })).toBeInTheDocument();
    expect(router.state.location.pathname).toBe('/register');
    // Адрес владельца — адрес учётной записи, не редактируется.
    expect(screen.getByLabelText('Адрес владельца')).toHaveValue('owner@example.com');
    expect(screen.getByLabelText('Адрес владельца')).toHaveAttribute('readonly');
    expect(screen.queryByRole('navigation', { name: 'Разделы' })).not.toBeInTheDocument();
  });

  it(
    'регистрирует организацию, ждёт её появления в /me и переводит на дашборд',
    { timeout: 10_000 },
    async () => {
      const api = mockApi({
        'GET /me': () => json(200, newcomer),
        'POST /organizations': () => json(201, created),
      });
      const { router } = renderAt('/register');

      await userEvent.type(await screen.findByLabelText('Название организации'), ' ООО «Свежий воздух» ');
      await userEvent.click(screen.getByRole('button', { name: 'Зарегистрировать' }));

      expect(await screen.findByRole('heading', { name: 'Организация зарегистрирована' })).toBeInTheDocument();
      expect(screen.getByText(/Письмо со ссылкой для подтверждения адреса отправлено/)).toHaveTextContent(
        'owner@example.com',
      );
      const [post] = api.calls('POST /organizations');
      expect(post?.body).toEqual({ name: 'ООО «Свежий воздух»', ownerEmail: 'owner@example.com', plan: 'trial' });
      // Изменяющий запрос несёт ключ идемпотентности и CSRF-токен из куки.
      expect(post?.headers.get('X-CSRF-Token')).toBe(CSRF_TOKEN);
      expect(post?.headers.get('Idempotency-Key')).toMatch(/^[0-9a-f-]{36}$/);

      // Учётная запись привязана к организации: следующий опрос /me
      // возвращает organizationId.
      api.on('GET /me', () => json(200, { ...owner, emailVerified: false }));

      expect(await screen.findByRole('navigation', { name: 'Разделы' }, { timeout: 5000 })).toBeInTheDocument();
      expect(router.state.location.pathname).toBe('/');
      // Адрес ещё не подтверждён — напоминание владельцу.
      expect(screen.getByText('Подтвердите адрес электронной почты')).toBeInTheDocument();
      expect(api.calls('GET /me').length).toBeGreaterThanOrEqual(2);
    },
  );

  it('показывает нарушения 422 под полями формы', async () => {
    mockApi({
      'GET /me': () => json(200, newcomer),
      'POST /organizations': () =>
        problem(422, 'validation-failed', {
          detail: 'Запрос содержит недопустимые значения.',
          errors: [
            { pointer: '/name', detail: 'имя организации не задано', code: 'required' },
            { pointer: '/ownerEmail', detail: 'адрес владельца должен совпадать с адресом учётной записи' },
          ],
        }),
    });
    renderAt('/register');

    await userEvent.type(await screen.findByLabelText('Название организации'), 'X');
    await userEvent.click(screen.getByRole('button', { name: 'Зарегистрировать' }));

    expect(await screen.findByText('имя организации не задано')).toBeInTheDocument();
    expect(screen.getByText('адрес владельца должен совпадать с адресом учётной записи')).toBeInTheDocument();
    expect(screen.getByLabelText('Название организации')).toHaveAttribute('aria-invalid', 'true');
    expect(screen.queryByText('Организация не зарегистрирована')).not.toBeInTheDocument();
  });

  it('показывает прочие отказы общим сообщением с пояснением сервера', async () => {
    mockApi({
      'GET /me': () => json(200, newcomer),
      'POST /organizations': () => problem(409, 'conflict', { detail: 'Пользователь уже состоит в организации.' }),
    });
    renderAt('/register');

    await userEvent.type(await screen.findByLabelText('Название организации'), 'ООО «Свежий воздух»');
    await userEvent.click(screen.getByRole('button', { name: 'Зарегистрировать' }));

    const alert = await screen.findByRole('alert');
    expect(alert).toHaveTextContent('Организация не зарегистрирована');
    expect(alert).toHaveTextContent('Пользователь уже состоит в организации.');
  });

  it('не отправляет пустое название', async () => {
    const api = mockApi({ 'GET /me': () => json(200, newcomer) });
    renderAt('/register');

    await userEvent.click(await screen.findByRole('button', { name: 'Зарегистрировать' }));

    expect(screen.getByText('Укажите название')).toBeInTheDocument();
    expect(api.calls('POST /organizations')).toHaveLength(0);
  });

  it('пользователя с организацией уводит с регистрации на дашборд', async () => {
    mockApi({ 'GET /me': () => json(200, owner) });

    const { router } = renderAt('/register');

    expect(await screen.findByRole('navigation', { name: 'Разделы' })).toBeInTheDocument();
    expect(router.state.location.pathname).toBe('/');
  });
});
