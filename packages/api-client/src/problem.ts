// Ошибки API: тело RFC 9457 (application/problem+json) и исключение для
// кода, который работает с результатом через throw (TanStack Query).
//
// openapi-fetch не бросает исключений: он возвращает { data, error,
// response }. unwrap превращает неуспешный ответ в ApiError, чтобы
// состояние ошибки запроса было единообразным во всём приложении.
import type { components } from './schema.gen.ts';

/** Тело ошибки по RFC 9457; type — из закрытого каталога контракта. */
export type Problem = components['schemas']['Problem'];
export type ProblemType = Problem['type'];
export type ValidationProblem = components['schemas']['ValidationProblem'];
export type QuotaProblem = components['schemas']['QuotaProblem'];
/** Исчерпанный предел тарифа из ответа 429 quota-exceeded. */
export type Quota = NonNullable<QuotaProblem['quota']>;
export type SiteDeleteConflict = components['schemas']['SiteDeleteConflict'];
/** Ресурс, удерживающий площадку, из ответа 409 site-not-empty (FR-59). */
export type BlockingReference = NonNullable<SiteDeleteConflict['blockingReferences']>[number];

/** Проверка формы тела ошибки: обязательные поля Problem присутствуют и имеют нужный тип. */
export function isProblem(value: unknown): value is Problem {
  if (typeof value !== 'object' || value === null) return false;
  const v = value as Record<string, unknown>;
  return typeof v.type === 'string' && typeof v.title === 'string' && typeof v.status === 'number';
}

/**
 * Неуспешный ответ API. problem заполнен, если тело — Problem; иначе
 * (ответ прокси, пустое тело) остаётся undefined и известен только status.
 */
export class ApiError extends Error {
  readonly status: number;
  readonly problem: Problem | undefined;

  constructor(status: number, problem: Problem | undefined) {
    super(problem ? `${status} ${problem.title}` : `HTTP ${status}`);
    this.name = 'ApiError';
    this.status = status;
    this.problem = problem;
  }

  /**
   * Сравнение с типом из каталога. Клиент различает случаи по type, а не
   * по тексту detail (описание схемы Problem).
   */
  is(type: ProblemType): boolean {
    return this.problem?.type === type;
  }
}

/** Нет сессии: ответ 401 (вид Unauthenticated, 00-conventions.md, раздел 8). */
export function isUnauthorized(error: unknown): boolean {
  return error instanceof ApiError && error.status === 401;
}

// Тип данных успешного ответа openapi-fetch. Для ответа без тела (204)
// openapi-fetch возвращает data: undefined, а его тип — never; never
// заменяется на undefined, иначе код после await unwrap(...) считался бы
// недостижимым.
type SuccessData<R> = R extends { data: infer D } ? ([D] extends [never] ? undefined : D) : never;

/**
 * Данные успешного ответа либо ApiError. Использование:
 *
 *   const me = await unwrap(api.GET('/me'));
 */
export async function unwrap<R extends { data?: unknown; error?: unknown; response: Response }>(
  request: Promise<R>,
): Promise<SuccessData<R>> {
  const result = await request;
  if (!result.response.ok) {
    throw new ApiError(result.response.status, isProblem(result.error) ? result.error : undefined);
  }
  return result.data as SuccessData<R>;
}

/**
 * Нарушения по полям из ответа 422 validation-failed (схема
 * ValidationProblem): указатель JSON Pointer без начального «/» → текст
 * нарушения. Форма показывает текст под своим полем: «/ownerEmail» →
 * ключ ownerEmail, «/thresholds/0/value» → thresholds/0/value. Для любой
 * другой ошибки — пустой объект: форма показывает её общим сообщением.
 * Если на одно поле пришло несколько нарушений, остаётся первое.
 */
export function fieldErrors(error: unknown): Record<string, string> {
  const out: Record<string, string> = {};
  if (!(error instanceof ApiError) || !error.is('https://api.alveola.ru/problems/validation-failed')) return out;
  // Problem — базовая схема; поле errors есть у тела ValidationProblem,
  // и isProblem сохранил его вместе с остальным телом ответа.
  const errors = (error.problem as Partial<ValidationProblem>).errors;
  if (!Array.isArray(errors)) return out;
  for (const e of errors) {
    const key = e.pointer.replace(/^\//, '');
    out[key] ??= e.detail;
  }
  return out;
}

/**
 * Исчерпанный предел тарифа из ответа 429 quota-exceeded (схема
 * QuotaProblem, FR-11a): ресурс, занято сейчас и предел. Экран показывает
 * его по этим полям, а не по тексту detail. Для любой другой ошибки — в
 * том числе 429 rate-limited, у которого поля quota нет, — undefined.
 */
export function quotaOf(error: unknown): Quota | undefined {
  if (!(error instanceof ApiError) || !error.is('https://api.alveola.ru/problems/quota-exceeded')) return undefined;
  // Problem — базовая схема; поле quota есть у тела QuotaProblem, и
  // isProblem сохранил его вместе с остальным телом ответа.
  return (error.problem as QuotaProblem).quota;
}

/**
 * Что удерживает площадку от удаления — перечень blockingReferences ответа
 * 409 site-not-empty (схема SiteDeleteConflict, FR-59): закреплённые
 * устройства и правила уровня площадки. Экран называет их, чтобы
 * администратор знал, что открепить. Для любой другой ошибки — в том
 * числе 409 conflict без перечня — undefined.
 */
export function blockingReferencesOf(error: unknown): BlockingReference[] | undefined {
  if (!(error instanceof ApiError) || !error.is('https://api.alveola.ru/problems/site-not-empty')) return undefined;
  // Problem — базовая схема; поле blockingReferences есть у тела
  // SiteDeleteConflict, и isProblem сохранил его вместе с остальным телом.
  const refs = (error.problem as SiteDeleteConflict).blockingReferences;
  return Array.isArray(refs) ? refs : [];
}
