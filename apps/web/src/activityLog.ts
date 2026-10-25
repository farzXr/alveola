// Журнал действий в организации (US-705, FR-35a; R2.7.1): кто из
// участников или какая автоматика что сделали, над каким объектом и
// когда.
//
// Правила контракта и сервера, на которые опирается экран:
//   - журнал видит только владелец (organization.manage_billing, SA/10);
//     прочим сервер отвечает 403, и раздел им не показывается;
//   - журнал — на тарифах Pro и Enterprise; на прочих — 403
//     plan-feature-unavailable с пояснением (экран показывает его вместо
//     таблицы);
//   - новые первыми, постранично по nextCursor; отбор — вид действия
//     (action) и пользователь-субъект (actorUserId);
//   - действий сотрудников платформы в журнале нет (они — в журнале
//     операторов);
//   - actorDisplayName = null у пользователя — участник исключён из
//     организации (имя затёрто): «Бывший участник».
import { ApiError, unwrap, type Schema } from '@alveola/api-client';
import { keepPreviousData, useInfiniteQuery } from '@tanstack/react-query';
import { api } from './api.ts';
import { nextPageParam } from './pagination.ts';

export type ActivityEntry = Schema<'ActivityLogEntry'>;
export type ActivityAction = Schema<'ActivityAction'>;
export type ActivityTarget = ActivityEntry['targetType'];

/** Вид действия по-русски (перечень ActivityAction контракта). */
export const ACTIVITY_ACTIONS: Record<ActivityAction, string> = {
  'role.granted': 'Назначена роль в организации',
  'role.revoked': 'Снята роль в организации',
  'site_role.granted': 'Назначена роль на площадке',
  'site_role.revoked': 'Снята роль на площадке',
  'member.invited': 'Приглашён участник',
  'member.removed': 'Участник исключён',
  'device.bound': 'Привязано устройство',
  'device.unbound': 'Отвязано устройство',
  'device_site.changed': 'Изменена площадка устройства',
  'rule.created': 'Создано правило',
  'rule.updated': 'Изменено правило',
  'rule.deleted': 'Удалено правило',
  'alert.acknowledged': 'Тревога подтверждена',
  'alert.resolved': 'Тревога закрыта',
  'plan.changed': 'Изменён тариф',
  'data_export.requested': 'Заказана выгрузка данных',
  'data_deletion.requested': 'Заказано удаление данных',
  'retention.cleanup': 'Очистка по сроку хранения',
  'device_certificate.revoked': 'Отозван сертификат устройства',
};

/**
 * Виды действий в отборе: зарезервированные контрактом (смена тарифа,
 * заявка на удаление, очистка по сроку) сервер не записывает — в отборе
 * их нет.
 */
export const FILTER_ACTIONS: readonly ActivityAction[] = (Object.keys(ACTIVITY_ACTIONS) as ActivityAction[]).filter(
  (action) => !['plan.changed', 'data_deletion.requested', 'retention.cleanup'].includes(action),
);

/** Тип объекта действия по-русски. */
export const ACTIVITY_TARGETS: Record<ActivityTarget, string> = {
  site: 'Площадка',
  device: 'Устройство',
  rule: 'Правило',
  alert: 'Тревога',
  member: 'Участник',
  invitation: 'Приглашение',
  data_request: 'Заявка на данные',
  subscription: 'Подписка',
  channel: 'Канал оповещений',
};

/** Процессы автоматики по-русски (actorId при actorType system). */
const SYSTEM_ACTORS: Record<string, string> = {
  monitoring: 'Мониторинг',
};

/** Основания закрытия тревоги и отзыва сертификата (reasonCode). */
const REASONS: Record<string, string> = {
  RECOVERY_CONFIRMED: 'показания восстановились',
  MANUAL: 'закрыта вручную',
  DEVICE_ONLINE: 'связь восстановилась',
  DEVICE_UNBOUND: 'устройство отвязано',
  RULE_DELETED: 'правило удалено',
  COMPROMISED: 'компрометация',
  LOST: 'утеря',
  DECOMMISSIONED: 'вывод из эксплуатации',
};

export interface Actor {
  name: string;
  /** Пояснение: автоматика или исключённый участник. */
  note?: string;
}

/** Субъект записи: участник по имени, исключённый — «Бывший участник», автоматика — по процессу. */
export function actorOf(entry: ActivityEntry, selfId?: string): Actor {
  if (entry.actorType === 'system') {
    const id = entry.actorId ?? '';
    return { name: SYSTEM_ACTORS[id] ?? id, note: 'автоматика' };
  }
  if (entry.actorId != null && entry.actorId === selfId) return { name: 'Вы' };
  if (entry.actorDisplayName != null) return { name: entry.actorDisplayName };
  return { name: 'Бывший участник', note: 'исключён из организации' };
}

/** Основание по-русски; неизвестный код — как есть. */
export function reasonLabel(code: string | null | undefined): string | undefined {
  if (code == null) return undefined;
  return REASONS[code] ?? code;
}

/** Ответ «журнал не входит в тариф» (403 plan-feature-unavailable). */
export function isPlanUnavailable(error: unknown): boolean {
  return error instanceof ApiError && error.is('https://api.alveola.ru/problems/plan-feature-unavailable');
}

/** Записей на страницу (контракт, limit по умолчанию — 50). */
export const ACTIVITY_PAGE = 50;

/** Отбор журнала: пустая строка — без отбора. */
export interface ActivityFilters {
  action: ActivityAction | '';
  actorUserId: string;
}

export function activityLogQueryKey(orgId: string, filters?: ActivityFilters) {
  return filters === undefined ? (['activityLog', orgId] as const) : (['activityLog', orgId, filters] as const);
}

/** Журнал по страницам (отказы 4xx, в том числе по тарифу, клиент запросов не повторяет). */
export function useActivityLog(orgId: string, filters: ActivityFilters) {
  return useInfiniteQuery({
    queryKey: activityLogQueryKey(orgId, filters),
    queryFn: ({ pageParam }) =>
      unwrap(
        api.GET('/organizations/{orgId}/audit-log', {
          params: {
            path: { orgId },
            query: {
              action: filters.action === '' ? undefined : filters.action,
              actorUserId: filters.actorUserId === '' ? undefined : filters.actorUserId,
              limit: ACTIVITY_PAGE,
              cursor: pageParam,
            },
          },
        }),
      ),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: nextPageParam,
    placeholderData: keepPreviousData,
  });
}
