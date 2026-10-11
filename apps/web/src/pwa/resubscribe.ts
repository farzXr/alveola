// Перерегистрация push-подписки, сменённой браузером (R1.6.6; US-903,
// FR-27a; перенесено из R0.9.7).
//
// Браузер может сменить подписку Web Push сам (истёк срок, служба push
// обновила ключи): прежняя перестаёт доставляться, и канал молча теряет
// оповещения. Воркер узнаёт о смене (pushsubscriptionchange), но
// перерегистрировать канал не может: createContactChannel требует сессии
// и CSRF-токена, которых у него нет. Поэтому воркер оформляет новую
// подписку и оставляет отметку (sw/logic.ts, PUSH_STATE_CACHE), а
// страница — открытая сейчас (сообщение воркера) или при следующем
// открытии — по отметке регистрирует новую подписку своей сессией.
// Прежний канал сервер отзывает сам, когда служба push ответит на него
// 404/410 (R0.8.6, RevokeGone).
//
// Перерегистрация — только при отметке: без неё подписка браузера без
// канала означает, что пользователь удалил канал сам, и восстанавливать
// его нельзя. Согласие с предупреждением о трансграничной передаче
// (NFR-COMPL-3) повторно не спрашивается, только если версия
// предупреждения не изменилась с момента, когда пользователь включал push
// в этом браузере; иначе отметка снимается, и push включают заново на
// экране «Мои оповещения».
import { unwrap } from '@alveola/api-client';
import { useQueryClient } from '@tanstack/react-query';
import { useCallback, useEffect } from 'react';
import { api } from '../api.ts';
import { channelsQueryKey, type ContactChannel } from '../channels.ts';
import { collectPages, MAX_PAGE } from '../pagination.ts';
import { PUSH_CHANGE_PATH, PUSH_STATE_CACHE } from '../sw/logic.ts';
import { browserChannel, browserPushQueryKey, forgetConsent, readConsent, rememberConsent, urlBase64ToUint8Array } from './push.ts';

/** Отметка воркера о смене подписки: есть ли она. */
export async function hasPendingChange(): Promise<boolean> {
  if (typeof caches === 'undefined') return false;
  const cache = await caches.open(PUSH_STATE_CACHE);
  return (await cache.match(PUSH_CHANGE_PATH)) !== undefined;
}

/** Снять отметку воркера. */
export async function clearPendingChange(): Promise<void> {
  if (typeof caches === 'undefined') return;
  const cache = await caches.open(PUSH_STATE_CACHE);
  await cache.delete(PUSH_CHANGE_PATH);
}

/** Окружение перерегистрации: браузер и API (подменяется в тестах). */
export interface ResubscribeDeps {
  hasPendingChange: () => Promise<boolean>;
  clearPendingChange: () => Promise<void>;
  consent: () => string | null;
  rememberConsent: (version: string) => void;
  forgetConsent: () => void;
  permission: () => NotificationPermission;
  registration: () => Promise<ServiceWorkerRegistration | undefined>;
  pushConfig: (orgId: string) => Promise<{ vapidPublicKey: string; version: string } | null>;
  channels: (orgId: string) => Promise<ContactChannel[]>;
  createChannel: (orgId: string, subscription: PushSubscription, consentVersion: string) => Promise<unknown>;
}

/** Итог проверки: что сделано (для журнала и тестов). */
export type ResubscribeResult = 'no-change' | 'consent-required' | 'not-permitted' | 'registered' | 'already-registered';

/**
 * Проверка и перерегистрация (шаги):
 *   1. отметки воркера нет — ничего не делать;
 *   2. push в этом браузере не включали либо сменилась версия
 *      предупреждения, либо уведомления больше не разрешены — снять
 *      отметку: включать заново пользователь будет сам;
 *   3. подписка браузера — та, что оформил воркер, либо новая с ключом
 *      сервера (getPushConfig);
 *   4. канал с маской этой подписки уже есть — снять отметку;
 *   5. иначе — createContactChannel с прежней версией согласия: сервер
 *      отправит код подтверждения на новую подписку, и страница
 *      подтвердит её обычным путём (messages.ts); снять отметку.
 * Отказ API или службы push — исключение, отметка остаётся: следующее
 * открытие страницы повторит.
 */
