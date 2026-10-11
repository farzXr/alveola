// Подмена API в тестах экранов: таблица «метод и путь → ответ» поверх
// подменённого globalThis.fetch (клиент API читает его при каждом
// запросе, R0.9.1). Каждый запрос записывается, и тест проверяет, что
// именно ушло на сервер: метод, путь, параметры, заголовки, тело.
import type { Problem, ProblemType } from '@alveola/api-client';
import { vi } from 'vitest';

/** Ответ на запрос. Вызывается на каждый запрос: тело Response читается один раз. */
export type Handler = (request: Request) => Response | Promise<Response>;

export interface RecordedRequest {
  method: string;
  /** Путь без префикса /api/v1: '/me', '/organizations/…/devices'. */
  path: string;
  query: URLSearchParams;
  headers: Headers;
  /** Тело JSON изменяющего запроса; undefined — тела нет. */
  body: unknown;
}

/** Ответ JSON; headers — дополнительные заголовки (ETag правила, R0.9.5). */
export function json(status: number, body: unknown, headers: Record<string, string> = {}): Response {
  return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json', ...headers } });
}

export function noContent(status = 204): Response {
  return new Response(null, { status });
}

/** Ответ application/problem+json с типом из каталога контракта и дополнительными полями. */
export function problem(status: number, slug: string, extra: Record<string, unknown> = {}): Response {
  const body: Problem & Record<string, unknown> = {
    type: `https://api.alveola.ru/problems/${slug}` as ProblemType,
    title: slug,
    status,
    ...extra,
  };
  return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/problem+json' } });
}

const API_PREFIX = '/api/v1';

/**
 * Подменяет fetch. Ключ таблицы — «МЕТОД /путь» без префикса /api/v1 и
 * без строки запроса: 'GET /me', 'POST /organizations'. Запрос без
 * обработчика получает 501 и попадает в unhandled — тест видит, что экран
 * обратился туда, куда не ожидалось. Снимается vi.unstubAllGlobals().
 */
export function mockApi(initial: Record<string, Handler> = {}) {
  const handlers = new Map(Object.entries(initial));
  const requests: RecordedRequest[] = [];
  const unhandled: string[] = [];

  vi.stubGlobal('fetch', async (request: Request) => {
    const url = new URL(request.url);
    const path = url.pathname.startsWith(API_PREFIX) ? url.pathname.slice(API_PREFIX.length) : url.pathname;
    const text = request.method === 'GET' ? '' : await request.clone().text();
    requests.push({
      method: request.method,
      path,
      query: url.searchParams,
      headers: request.headers,
      body: text === '' ? undefined : (JSON.parse(text) as unknown),
    });
    const key = `${request.method} ${path}`;
    const handler = handlers.get(key);
    if (handler === undefined) {
      unhandled.push(key);
      return problem(501, 'internal', { detail: `нет обработчика ${key}` });
    }
    return handler(request);
  });

  return {
    requests,
    unhandled,
    /** Заменить или добавить обработчик по ходу теста. */
    on(key: string, handler: Handler) {
      handlers.set(key, handler);
    },
    /** Запросы с данным ключом «МЕТОД /путь». */
    calls(key: string): RecordedRequest[] {
      return requests.filter((r) => `${r.method} ${r.path}` === key);
    },
  };
}
