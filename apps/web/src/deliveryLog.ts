// Журнал доставки оповещений (US-608, FR-31): адресат, канал, время,
// результат и — при подавлении — его причина.
//
// Правила контракта и сервера (R0.8.5), на которые опирается экран:
//   - новые первыми, постранично по nextCursor; фильтры — тревога
//     (alertId) и площадка тревоги (siteIds, R1.3.7); носителю роли
//     площадки сервер сужает журнал до его площадок сам;
//   - адрес — только по маске; адресат — userId, имя берётся из перечня
//     участников (listMembers, organization.view); userId = null —
//     адресат задан адресом и пользователем не является (приглашённый,
//     FR-7); пользователю только с ролями на площадках перечень участников
//     недоступен (404) — адресаты называются без имён, свой — «Вы»;
//   - alertId = null — системное уведомление (приглашение);
//   - suppressionReason alertAcknowledged / alertResolved — доставка
//     отменена до отправки: тревогу подтвердили или закрыли (US-602).
import { unwrap, type Schema } from '@alveola/api-client';
import { keepPreviousData, useInfiniteQuery } from '@tanstack/react-query';
import { api } from './api.ts';
import { memberName, type Member } from './members.ts';
import { nextPageParam } from './pagination.ts';

export type Delivery = Schema<'NotificationDelivery'>;
export type DeliveryStatus = Delivery['status'];
export type SuppressionReason = NonNullable<Delivery['suppressionReason']>;

export const DELIVERY_STATUSES: Record<DeliveryStatus, { label: string; color: string }> = {
  queued: { label: 'В очереди', color: 'gray' },
  sent: { label: 'Отправлено', color: 'blue' },
  delivered: { label: 'Доставлено', color: 'green' },
  failed: { label: 'Не доставлено', color: 'red' },
  suppressed: { label: 'Не отправлено', color: 'yellow' },
};

/** Причина подавления — почему оповещение не отправлялось (схема NotificationDelivery). */
export const SUPPRESSION_REASONS: Record<SuppressionReason, string> = {
  dndWindow: 'режим тишины получателя',
  channelNotVerified: 'канал не подтверждён',
  channelRevoked: 'канал отозван',
  planDoesNotIncludeChannel: 'канал не входит в тариф',
  quotaExceeded: 'исчерпан предел сообщений тарифа',
  // Получатель потерял доступ к устройству тревоги до отправки (FR-58,
  // контракт 1.3.26).
  outOfScope: 'получатель вне области действия',
  alertAcknowledged: 'тревога подтверждена до отправки',
  alertResolved: 'тревога закрыта до отправки',
};

/** Записей журнала на страницу (контракт, limit по умолчанию — 50). */
export const DELIVERY_PAGE = 50;

/** Период автообновления — как у журнала тревог (R0.9.5). */
export const DELIVERY_REFRESH_MS = 30_000;

/** Причина результата: подавление — по перечню, отказ — текст сервера. */
export function deliveryReason(delivery: Delivery): string | undefined {
  if (delivery.suppressionReason != null) return SUPPRESSION_REASONS[delivery.suppressionReason];
  if (delivery.status === 'failed' && delivery.failureReason != null) return delivery.failureReason;
  return undefined;
}

/** Время доставки: доставлено, иначе отправлено; null — ещё не отправлялось. */
export function deliveryTime(delivery: Delivery): string | null {
  return delivery.deliveredAt ?? delivery.sentAt ?? null;
}

export interface Recipient {
  name: string;
  /** Пояснение: адресат не участник (приглашённый) или исключён. */
  note?: string;
}

/**
 * Адресат записи. Участника исключили — его нет в перечне (listMembers
 * отдаёт активных): «Бывший участник», адрес остаётся по маске. members =
 * null — перечень участников пользователю недоступен (роль только на
 * площадках): имя известно лишь своё.
 */
export function recipientOf(
  delivery: Delivery,
  members: ReadonlyMap<string, Member> | undefined | null,
  selfId?: string,
): Recipient {
  // Адрес по маске — в колонке канала; здесь — кто это.
  if (delivery.userId == null) return { name: 'Приглашённый', note: 'ещё не участник организации' };
  if (members === null) {
    return delivery.userId === selfId ? { name: 'Вы' } : { name: 'Участник организации' };
  }
  const member = members?.get(delivery.userId);
  if (member) return { name: memberName(member) };
  // Пока перечень участников грузится, исключённым никто не называется.
  return members === undefined ? { name: '…' } : { name: 'Бывший участник', note: 'исключён из организации' };
}

/** Отбор журнала: пустая строка — без отбора. */
export interface DeliveryFilters {
  alertId: string;
  siteId: string;
}

export function deliveryLogQueryKey(orgId: string, filters?: DeliveryFilters) {
  return filters === undefined ? (['deliveryLog', orgId] as const) : (['deliveryLog', orgId, filters] as const);
}

/**
 * Журнал по страницам. Пустой alertId — все тревоги и системные
 * уведомления; пустой siteId — все площадки области действия. Площадка в
 * отборе одна: siteIds из одного элемента одинаков в обеих формах
 * сериализации массива (как у журнала тревог, alerts.ts).
 */
export function useDeliveryLog(orgId: string, filters: DeliveryFilters) {
  return useInfiniteQuery({
    queryKey: deliveryLogQueryKey(orgId, filters),
    queryFn: ({ pageParam }) =>
      unwrap(
        api.GET('/organizations/{orgId}/notifications/log', {
          params: {
            path: { orgId },
            query: {
              alertId: filters.alertId === '' ? undefined : filters.alertId,
              siteIds: filters.siteId === '' ? undefined : [filters.siteId],
              limit: DELIVERY_PAGE,
              cursor: pageParam,
            },
          },
        }),
      ),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: nextPageParam,
    placeholderData: keepPreviousData,
    refetchInterval: DELIVERY_REFRESH_MS,
  });
}