export async function resubscribeIfChanged(orgId: string, deps: ResubscribeDeps): Promise<ResubscribeResult> {
  if (!(await deps.hasPendingChange())) {
    await recallConsent(orgId, deps);
    return 'no-change';
  }
  const consent = deps.consent();
  const config = consent === null ? null : await deps.pushConfig(orgId);
  if (consent === null || config === null || config.version !== consent) {
    deps.forgetConsent();
    await deps.clearPendingChange();
    return 'consent-required';
  }
  const registration = await deps.registration();
  if (deps.permission() !== 'granted' || registration === undefined) {
    await deps.clearPendingChange();
    return 'not-permitted';
  }
  const subscription =
    (await registration.pushManager.getSubscription()) ??
    (await registration.pushManager.subscribe({
      userVisibleOnly: true,
      applicationServerKey: urlBase64ToUint8Array(config.vapidPublicKey),
    }));
  if (browserChannel(await deps.channels(orgId), subscription) !== undefined) {
    await deps.clearPendingChange();
    return 'already-registered';
  }
  await deps.createChannel(orgId, subscription, consent);
  await deps.clearPendingChange();
  return 'registered';
}

/**
 * Версия согласия браузера, включившего push до R1.6.6: отметки в
 * localStorage у него нет, но его подписка — подтверждённый канал с
 * версией согласия. Запоминается при первом открытии после выпуска, чтобы
 * следующая смена подписки браузером тоже перерегистрировалась.
 */
async function recallConsent(orgId: string, deps: ResubscribeDeps): Promise<void> {
  if (deps.consent() !== null || deps.permission() !== 'granted') return;
  const registration = await deps.registration();
  const subscription = registration ? await registration.pushManager.getSubscription() : null;
  if (subscription === null) return;
  const channel = browserChannel(await deps.channels(orgId), subscription);
  if (channel?.verificationStatus === 'verified' && channel.consentVersion != null) {
    deps.rememberConsent(channel.consentVersion);
  }
}

/** Окружение браузера и API приложения. */
export const browserDeps: ResubscribeDeps = {
  hasPendingChange,
  clearPendingChange,
  consent: readConsent,
  rememberConsent,
  forgetConsent,
  permission: () => Notification.permission,
  registration: () => navigator.serviceWorker.getRegistration('/'),
  pushConfig: async (orgId) => {
    const config = await unwrap(
      api.GET('/organizations/{orgId}/notifications/push-config', { params: { path: { orgId } } }),
    );
    return config.webPush == null
      ? null
      : { vapidPublicKey: config.webPush.vapidPublicKey, version: config.crossBorderNotice.version };
  },
  channels: (orgId) =>
    collectPages((cursor) =>
      unwrap(
        api.GET('/organizations/{orgId}/notifications/channels', {
          params: { path: { orgId }, query: { limit: MAX_PAGE, cursor } },
        }),
      ),
    ),
  createChannel: (orgId, subscription, consentVersion) =>
    unwrap(
      api.POST('/organizations/{orgId}/notifications/channels', {
        params: { path: { orgId } },
        body: { channel: 'push', pushProvider: 'webpush', address: JSON.stringify(subscription), consentVersion },
      }),
    ),
};

/**
 * Проверка при открытии приложения и по сообщению воркера
 * (push_subscription_changed); возвращает функцию повторной проверки.
 * Без сервис-воркеров (dev-сервер, jsdom) — ничего не делает.
 */
export function usePushResubscription(orgId: string, deps: ResubscribeDeps = browserDeps): () => void {
  const queryClient = useQueryClient();
  const check = useCallback(() => {
    if (typeof navigator === 'undefined' || !('serviceWorker' in navigator)) return;
    resubscribeIfChanged(orgId, deps)
      .then((result) => {
        if (result === 'registered') {
          void queryClient.invalidateQueries({ queryKey: browserPushQueryKey });
          void queryClient.invalidateQueries({ queryKey: channelsQueryKey(orgId) });
        }
      })
      .catch(() => {
        // Отметка осталась: повторит следующее открытие страницы.
      });
  }, [orgId, deps, queryClient]);
  useEffect(check, [check]);
  return check;
}
