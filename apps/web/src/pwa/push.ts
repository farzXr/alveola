// Подписка браузера на Web Push (R0.9.7; US-903, FR-27a, NFR-COMPL-2,
// NFR-COMPL-3).
//
// Порядок включения:
//   1. getPushConfig: публичный ключ VAPID сервера (webPush = null — push
//      на сервере выключен, включать нечего) и предупреждение о
//      трансграничной передаче с версией;
//   2. предупреждение показывается до подписки; пользователь его
//      принимает (экран — PushSection);
//   3. разрешение на уведомления (Notification.requestPermission) и
//      подписка PushManager.subscribe с ключом VAPID;
//   4. createContactChannel: channel push, pushProvider webpush, адрес —
//      подписка (PushSubscription.toJSON()) строкой JSON, consentVersion —
//      версия принятого предупреждения;
//   5. сервер отправляет на подписку код, сервис-воркер передаёт его
//      странице, страница вызывает verifyContactChannel (messages.ts).
//
// Канал этого браузера среди своих каналов узнаётся по маске адреса:
// сервер показывает подписку как «узел службы push/…последние 4 символа
// пути» (push.Mask, R0.8.6), и клиент вычисляет ту же маску из своей
// подписки — хранить идентификатор канала в браузере не нужно.
import { ApiError, unwrap, type Schema } from '@alveola/api-client';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api } from '../api.ts';
import { channelsQueryKey, type ContactChannel } from '../channels.ts';

export type PushConfig = Schema<'PushConfig'>;

/** Ключ localStorage: версия предупреждения, принятая при включении push. */
export const CONSENT_KEY = 'alveola.push.consent';

/** Версия принятого в этом браузере предупреждения; null — не включали. */
export function readConsent(): string | null {
  try {
    return localStorage.getItem(CONSENT_KEY);
  } catch {
    return null;
  }
}

/** Запомнить версию принятого предупреждения (включение push). */
export function rememberConsent(version: string): void {
  try {
    localStorage.setItem(CONSENT_KEY, version);
  } catch {
    // Хранилище недоступно (приватный режим): перерегистрация после смены
    // подписки не выполнится, push включают заново вручную.
  }
}

/** Забыть согласие (отключение push в этом браузере). */
export function forgetConsent(): void {
  try {
    localStorage.removeItem(CONSENT_KEY);
  } catch {
    // См. rememberConsent.
  }
}

/** Ключ VAPID (base64url без дополнения) — байты applicationServerKey. */
export function urlBase64ToUint8Array(value: string): Uint8Array<ArrayBuffer> {
  const base64 = value.replace(/-/g, '+').replace(/_/g, '/').padEnd(Math.ceil(value.length / 4) * 4, '=');
  const binary = atob(base64);
  const out = new Uint8Array(binary.length);
  for (let i = 0; i < binary.length; i++) out[i] = binary.charCodeAt(i);
  return out;
}

/** Маска подписки — как у сервера (push.Mask): узел и последние 4 символа пути. */
export function maskEndpoint(endpoint: string): string {
  let url: URL;
  try {
    url = new URL(endpoint);
  } catch {
    return '***';
  }
  const path = url.pathname;
  if (path.length <= 4) return `${url.host}/***`;
  return `${url.host}/…${path.slice(-4)}`;
}

/** Канал push этого браузера среди своих каналов: по маске подписки. */
export function browserChannel(
  channels: readonly ContactChannel[] | undefined,
  subscription: Pick<PushSubscription, 'endpoint'> | null,
): ContactChannel | undefined {
  if (!channels || !subscription) return undefined;
  const mask = maskEndpoint(subscription.endpoint);
  return channels.find((c) => c.channel === 'push' && c.pushProvider === 'webpush' && c.maskedAddress === mask);
}

/**
 * Поддержка push: supported; needs-install — iPhone и iPad дают Web Push
 * только приложению, установленному на экран «Домой» (iOS 16.4+);
 * unsupported — браузер не умеет.
 */
export type PushSupport = 'supported' | 'needs-install' | 'unsupported';

