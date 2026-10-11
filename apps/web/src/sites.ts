// Площадки организации (US-206, FR-53, FR-59) и роли на площадках
// (US-207, US-208, FR-55, FR-56).
//
// Правила контракта и сервера (R1.3.5, R1.3.6, R1.3.8), на которые
// опирается экран:
//   - listSites — роли организации видят все площадки, роль площадки —
//     только свои (FR-10a); порядок — по имени;
//   - создание, удаление, выдача и отзыв ролей на площадке —
//     organization.administer; переименование и перечень ролей площадки —
//     site.administer (и администратору этой площадки);
//   - имя уникально среди площадок организации (409, причина в detail);
//     сверх предела площадок тарифа — 429 quota-exceeded с полем quota;
//   - переименование — только с If-Match из ETag карточки (getSite) или
//     предыдущего изменения; без него — 428, устаревшая версия — 412;
//   - удаление площадки, на которую ссылаются устройства или правила, —
//     409 site-not-empty с перечнем blockingReferences: каскада нет;
//   - роль на площадке — admin, operator или viewer (владельца на площадке
//     нет, FR-60); повторная выдача заменяет роль.
import { ApiError, unwrap, type BlockingReference, type Schema } from '@alveola/api-client';
import { useMutation, useQuery, useQueryClient, type QueryClient } from '@tanstack/react-query';
import { api } from './api.ts';
import { dashboardQueryKey } from './dashboard.ts';
import { devicesQueryKey, invalidateDevices, type Device } from './devices.ts';
import { MAX_PAGE, collectPages } from './pagination.ts';
import type { SiteRole } from './permissions.ts';
import { sessionQueryKey } from './session.ts';
import { usageQueryKey } from './usage.ts';

export type Site = Schema<'Site'>;
export type SiteRoleGrant = Schema<'SiteRoleGrant'>;

/** Наибольшая длина имени и описания площадки (сервер: 422 /name, /description). */
export const SITE_NAME_MAX = 100;
export const SITE_DESCRIPTION_MAX = 500;

export function sitesQueryKey(orgId: string) {
  return ['sites', orgId] as const;
}

/**
 * Площадки в области действия пользователя — все страницы (площадок не
 * больше предела тарифа): перечень, подписи устройств и выбор площадки.
 */
export function useSites(orgId: string) {
  return useQuery({
    queryKey: sitesQueryKey(orgId),
    queryFn: () =>
      collectPages((cursor) =>
        unwrap(api.GET('/organizations/{orgId}/sites', { params: { path: { orgId }, query: { limit: MAX_PAGE, cursor } } })),
      ),
  });
}

/** Подписи площадок по идентификатору. */
export function siteNames(sites: readonly Site[] | undefined): ReadonlyMap<string, string> {
  return new Map(sites?.map((site) => [site.siteId, site.name]));
}

/**
 * Подпись площадки ресурса: null — «Не закреплено»; площадка вне перечня
 * (перечень ещё грузится или площадка удалена между запросами) — «…».
 */
export function siteLabel(siteId: string | null | undefined, names: ReadonlyMap<string, string>): string {
  if (siteId == null) return 'Не закреплено';
  return names.get(siteId) ?? '…';
}

/**
 * Площадки изменились (создана, переименована, удалена): перечень,
 * использование пределов и сессия (siteGrants несёт имена площадок, а
 * при удалении роли на площадке отзываются) перечитываются в фоне.
 */
function invalidateSites(queryClient: QueryClient, orgId: string): void {
  for (const queryKey of [sitesQueryKey(orgId), usageQueryKey(orgId), sessionQueryKey]) {
    void queryClient.invalidateQueries({ queryKey });
  }
}

export interface SiteInput {
  name: string;
  description?: string;
}

/** Создание площадки (createSite): 409 — имя занято, 429 — предел площадок тарифа. */
export function useCreateSite(orgId: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (input: SiteInput) =>
      unwrap(api.POST('/organizations/{orgId}/sites', { params: { path: { orgId } }, body: input })),
    onSuccess: () => {
      invalidateSites(queryClient, orgId);
    },
  });
}

