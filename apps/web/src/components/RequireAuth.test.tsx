import type { Problem, Schema } from '@alveola/api-client';
import { screen, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { renderAt } from '../test/render.tsx';

// fetch подменяется целиком: клиент API читает globalThis.fetch при каждом
// запросе, поэтому подмена действует и на экземпляр, созданный при
// импорте src/api.ts.
const fetchMock = vi.fn<(request: Request) => Promise<Response>>();

beforeEach(() => {
  vi.stubGlobal('fetch', fetchMock);
});

afterEach(() => {
  vi.unstubAllGlobals();
  fetchMock.mockReset();
});

// Каждый вызов получает новый Response: тело читается один раз, и при
// повторе запроса общий объект дал бы «Body has already been read».
function respondWith(status: number, body: unknown, contentType: string) {
  fetchMock.mockImplementation(() =>
    Promise.resolve(new Response(JSON.stringify(body), { status, headers: { 'Content-Type': contentType } })),
  );
}

const unauthorized: Problem = {
  type: 'https://api.alveola.ru/problems/unauthorized',
  title: 'Требуется вход',
  status: 401,
};

const user: Schema<'CurrentUser'> = {
  userId: '0192f0c8-0000-7000-8000-000000000010',
  email: 'owner@example.com',
  organizationId: '0192f0c8-0000-7000-8000-000000000001',
  organizationName: 'ООО «Свежий воздух»',
  orgRole: 'owner',
};

describe('RequireAuth', () => {
  it('без сессии (401 от GET /me) переводит на страницу входа', async () => {
    respondWith(401, unauthorized, 'application/problem+json');

    const { router } = renderAt('/devices?sort=name');

    expect(await screen.findByRole('heading', { name: 'Вход' })).toBeInTheDocument();
    expect(router.state.location.pathname).toBe('/login');
    // Адрес возврата сохраняется для входа (R0.9.2).
    expect(router.state.location.state).toEqual({ from: '/devices?sort=name' });
    expect(screen.queryByRole('navigation', { name: 'Разделы' })).not.toBeInTheDocument();

    expect(fetchMock).toHaveBeenCalledTimes(1);
    const request = fetchMock.mock.calls[0]![0];
    expect(request.method).toBe('GET');
    expect(new URL(request.url).pathname).toBe('/api/v1/me');
    expect(request.credentials).toBe('include');
  });

  it('с сессией показывает макет с навигацией и запрошенный раздел', async () => {
    respondWith(200, user, 'application/json');

    const { router } = renderAt('/devices');

    expect(await screen.findByRole('heading', { name: 'Устройства' })).toBeInTheDocument();
    expect(router.state.location.pathname).toBe('/devices');
    expect(screen.getByText('ООО «Свежий воздух»')).toBeInTheDocument();

    const nav = screen.getByRole('navigation', { name: 'Разделы' });
    const links = within(nav).getAllByRole('link');
    expect(links.map((link) => link.textContent)).toEqual([
      'Дашборд',
      'Устройства',
      'Площадки',
      'Правила',
      'Тревоги',
      'Участники',
      'Журнал доставки',
      // Журнал действий в организации — раздел владельца (R2.7.1).
      'Журнал действий',
      'Организация',
      'Мои оповещения',
      'Политика обработки персональных данных',
    ]);
    expect(within(nav).getByRole('link', { name: 'Устройства' })).toHaveAttribute('aria-current', 'page');
  });

  // 503 повторяется дважды с задержкой 1 и 2 с (createQueryClient), поэтому
  // тест длится около трёх секунд и получает увеличенный предел.
  it('при недоступности сервера показывает ошибку, а не страницу входа', { timeout: 10_000 }, async () => {
    respondWith(
      503,
      { type: 'https://api.alveola.ru/problems/authz-unavailable', title: 'Сервис временно недоступен', status: 503 },
      'application/problem+json',
    );

    const { router } = renderAt('/');

    expect(await screen.findByText('Не удалось проверить сессию', {}, { timeout: 8000 })).toBeInTheDocument();
    expect(screen.getByText('503 Сервис временно недоступен')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Повторить' })).toBeInTheDocument();
    expect(router.state.location.pathname).toBe('/');
    // Первый запрос и два повтора: 5xx повторяется, 401 — нет (см. первый тест).
    expect(fetchMock).toHaveBeenCalledTimes(3);
  });
});
