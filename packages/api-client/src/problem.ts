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