/** Площадка и её версия (ETag) — для If-Match переименования. */
export interface VersionedSite {
  site: Site;
  etag: string;
}

// Ответ с данными и версией. ETag браузер отдаёт и без
// Access-Control-Expose-Headers: запрос идёт на тот же источник (BFF).
async function versioned<R extends { data?: Site; error?: unknown; response: Response }>(
  request: Promise<R>,
): Promise<VersionedSite> {
  const result = await request;
  const site = (await unwrap(Promise.resolve(result))) as Site;
  return { site, etag: result.response.headers.get('ETag') ?? '' };
}

export function siteQueryKey(orgId: string, siteId: string) {
  return ['site', orgId, siteId] as const;
}

/**
 * Карточка площадки с ETag (getSite) — источник If-Match переименования.
 * Как карточка правила (R0.9.5): версия, полученная при открытии формы,
 * не подменяется фоновым обновлением, а после закрытия окна карточка
 * удаляется из кэша (gcTime: 0) — следующее открытие читает её заново.
 */
export function useSite(orgId: string, siteId: string) {
  return useQuery({
    queryKey: siteQueryKey(orgId, siteId),
    queryFn: () => versioned(api.GET('/organizations/{orgId}/sites/{siteId}', { params: { path: { orgId, siteId } } })),
    staleTime: Infinity,
    gcTime: 0,
    refetchOnWindowFocus: false,
  });
}

export interface RenameInput {
  siteId: string;
  etag: string;
  body: SiteInput;
}

/** Переименование (updateSite) с If-Match: 412 — площадку изменили, 409 — имя занято. */
export function useRenameSite(orgId: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ siteId, etag, body }: RenameInput) =>
      versioned(
        api.PATCH('/organizations/{orgId}/sites/{siteId}', {
          params: { path: { orgId, siteId }, header: { 'If-Match': etag } },
          body,
        }),
      ),
    onSuccess: () => {
      invalidateSites(queryClient, orgId);
    },
  });
}

/**
 * Удаление площадки (deleteSite). Выданные на неё роли сервер отзывает
 * сам; при 409 site-not-empty перечень тоже перечитывается — число
 * устройств площадки могло измениться.
 */
export function useDeleteSite(orgId: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (siteId: string) =>
      unwrap(api.DELETE('/organizations/{orgId}/sites/{siteId}', { params: { path: { orgId, siteId } } })),
    onSettled: () => {
      invalidateSites(queryClient, orgId);
    },
  });
}

/** Удерживающие площадку ресурсы, разложенные по видам (ответ 409 site-not-empty). */
export interface Blocking {
  deviceIds: string[];
  ruleIds: string[];
}

export function splitBlocking(refs: readonly BlockingReference[]): Blocking {
  const out: Blocking = { deviceIds: [], ruleIds: [] };
  for (const ref of refs) {
    if (ref.resourceId === undefined) continue;
    if (ref.resourceType === 'device') out.deviceIds.push(ref.resourceId);
    if (ref.resourceType === 'rule') out.ruleIds.push(ref.resourceId);
  }
  return out;
}

const PRECONDITION_FAILED = 'https://api.alveola.ru/problems/precondition-failed';

/** Ответ 412 на переименование: площадку изменили после открытия формы. */
export function isStaleSite(error: unknown): boolean {
  return error instanceof ApiError && error.is(PRECONDITION_FAILED);
}

// --- Закрепление устройства ------------------------------------------------

export interface PlaceInput {
  deviceId: string;
  /** Целевая площадка; null — открепить (устройство станет нераспределённым). */
  siteId: string | null;
}

/**
 * Закрепление за площадкой (assignDeviceToSite, PUT) или открепление
 * (detachDeviceFromSite, DELETE) — FR-54. Площадка тела, которой нет или
 * на которую у пользователя нет site.administer, — 422 /siteId.
 * Устаревают представления устройств и число устройств площадок.
 */