export function pushSupport(win: Window = window): PushSupport {
  const nav = win.navigator;
  if ('serviceWorker' in nav && 'PushManager' in win && 'Notification' in win) return 'supported';
  // iPadOS представляется настольным Safari («Macintosh»), но с сенсорным экраном.
  const ios = /iPhone|iPad|iPod/.test(nav.userAgent) || (/Macintosh/.test(nav.userAgent) && nav.maxTouchPoints > 1);
  return ios ? 'needs-install' : 'unsupported';
}

export function pushConfigQueryKey(orgId: string) {
  return ['pushConfig', orgId] as const;
}

export function usePushConfig(orgId: string, enabled: boolean) {
  return useQuery({
    queryKey: pushConfigQueryKey(orgId),
    queryFn: () => unwrap(api.GET('/organizations/{orgId}/notifications/push-config', { params: { path: { orgId } } })),
    enabled,
  });
}

/** Состояние браузера: воркер, подписка, разрешение на уведомления. */
export interface BrowserPush {
  /** Воркер зарегистрирован (в dev-сервере его нет). */
  registration: ServiceWorkerRegistration | undefined;
  subscription: PushSubscription | null;
  permission: NotificationPermission;
}

export const browserPushQueryKey = ['browserPush'] as const;

async function readBrowserPush(): Promise<BrowserPush> {
  const registration = await navigator.serviceWorker.getRegistration('/');
  const subscription = registration ? await registration.pushManager.getSubscription() : null;
  return { registration, subscription, permission: Notification.permission };
}

/** Подписка этого браузера; читается заново после включения и отключения. */
export function useBrowserPush(enabled: boolean) {
  return useQuery({ queryKey: browserPushQueryKey, queryFn: readBrowserPush, enabled, staleTime: Infinity });
}

/** Отказ включения на стороне браузера (не ответ API). */
export class PushError extends Error {
  readonly reason: 'denied' | 'dismissed' | 'no-worker';

  constructor(reason: PushError['reason']) {
    super(reason);
    this.name = 'PushError';
    this.reason = reason;
  }
}

/** Сообщение об отказе включения. */
export function pushErrorMessage(error: unknown): string | undefined {
  if (error instanceof PushError) {
    switch (error.reason) {
      case 'denied':
        return 'Уведомления для сайта запрещены в браузере. Разрешите их в настройках сайта (значок слева от адреса) и повторите.';
      case 'dismissed':
        return 'Разрешение на уведомления не дано. Нажмите «Включить» ещё раз и выберите «Разрешить».';
      case 'no-worker':
        return 'Сервис-воркер приложения не зарегистрирован: push работает в собранном приложении. Обновите страницу и повторите.';
    }
  }
  // Служба push браузера отказала в подписке (нет связи с ней, браузер
  // без служб push).
  if (error instanceof DOMException) return `Браузер не смог оформить подписку: ${error.message}`;
  return undefined;
}

function sameKey(subscription: PushSubscription, key: Uint8Array): boolean {
  const current = subscription.options.applicationServerKey;
  if (current === null) return false;
  const bytes = new Uint8Array(current);
  return bytes.length === key.length && bytes.every((b, i) => b === key[i]);
}

export interface EnableInput {
  vapidPublicKey: string;
  /** Версия принятого предупреждения о трансграничной передаче. */
  consentVersion: string;
}

/**
 * Включение push в этом браузере (шаги 3–4). Повторный вызов с той же
 * подпиской сервер не дублирует: возвращает тот же канал и, пока он не
 * подтверждён, отправляет новый код — так работает «Отправить код ещё
 * раз». Подписка с другим ключом сервера (ключ VAPID сменили)
 * оформляется заново. Если сервер отверг канал, подписка, оформленная
 * этим вызовом, снимается: браузер не держит подписку, о которой сервер
 * не знает.
 */
