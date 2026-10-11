// Сессия пользователя: GET /me (getCurrentUser) — единственный способ
// узнать, вошёл ли пользователь. Кука сессии HttpOnly, JavaScript её не
// видит (13a, раздел 9.2), поэтому «есть ли сессия» решает только сервер.
import { isUnauthorized, unwrap, type Schema } from '@alveola/api-client';
import { useQuery, type QueryClient } from '@tanstack/react-query';
import { api } from './api.ts';

export type CurrentUser = Schema<'CurrentUser'>;

export const sessionQueryKey = ['session'] as const;

// 401 — не ошибка, а ответ «сессии нет»: запрос завершается значением
// null, и RequireAuth уводит на вход. Остальные ошибки (503 при
// недоступности движка авторизации) остаются ошибками: принять их за
// «сессии нет» значило бы выбросить пользователя на вход при сбое
// инфраструктуры.
async function fetchSession(): Promise<CurrentUser | null> {
  try {
    return await unwrap(api.GET('/me'));
  } catch (error) {
    if (isUnauthorized(error)) return null;
    throw error;
  }
}

export function useSession() {
  return useQuery({
    queryKey: sessionQueryKey,
    queryFn: fetchSession,
    // Профиль меняется редко; истечение сессии обнаруживается по 401 от
    // любого запроса (createQueryClient), а не частым опросом /me.
    staleTime: 5 * 60 * 1000,
  });
}

/**
 * Текущий пользователь внутри защищённых маршрутов. organizationId из
 * него — параметр {orgId} всех путей /organizations/{orgId}/….
 */
export function useCurrentUser(): CurrentUser {
  const { data } = useSession();
  if (!data) {
    throw new Error('useCurrentUser вызван вне RequireAuth');
  }
  return data;
}

/** Сессия завершилась: RequireAuth переведёт на страницу входа. */
export function dropSession(queryClient: QueryClient): void {
  queryClient.setQueryData(sessionQueryKey, null);
}
