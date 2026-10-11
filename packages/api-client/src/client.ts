// Клиент клиентского API поверх openapi-fetch.
//
// Пути, параметры, тела и ответы типизированы порождённым schema.gen.ts:
// переименование поля или пути в alveola-api.yaml после make gen-ts
// становится ошибкой tsc в каждом месте, где поле используется (О-4,
// 13a-technology-stack.md, раздел 9.1).
//
// Клиент добавляет к запросу то, что контракт требует от каждого вызова
// и что вызывающему коду незачем повторять:
//   - куку сессии __Host-sid (credentials: 'include', схема bffSession);
//   - Idempotency-Key для изменяющих методов (правило 5 контракта);
//   - X-CSRF-Token из куки __Host-csrf для изменяющих методов (схема
//     bffSession: double-submit-токен).
import createClient, { type Client, type Middleware } from 'openapi-fetch';
import type { paths } from './schema.gen.ts';

/** Префикс клиентского API: путь из servers контракта, тот же источник (00-conventions.md, раздел 14). */
export const API_BASE_URL = '/api/v1';

export const IDEMPOTENCY_KEY_HEADER = 'Idempotency-Key';
export const CSRF_HEADER = 'X-CSRF-Token';
export const CSRF_COOKIE = '__Host-csrf';

// Безопасные методы (GET, HEAD, OPTIONS) состояние не меняют, и ни ключ
// идемпотентности, ни CSRF-токен им не нужны.
const MUTATING_METHODS = new Set(['POST', 'PUT', 'PATCH', 'DELETE']);

// --- Типы: заголовки, которые подставляет клиент ------------------------
//
// В контракте Idempotency-Key — обязательный параметр (required: true), и
// порождённый тип требует передавать его в каждом изменяющем вызове. Клиент
// подставляет его сам, поэтому в типах путей, с которыми работает
// приложение, параметр становится необязательным: явный ключ по-прежнему
// можно передать (например, чтобы повтор той же формы после сетевой ошибки
// шёл с тем же ключом). Остальные заголовки (If-Match) остаются
// обязательными, как в контракте.

type AutoHeader = typeof IDEMPOTENCY_KEY_HEADER;

type Simplify<T> = { [K in keyof T]: T[K] };

type RelaxHeader<H> = Simplify<Omit<H, AutoHeader> & { [K in Extract<keyof H, AutoHeader>]?: H[K] }>;

// Partial<X> extends X истинно, только если у X нет обязательных ключей:
// тогда и весь объект header становится необязательным.
type RelaxParameters<P> = P extends { header: infer H }
  ? Partial<RelaxHeader<H>> extends RelaxHeader<H>
    ? Simplify<Omit<P, 'header'> & { header?: RelaxHeader<H> }>
    : Simplify<Omit<P, 'header'> & { header: RelaxHeader<H> }>
  : P;

type RelaxOperation<O> = O extends { parameters: infer P }
  ? Simplify<Omit<O, 'parameters'> & { parameters: RelaxParameters<P> }>
  : O;

/** Пути контракта с необязательным Idempotency-Key: его подставляет клиент. */
export type ClientPaths = {
  [Path in keyof paths]: {
    [Method in keyof paths[Path]]: Method extends 'parameters'
      ? paths[Path][Method]
      : RelaxOperation<paths[Path][Method]>;
  };
};

export type ApiClient = Client<ClientPaths>;

export interface ApiClientOptions {
  /** Адрес API; по умолчанию /api/v1 того же источника. */
  baseUrl?: string;
  /** Реализация fetch; по умолчанию globalThis.fetch на момент вызова (подменяется в тестах). */
  fetch?: (request: Request) => Promise<Response>;
  /** Источник ключей идемпотентности; по умолчанию crypto.randomUUID. */
  newIdempotencyKey?: () => string;
  /** Строка кук; по умолчанию document.cookie (в браузере) или пусто. */
  readCookies?: () => string;
}

/** Значение куки по имени из строки document.cookie; undefined, если куки нет. */
export function readCookie(cookies: string, name: string): string | undefined {
  for (const part of cookies.split(';')) {
    const eq = part.indexOf('=');
    if (eq === -1) continue;
    if (part.slice(0, eq).trim() === name) {
      return decodeURIComponent(part.slice(eq + 1).trim());
    }
  }
  return undefined;
}

// openapi-fetch собирает new Request(baseUrl + путь). Браузер разрешает
// относительный адрес от адреса документа, а Request в Node.js (vitest с
// jsdom) принимает только абсолютный и падает с «Failed to parse URL».
// Поэтому префикс разрешается от location.origin явно — в браузере
// результат тот же.
function defaultBaseUrl(): string {
  return typeof location === 'undefined' ? API_BASE_URL : new URL(API_BASE_URL, location.origin).href;
}

function defaultReadCookies(): string {
  return typeof document === 'undefined' ? '' : document.cookie;
}

/**
 * Промежуточный обработчик изменяющих запросов: ключ идемпотентности и
 * CSRF-токен. Явно переданный ключ не заменяется.
 */
export function mutationHeaders(newKey: () => string, readCookies: () => string): Middleware {
  return {
    onRequest({ request }) {
      if (!MUTATING_METHODS.has(request.method)) return undefined;
      if (!request.headers.has(IDEMPOTENCY_KEY_HEADER)) {
        request.headers.set(IDEMPOTENCY_KEY_HEADER, newKey());
      }
      const csrf = readCookie(readCookies(), CSRF_COOKIE);
      if (csrf !== undefined) {
        request.headers.set(CSRF_HEADER, csrf);
      }
      return request;
    },
  };
}

/**
 * Создаёт клиент API. В приложении — один экземпляр на вкладку
 * (apps/web/src/api.ts); тесты создают свой с подменённым fetch.
 */
export function createApiClient(options: ApiClientOptions = {}): ApiClient {
  const client = createClient<ClientPaths>({
    baseUrl: options.baseUrl ?? defaultBaseUrl(),
    // Сессия — HttpOnly-кука __Host-sid; токен в браузер не попадает
    // (13a, раздел 9.2). Запросы идут на тот же источник, include явно
    // фиксирует, что кука отправляется всегда.
    credentials: 'include',
    // globalThis.fetch читается при каждом запросе, а не при создании
    // клиента: иначе подмена fetch в тесте после импорта модуля не
    // действовала бы.
    fetch: options.fetch ?? ((request: Request) => globalThis.fetch(request)),
  });
  client.use(
    mutationHeaders(
      options.newIdempotencyKey ?? (() => crypto.randomUUID()),
      options.readCookies ?? defaultReadCookies,
    ),
  );
  return client;
}
