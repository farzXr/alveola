// Публичный вход пакета: порождённые типы контракта, клиент и ошибки.
import type { components } from './schema.gen.ts';

export type { components, operations, paths } from './schema.gen.ts';
export {
  API_BASE_URL,
  CSRF_COOKIE,
  CSRF_HEADER,
  IDEMPOTENCY_KEY_HEADER,
  createApiClient,
  mutationHeaders,
  readCookie,
  type ApiClient,
  type ApiClientOptions,
  type ClientPaths,
} from './client.ts';
export {
  ApiError,
  blockingReferencesOf,
  fieldErrors,
  isProblem,
  isUnauthorized,
  quotaOf,
  unwrap,
  type BlockingReference,
  type Problem,
  type ProblemType,
  type Quota,
  type QuotaProblem,
  type SiteDeleteConflict,
  type ValidationProblem,
} from './problem.ts';

/** Схема из components.schemas по имени: Schema<'CurrentUser'>. */
export type Schema<Name extends keyof components['schemas']> = components['schemas'][Name];
