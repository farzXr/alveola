// Сессия пользователя: GET /me (getCurrentUser) — единственный способ
// узнать, вошёл ли пользователь. Кука сессии HttpOnly, JavaScript её не
// видит (13a, раздел 9.2), поэтому «есть ли сессия» решает только сервер.
import { API_BASE_URL, isUnauthorized, unwrap, type Schema } from '@alveola/api-client';
import { useMutation, useQuery, useQueryClient, type QueryClient } from '@tanstack/react-query';
import { createContext, useContext } from 'react';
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

/**
 * Запрос сессии. refetchInterval — период опроса /me, пока экран ждёт
 * изменения на сервере (организация после регистрации, подтверждение
 * адреса — R0.9.2); у каждого подписчика свой период, запрос один.
 */
export function useSession(refetchInterval: number | false = false) {
  return useQuery({
    queryKey: sessionQueryKey,
    queryFn: fetchSession,
    // Профиль меняется редко; истечение сессии обнаруживается по 401 от
    // любого запроса (createQueryClient), а не частым опросом /me.
    staleTime: 5 * 60 * 1000,
    refetchInterval,
  });
}

/**
 * Пользователь сессии для защищённых маршрутов — значение, с которым
 * RequireAuth отрисовал их в последний раз. Экраны не подписываются на
 * запрос сессии сами: при её сбросе (выход, 401 от любого запроса) экран,
 * подписанный на запрос, мог перерисоваться раньше, чем RequireAuth его
 * размонтирует, — и упасть на пустой сессии («Unexpected Application
 * Error» вместо страницы входа). Значение контекста меняется только в
 * отрисовке RequireAuth, а пустую сессию она не передаёт детям, а уводит
 * на вход.
 */
export const CurrentUserContext = createContext<CurrentUser | null>(null);

/**
 * Текущий пользователь внутри защищённых маршрутов. organizationId есть
 * не всегда: пользователь без организации (только что создал учётную
 * запись) видит лишь регистрацию организации (RequireOrganization).
 */
export function useCurrentUser(): CurrentUser {
  const user = useContext(CurrentUserContext);
  if (!user) {
    throw new Error('useCurrentUser вызван вне RequireAuth');
  }
  return user;
}

/**
 * Организация текущего пользователя — параметр {orgId} всех путей
 * /organizations/{orgId}/…. Вызывается только в экранах под
 * RequireOrganization, где она гарантированно есть.
 */
export function useOrganizationId(): string {
  const { organizationId } = useCurrentUser();
  if (organizationId === undefined) {
    throw new Error('useOrganizationId вызван вне RequireOrganization');
  }
  return organizationId;
}

/** Сессия завершилась: RequireAuth переведёт на страницу входа. */
export function dropSession(queryClient: QueryClient): void {
  queryClient.setQueryData(sessionQueryKey, null);
}

/**
 * Удаляет из кэша всё, кроме сессии: после выхода или истечения сессии
 * данные организации не должны оставаться в памяти вкладки, за которой
 * может сесть другой человек. Вызывает RequireAuth, когда экраны уже
 * размонтированы: экран, отрисованный после удаления, создал бы свой
 * запрос в кэше заново (useQuery строит запрос при каждой отрисовке).
 */
export function forgetSessionData(queryClient: QueryClient): void {
  queryClient.removeQueries({ predicate: (query) => query.queryKey[0] !== sessionQueryKey[0] });
}

// Путь возврата после входа — только относительный путь своего
// источника (контракт startLogin: '^/[^/].*$'): «//host» и «/\host»
// браузер понял бы как адрес другого сайта.
const RETURN_TO = /^\/[^/\\]/;

/**
 * Адрес начала входа через BFF (GET /auth/login, FR-2). Переход по нему —
 * обычная навигация браузера, а не fetch: ответ — перенаправление на
 * страницу входа Keycloak, после которой сервер ставит куку сессии и
 * возвращает на returnTo. Корень «/» — значение сервера по умолчанию, и
 * передавать его незачем (шаблон контракта его и не допускает).
 */
export function loginUrl(returnTo?: string, idpAlias?: string): string {
  const url = `${API_BASE_URL}/auth/login`;
  const params = new URLSearchParams();
  if (returnTo !== undefined && RETURN_TO.test(returnTo)) params.set('returnTo', returnTo);
  // Вход через корпоративный SSO (R1.8.3): idpAlias — провайдер
  // организации, сервер сразу ведёт к нему (kc_idp_hint).
  if (idpAlias !== undefined) params.set('idpAlias', idpAlias);
  const query = params.toString();
  return query === '' ? url : `${url}?${query}`;
}

/**
 * Пользователь состоит в организации: у него есть роль организации либо
 * роли на площадках. Учётная запись входа через корпоративный SSO
 * привязана к организации провайдера с первого входа (organizationId
 * есть), но участником становится, только приняв приглашение (R1.8.3).
 */
export function isMember(user: Pick<CurrentUser, 'organizationId' | 'orgRole' | 'siteGrants'>): boolean {
  return user.organizationId !== undefined && (user.orgRole !== undefined || (user.siteGrants ?? []).length > 0);
}

/**
 * Выход (POST /auth/logout, UC_LOGOUT): сервер удаляет сессию и куки и
 * завершает сессию Keycloak. Origin браузер ставит сам, X-CSRF-Token —
 * клиент API. Ответ 401 (сессия уже завершена на другой вкладке)
 * сбрасывает сессию через createQueryClient — результат тот же.
 *
 * Здесь только сбрасывается сессия; данные организации из кэша удаляет
 * RequireAuth (forgetSessionData), когда уже увёл на вход и размонтировал
 * экраны. Удаление прямо здесь опережало бы перерисовку: между сбросом и
 * отрисовкой RequireAuth мог отрисоваться экран — например, лениво
 * загруженная страница, код которой пришёл как раз в этот момент, — и его
 * useQuery снова завёл бы запрос в уже очищенном кэше.
 */
export function useLogout() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: () => unwrap(api.POST('/auth/logout')),
    onSuccess: () => {
      dropSession(queryClient);
    },
  });
}
