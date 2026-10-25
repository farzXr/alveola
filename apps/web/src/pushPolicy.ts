// Настройка push организации (EN-R2.7c, R2.7.3; 08-threat-model…,
// раздел 5.7, мера 3): GET/PUT /organizations/{orgId}/notifications/push-policy —
// только владельцу (organization.manage_billing).
//
// Пока владелец не решил (decided = false), первая push-подписка в
// организации отклоняется сервером (409); включение принимается только с
// версией показанного владельцу предупреждения об обязанностях оператора
// (ownerNotice). Выключение отзывает push-каналы всех участников.
import { unwrap, type Schema } from '@alveola/api-client';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api } from './api.ts';
import { channelsQueryKey } from './channels.ts';
import { pushConfigQueryKey } from './pwa/push.ts';

export type PushPolicy = Schema<'PushPolicy'>;

export function pushPolicyQueryKey(orgId: string) {
  return ['push-policy', orgId] as const;
}

export function usePushPolicy(orgId: string) {
  return useQuery({
    queryKey: pushPolicyQueryKey(orgId),
    queryFn: () =>
      unwrap(api.GET('/organizations/{orgId}/notifications/push-policy', { params: { path: { orgId } } })),
  });
}

/**
 * Включение (с версией принятого предупреждения) или выключение. После
 * изменения перечитываются параметры push (organizationEnabled) и свои
 * каналы: выключение отзывает и push-каналы владельца.
 */
export function useSetPushPolicy(orgId: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (body: { enabled: boolean; ownerNoticeVersion?: string }) =>
      unwrap(api.PUT('/organizations/{orgId}/notifications/push-policy', { params: { path: { orgId } }, body })),
    onSuccess: async (policy) => {
      queryClient.setQueryData(pushPolicyQueryKey(orgId), policy);
      await queryClient.invalidateQueries({ queryKey: pushConfigQueryKey(orgId) });
      await queryClient.invalidateQueries({ queryKey: channelsQueryKey(orgId) });
    },
  });
}

/** Состояние настройки для подписи. */
export function pushPolicyState(p: PushPolicy): { label: string; color: string; text: string } {
  if (p.enabled && p.decided) {
    return { label: 'Включены', color: 'green', text: 'Участники могут подключать push-уведомления.' };
  }
  if (p.enabled) {
    return {
      label: 'Разрешены',
      color: 'yellow',
      text:
        'Участники подключили push-уведомления до появления этой настройки. Примите предупреждение и включите ' +
        'push явно либо выключите его.',
    };
  }
  if (p.decided) {
    return { label: 'Выключены', color: 'gray', text: 'Оповещения приходят участникам только по электронной почте.' };
  }
  return {
    label: 'Не включены',
    color: 'gray',
    text: 'Участники не могут подключить push-уведомления, пока вы их не включите.',
  };
}
