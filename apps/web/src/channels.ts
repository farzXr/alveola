// Контактные каналы пользователя (FR-28a; US-611): куда приходят его
// оповещения о тревогах.
//
// Все операции — x-required-permission self: свои каналы настраивает
// любой участник, чужие неотличимы от несуществующих (404). Адрес — только
// по маске: полное значение API не возвращает ни при каких условиях.
// Адрес учётной записи (email) — гарантированный канал оповещений
// (решение Р-6, BR-12): удалить его нельзя (409), поэтому кнопки удаления
// у него нет. Каналы push добавляет подписка браузера (R0.9.7).
import { ApiError, unwrap, type Schema } from '@alveola/api-client';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api } from './api.ts';
import { MAX_PAGE, collectPages } from './pagination.ts';

export type ContactChannel = Schema<'ContactChannel'>;
export type ChannelKind = ContactChannel['channel'];
export type VerificationStatus = ContactChannel['verificationStatus'];

/** Каналы доставки (общие для каналов и журнала доставки). */
export const CHANNELS: Record<ChannelKind, string> = {
  email: 'Эл. почта',
  push: 'Push',
  sms: 'SMS',
};

export const VERIFICATION_STATUSES: Record<VerificationStatus, { label: string; color: string }> = {
  pending: { label: 'Ожидает подтверждения', color: 'yellow' },
  verified: { label: 'Подтверждён', color: 'green' },
  revoked: { label: 'Отозван', color: 'gray' },
};

/** Подпись канала: адрес учётной записи, push в браузере, провайдер push. */
export function channelTitle(channel: ContactChannel): string {
  if (channel.channel === 'email') return 'Эл. почта учётной записи';
  if (channel.channel === 'push') {
    return channel.pushProvider === 'webpush' || channel.pushProvider == null
      ? 'Push в браузере'
      : `Push (${channel.pushProvider})`;
  }
  return CHANNELS[channel.channel];
}

/**
 * Удалить можно любой канал, кроме адреса учётной записи (409, BR-12).
 * Последний подтверждённый канал доставки критических оповещений сервер
 * тоже не удаляет (409, FR-28b): правило зависит от всех каналов
 * пользователя, поэтому решает сервер, а экран показывает его detail.
 */
export function canRemoveChannel(channel: ContactChannel): boolean {
  return channel.channel !== 'email';
}

export function channelsQueryKey(orgId: string) {
  return ['channels', orgId] as const;
}

/** Свои каналы — все страницы. */
export function useContactChannels(orgId: string) {
  return useQuery({
    queryKey: channelsQueryKey(orgId),
    queryFn: () =>
      collectPages((cursor) =>
        unwrap(
          api.GET('/organizations/{orgId}/notifications/channels', {
            params: { path: { orgId }, query: { limit: MAX_PAGE, cursor } },
          }),
        ),
      ),
  });
}

/** Удаление (отзыв) канала; перечень перечитывается и после отказа. */
export function useRemoveChannel(orgId: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (channelId: string) =>
      unwrap(
        api.DELETE('/organizations/{orgId}/notifications/channels/{channelId}', {
          params: { path: { orgId, channelId } },
        }),
      ),
    onSettled: () => {
      void queryClient.invalidateQueries({ queryKey: channelsQueryKey(orgId) });
    },
  });
}

/** Пояснение отказа удаления: 404 — канала уже нет; 409 объясняет detail сервера. */
export function removeChannelError(error: unknown): string | undefined {
  if (error instanceof ApiError && error.status === 404) return 'Канала уже нет. Перечень обновлён.';
  return undefined;
}
