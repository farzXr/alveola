// Клиент API мобильного приложения — тот же @alveola/api-client, что у
// веб-клиента (шаг 13: типы и вызовы из одной спецификации), со схемой
// bearerAuth вместо куки BFF:
//   - каждый запрос несёт Authorization: Bearer <токен доступа> сеанса;
//   - CSRF-токена нет: проверка CSRF Gateway относится только к куке
//     сессии (00-conventions.md, раздел 14), кук приложение не читает;
//   - ключ идемпотентности — expo-crypto: в Hermes нет crypto.randomUUID;
//   - ответ 401 завершает сеанс (экран входа), как createQueryClient
//     веб-клиента; кроме требования повторной аутентификации со вторым
//     фактором (RFC 9470, error="insufficient_user_authentication",
//     05-api-contracts-overview, раздел 2.6): сеанс жив, отказана одна
//     операция. Операций с повышенной аутентификацией у приложения нет.
import { createApiClient, type ApiClient } from '@alveola/api-client';
import { randomUUID } from 'expo-crypto';
import type { AuthManager } from './auth/manager.ts';

export interface MobileApiOptions {
  baseUrl: string;
  auth: Pick<AuthManager, 'accessToken' | 'expire'>;
  /** Реализация fetch; по умолчанию глобальная (подменяется в тестах). */
  fetch?: (request: Request) => Promise<Response>;
  newIdempotencyKey?: () => string;
}

export function createMobileApi(o: MobileApiOptions): ApiClient {
  const client = createApiClient({
    baseUrl: o.baseUrl,
    fetch: o.fetch,
    newIdempotencyKey: o.newIdempotencyKey ?? randomUUID,
    readCookies: () => '',
  });
  client.use({
    async onRequest({ request }) {
      const token = await o.auth.accessToken();
      if (token !== undefined) request.headers.set('Authorization', `Bearer ${token}`);
      return request;
    },
    onResponse({ response }) {
      if (response.status === 401 && !stepUpRequired(response)) o.auth.expire();
      return undefined;
    },
  });
  return client;
}

/** Ответ 401 требует второго фактора для операции, а не нового сеанса. */
export function stepUpRequired(response: Response): boolean {
  return (response.headers.get('WWW-Authenticate') ?? '').includes('insufficient_user_authentication');
}
