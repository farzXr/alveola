// Предпочтения оповещений пользователя (FR-28, FR-30, FR-30a; US-604):
// включённые каналы, окно «Не беспокоить» в местном времени с часовым
// поясом и канал критических оповещений в окне тишины.
//
// Правила контракта и сервера (R1.6.4), на которые опирается экран:
//   - getNotificationPreferences — свои настройки (self) с версией в
//     заголовке ETag; не настраивал — почта и push, окна нет, критические
//     — почтой;
//   - updateNotificationPreferences — полная замена с If-Match: без него —
//     428, устаревшая версия — 412 (перечитать и показать, что
//     изменилось), канал без подтверждённого контакта — 400 (detail
//     сервера), неизвестный пояс и окно нулевой длины — 422;
//   - критические оповещения окно тишины не подавляет никогда (FR-30a):
//     выбирается канал, а не «доставлять или нет».
import { unwrap, type Schema } from '@alveola/api-client';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api } from './api.ts';

export type Preferences = Schema<'NotificationPreferences'>;
export type PreferenceChannel = Preferences['channels'][number];

/** Настройки и их версия (ETag) — для If-Match изменения. */
export interface VersionedPreferences {
  preferences: Preferences;
  etag: string;
}

// Ответ с данными и версией. ETag браузер отдаёт и без
// Access-Control-Expose-Headers: запрос идёт на тот же источник (BFF).
async function versioned<R extends { data?: Preferences; error?: unknown; response: Response }>(
  request: Promise<R>,
): Promise<VersionedPreferences> {
  const result = await request;
  const preferences = (await unwrap(Promise.resolve(result))) as Preferences;
  return { preferences, etag: result.response.headers.get('ETag') ?? '' };
}

export function preferencesQueryKey(orgId: string) {
  return ['preferences', orgId] as const;
}

/**
 * Свои настройки с версией. Как карточка правила (R0.9.5): версия,
 * полученная при открытии формы, не подменяется фоновым обновлением.
 */
export function usePreferences(orgId: string) {
  return useQuery({
    queryKey: preferencesQueryKey(orgId),
    queryFn: () => versioned(api.GET('/organizations/{orgId}/notifications/preferences', { params: { path: { orgId } } })),
    staleTime: Infinity,
    refetchOnWindowFocus: false,
  });
}

export interface SaveInput {
  etag: string;
  body: Preferences;
}

/** Сохранение (полная замена) с If-Match; ответ — новая версия в кэше. */
export function useSavePreferences(orgId: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ etag, body }: SaveInput) =>
      versioned(
        api.PUT('/organizations/{orgId}/notifications/preferences', {
          params: { path: { orgId }, header: { 'If-Match': etag } },
          body,
        }),
      ),
    onSuccess: (saved) => {
      queryClient.setQueryData(preferencesQueryKey(orgId), saved);
    },
  });
}

/** Подписи каналов предпочтений. */
export const PREFERENCE_CHANNELS: Record<PreferenceChannel, string> = {
  email: 'Эл. почта',
  push: 'Push в браузере',
  sms: 'SMS',
};

/** Каналы, которые можно выбрать на R1: SMS появится с тарифами R3. */
export const SELECTABLE_CHANNELS: PreferenceChannel[] = ['email', 'push'];

/**
 * Часовые пояса для выбора: пояса России и UTC; пояс браузера — первым,
 * если его нет в перечне (Intl отдаёт идентификатор IANA).
 */
export function timezones(browser = Intl.DateTimeFormat().resolvedOptions().timeZone): string[] {
  const base = [
    'Europe/Kaliningrad',
    'Europe/Moscow',
    'Europe/Samara',
    'Asia/Yekaterinburg',
    'Asia/Omsk',
    'Asia/Novosibirsk',
    'Asia/Krasnoyarsk',
    'Asia/Irkutsk',
    'Asia/Yakutsk',
    'Asia/Vladivostok',
    'Asia/Magadan',
    'Asia/Kamchatka',
    'UTC',
  ];
  return base.includes(browser) ? base : [browser, ...base];
}
