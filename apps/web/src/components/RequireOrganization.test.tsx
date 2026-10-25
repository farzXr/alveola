import { screen } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { json, mockApi } from '../test/api.ts';
import { federatedNewcomer, newcomer } from '../test/fixtures.ts';
import { renderAt } from '../test/render.tsx';

afterEach(() => {
  vi.unstubAllGlobals();
});

describe('RequireOrganization', () => {
  it('без организации — регистрация организации', async () => {
    mockApi({ 'GET /me': () => json(200, newcomer) });
    const { router } = renderAt('/devices');

    expect(await screen.findByRole('heading', { name: 'Регистрация организации' })).toBeInTheDocument();
    expect(router.state.location.pathname).toBe('/register');
  });

  // R1.8.3: вход через корпоративный SSO без принятого приглашения —
  // организация в токене есть, ролей нет; экраны организации не
  // открываются, а запросы к ней не отправляются.
  it('учётная запись входа через SSO без ролей — «Доступ не выдан» без запросов организации', async () => {
    const api = mockApi({ 'GET /me': () => json(200, federatedNewcomer) });
    renderAt('/devices');

    expect(await screen.findByRole('heading', { name: 'Доступ не выдан' })).toBeInTheDocument();
    expect(screen.getByRole('alert')).toHaveTextContent('ivan@school42.ru организации «ООО «Свежий воздух»»');
    expect(screen.getByRole('button', { name: 'Выйти' })).toBeInTheDocument();
    expect(api.requests.filter((r) => r.path.startsWith('/organizations/'))).toHaveLength(0);
  });
});