export function usePlaceDevice(orgId: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ deviceId, siteId }: PlaceInput): Promise<Device> =>
      siteId === null
        ? unwrap(api.DELETE('/organizations/{orgId}/devices/{deviceId}/site', { params: { path: { orgId, deviceId } } }))
        : unwrap(
            api.PUT('/organizations/{orgId}/devices/{deviceId}/site', {
              params: { path: { orgId, deviceId } },
              body: { siteId },
            }),
          ),
    onSuccess: () => {
      invalidateDevices(queryClient, orgId);
      void queryClient.invalidateQueries({ queryKey: sitesQueryKey(orgId) });
    },
  });
}

// --- Роли на площадке ------------------------------------------------------

export function siteRolesQueryKey(orgId: string, siteId: string) {
  return ['siteRoles', orgId, siteId] as const;
}

/**
 * Роли, выданные на площадку (listSiteRoles, site.administer) — все
 * страницы. Запрос только при праве (enabled): прочим сервер ответил бы
 * 403, и раздел им не показывается.
 */
export function useSiteRoles(orgId: string, siteId: string, enabled: boolean) {
  return useQuery({
    queryKey: siteRolesQueryKey(orgId, siteId),
    queryFn: () =>
      collectPages((cursor) =>
        unwrap(
          api.GET('/organizations/{orgId}/sites/{siteId}/members', {
            params: { path: { orgId, siteId }, query: { limit: MAX_PAGE, cursor } },
          }),
        ),
      ),
    enabled,
  });
}

export interface SiteRoleChange {
  userId: string;
  role: SiteRole;
}

/**
 * Роли площадки изменились: перечень ролей перечитывается; если изменили
 * свою роль — ещё и сессия (siteGrants в ней определяет кнопки), и
 * представления, область которых могла сузиться или расшириться.
 */
function invalidateSiteRoles(queryClient: QueryClient, orgId: string, siteId: string, self: boolean): void {
  void queryClient.invalidateQueries({ queryKey: siteRolesQueryKey(orgId, siteId) });
  if (!self) return;
  for (const queryKey of [sessionQueryKey, sitesQueryKey(orgId), devicesQueryKey(orgId), dashboardQueryKey(orgId)]) {
    void queryClient.invalidateQueries({ queryKey });
  }
}

/** Выдача или замена роли на площадке (grantSiteRole, PUT). */
export function useGrantSiteRole(orgId: string, siteId: string, selfId: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ userId, role }: SiteRoleChange) =>
      unwrap(
        api.PUT('/organizations/{orgId}/sites/{siteId}/members/{userId}', {
          params: { path: { orgId, siteId, userId } },
          body: { role },
        }),
      ),
    onSettled: (_grant, _error, { userId }) => {
      invalidateSiteRoles(queryClient, orgId, siteId, userId === selfId);
    },
  });
}

/** Отзыв роли на площадке (revokeSiteRole). */
export function useRevokeSiteRole(orgId: string, siteId: string, selfId: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (userId: string) =>
      unwrap(
        api.DELETE('/organizations/{orgId}/sites/{siteId}/members/{userId}', {
          params: { path: { orgId, siteId, userId } },
        }),
      ),
    onSettled: (_result, _error, userId) => {
      invalidateSiteRoles(queryClient, orgId, siteId, userId === selfId);
    },
  });
}

/**
 * Пояснение отказа выдачи и отзыва: 404 — участника или площадки уже нет
 * (исключён, площадка удалена), 403 — роли на площадках выдают владелец и
 * администраторы организации.
 */
export function siteRoleError(error: unknown): string | undefined {
  if (!(error instanceof ApiError)) return undefined;
  if (error.status === 404) return 'Участника или площадки уже нет. Перечень обновлён.';
  if (error.status === 403) return 'Недостаточно прав: роли на площадках выдают владелец и администраторы организации.';
  return undefined;
}