export async function enablePush(orgId: string, input: EnableInput): Promise<ContactChannel> {
  // Разрешение запрашивается первым действием по нажатию: браузеры
  // показывают запрос только в ответ на действие пользователя.
  const permission = await Notification.requestPermission();
  if (permission === 'denied') throw new PushError('denied');
  if (permission !== 'granted') throw new PushError('dismissed');
  const registration = await navigator.serviceWorker.getRegistration('/');
  if (!registration) throw new PushError('no-worker');
  const key = urlBase64ToUint8Array(input.vapidPublicKey);
  let subscription = await registration.pushManager.getSubscription();
  if (subscription && !sameKey(subscription, key)) {
    await subscription.unsubscribe();
    subscription = null;
  }
  const created = subscription === null;
  subscription ??= await registration.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: key });
  try {
    const channel = await unwrap(
      api.POST('/organizations/{orgId}/notifications/channels', {
        params: { path: { orgId } },
        body: {
          channel: 'push',
          pushProvider: 'webpush',
          address: JSON.stringify(subscription),
          consentVersion: input.consentVersion,
        },
      }),
    );
    // Принятая версия предупреждения — для перерегистрации подписки,
    // которую браузер сменит сам (R1.6.6, resubscribe.ts).
    rememberConsent(input.consentVersion);
    return channel;
  } catch (error) {
    if (created) await subscription.unsubscribe();
    throw error;
  }
}

/**
 * Отключение: канал на сервере удаляется (404 — его уже нет), затем
 * снимается подписка браузера. Порядок важен: без канала сервер ничего не
 * отправит, а снятая первой подписка оставила бы на сервере канал,
 * отказывающий при каждой тревоге.
 */
export async function disablePush(orgId: string, push: BrowserPush, channel: ContactChannel | undefined): Promise<void> {
  if (channel) {
    try {
      await unwrap(
        api.DELETE('/organizations/{orgId}/notifications/channels/{channelId}', {
          params: { path: { orgId, channelId: channel.id } },
        }),
      );
    } catch (error) {
      if (!(error instanceof ApiError && error.status === 404)) throw error;
    }
  }
  await push.subscription?.unsubscribe();
  forgetConsent();
}

export function useEnablePush(orgId: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (input: EnableInput) => enablePush(orgId, input),
    onSettled: () => {
      void queryClient.invalidateQueries({ queryKey: browserPushQueryKey });
      void queryClient.invalidateQueries({ queryKey: channelsQueryKey(orgId) });
    },
  });
}

export function useDisablePush(orgId: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ push, channel }: { push: BrowserPush; channel: ContactChannel | undefined }) =>
      disablePush(orgId, push, channel),
    onSettled: () => {
      void queryClient.invalidateQueries({ queryKey: browserPushQueryKey });
      void queryClient.invalidateQueries({ queryKey: channelsQueryKey(orgId) });
    },
  });
}

// --- Подтверждение кодом из сообщения push ----------------------------------

export function verifyMutationKey(orgId: string) {
  return ['verifyChannel', orgId] as const;
}

export interface VerifyInput {
  channelId: string;
  code: string;
}

/**
 * Подтверждение канала кодом (verifyContactChannel). Запускается
 * обработчиком сообщений воркера (messages.ts) на любом экране; итог
 * экран каналов читает по ключу изменения (useMutationState).
 */
export function useVerifyChannel(orgId: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationKey: verifyMutationKey(orgId),
    mutationFn: ({ channelId, code }: VerifyInput) =>
      unwrap(
        api.POST('/organizations/{orgId}/notifications/channels/{channelId}/verify', {
          params: { path: { orgId, channelId } },
          body: { code },
        }),
      ),
    onSettled: () => {
      void queryClient.invalidateQueries({ queryKey: channelsQueryKey(orgId) });
    },
  });
}

/** Отказ подтверждения: 422 — код неверен или просрочен, 429 — попытки исчерпаны. */
export function verifyError(error: unknown): string | undefined {
  if (!(error instanceof ApiError)) return undefined;
  if (error.status === 422) return 'Код подтверждения неверен или просрочен. Отправьте код ещё раз.';
  if (error.status === 429) return 'Слишком много попыток подтверждения. Повторите позже.';
  return undefined;
}
