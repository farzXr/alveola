// Подписка организации — только чтение (FR-39, FR-42; раздел для
// владельца).
//
// getSubscription требует organization.manage_billing — это только
// владелец (FR-9); остальным сервер отвечает 403, поэтому запрос и раздел
// — только при праве viewSubscription. До подключения оплаты (R3)
// подписка — представление организации: id — идентификатор организации,
// provider и billedDeviceCount отсутствуют, status — trial либо
// pendingPayment; periodStart и periodEnd — null, пока пробный период не
// начат (адрес владельца не подтверждён, FR-5). Смена тарифа и оформление
// подписки у владельца до R3 отвечают 404 — кнопок изменения нет.
import { unwrap, type Schema } from '@alveola/api-client';
import { useQuery } from '@tanstack/react-query';
import { api } from './api.ts';

export type Subscription = Schema<'Subscription'>;
export type SubscriptionStatus = Subscription['status'];

export const SUBSCRIPTION_STATUSES: Record<SubscriptionStatus, { label: string; color: string; hint: string }> = {
  trial: { label: 'Пробный период', color: 'blue', hint: 'Подписка не оформлена: действуют пределы пробного тарифа.' },
  pendingPayment: {
    label: 'Ожидает оплаты',
    color: 'yellow',
    hint: 'Пробный период истёк либо подписка оформлена, а платёж ещё не поступил.',
  },
  active: { label: 'Активна', color: 'green', hint: 'Подписка оплачена.' },
  pastDue: { label: 'Просрочена оплата', color: 'orange', hint: 'Очередной платёж не прошёл.' },
  cancelled: { label: 'Отменена', color: 'gray', hint: 'Подписка отменена.' },
};

export function subscriptionQueryKey(orgId: string) {
  return ['subscription', orgId] as const;
}

/** Подписка; запрос только при праве (enabled), иначе 403. */
export function useSubscription(orgId: string, enabled: boolean) {
  return useQuery({
    queryKey: subscriptionQueryKey(orgId),
    queryFn: () => unwrap(api.GET('/organizations/{orgId}/subscription', { params: { path: { orgId } } })),
    enabled,
  });
}
