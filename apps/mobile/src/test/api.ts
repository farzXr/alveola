// Подмена API в тестах приложения: таблица «метод и путь → ответ» как
// fetch клиента API (createMobileApi принимает fetch параметром). Каждый
// запрос записывается: тест проверяет метод, путь, параметры и заголовки
// (Authorization, Idempotency-Key).
import type { Problem, ProblemType } from '@alveola/api-client';

export type Handler = (request: Request) => Response | Promise<Response>;

export interface RecordedRequest {
  method: string;
  /** Путь без префикса /api/v1. */
  path: string;
  query: URLSearchParams;
  headers: Headers;
}

export const TEST_BASE_URL = 'https://api.test/api/v1';

export function json(status: number, body: unknown): Response {
  return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });
}

export function noContent(status = 204): Response {
  return new Response(null, { status });
}

export function problem(status: number, slug: string, extra: Record<string, unknown> = {}, headers: Record<string, string> = {}): Response {
  const body: Problem & Record<string, unknown> = {
    type: `https://api.alveola.ru/problems/${slug}` as ProblemType,
    title: slug,
    status,
    ...extra,
  };
  return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/problem+json', ...headers } });
}

/** fetch по таблице; запрос без обработчика — 501 и запись в unhandled. */
export function mockFetch(initial: Record<string, Handler> = {}) {
  const handlers = new Map(Object.entries(initial));
  const requests: RecordedRequest[] = [];
  const unhandled: string[] = [];
  const fetch = async (request: Request): Promise<Response> => {
    const url = new URL(request.url);
    const path = url.pathname.replace(/^\/api\/v1/, '');
    requests.push({ method: request.method, path, query: url.searchParams, headers: request.headers });
    const key = `${request.method} ${path}`;
    const handler = handlers.get(key);
    if (handler === undefined) {
      unhandled.push(key);
      return problem(501, 'internal', { detail: `нет обработчика ${key}` });
    }
    return handler(request);
  };
  return {
    fetch,
    requests,
    unhandled,
    on(key: string, handler: Handler) {
      handlers.set(key, handler);
    },
    calls(key: string): RecordedRequest[] {
      return requests.filter((r) => `${r.method} ${r.path}` === key);
    },
  };
}
