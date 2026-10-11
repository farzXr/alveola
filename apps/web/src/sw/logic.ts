// Логика сервис-воркера без обращения к его глобальному окружению:
// разбор сообщений push, оповещение о тревоге, адрес перехода по щелчку,
// какие запросы воркер обслуживает из кэша. Вызывается из sw.ts и
// проверяется модульными тестами.
//
// Сообщения push формирует сервер (internal/notification/adapter/push,
// R0.8.6): JSON внутри шифротекста RFC 8291, без персональных данных и
// значений показаний (NFR-COMPL-2) — тип, идентификаторы и нейтральный
// текст. Содержательные сведения страница получает авторизованным
// запросом к API, открыв карточку тревоги.

/** Код подтверждения подписки: страница передаёт его verifyContactChannel. */
export interface VerificationMessage {
  type: 'channel_verification';
  channelId: string;
  code: string;
}

/** Оповещение о тревоге (первичное или напоминание repeatIndex > 0). */
export interface AlertMessage {
  type: 'alert';
  alertId: string;
  repeatIndex: number;
  title: string;
  body: string;
}

export type PushMessage = VerificationMessage | AlertMessage;

/** Сообщения воркера странице (postMessage окнам приложения). */
export type ClientMessage =
  | VerificationMessage
  | { type: 'navigate'; url: string }
  // Браузер сменил подписку push (pushsubscriptionchange, R1.6.6):
  // открытое окно перерегистрирует канал сразу, не дожидаясь перезагрузки.
  | { type: 'push_subscription_changed' };

/**
 * Отметка о смене подписки браузером (R1.6.6): воркер, у которого нет ни
 * сессии, ни CSRF-токена, сам канал на сервере перерегистрировать не
 * может; он оформляет новую подписку и оставляет отметку в Cache Storage
 * — общем для воркера и страницы хранилище источника. Страница, открытая
 * сейчас или позже, по отметке перерегистрирует канал своей сессией.
 * Кэш отметки не начинается с CACHE_PREFIX: обновление версии его не
 * удаляет (staleCaches).
 */
export const PUSH_STATE_CACHE = 'alveola-push-state';
export const PUSH_CHANGE_PATH = '/__alveola/push-subscription-change';

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null;
}

/**
 * Сообщение push из текста нагрузки; undefined — не JSON или не известный
 * тип с нужными полями (такое сообщение воркер показывает общим
 * оповещением, а не молча теряет: см. sw.ts).
 */
export function parsePushMessage(text: string | undefined): PushMessage | undefined {
  if (text === undefined || text === '') return undefined;
  let value: unknown;
  try {
    value = JSON.parse(text);
  } catch {
    return undefined;
  }
  if (!isRecord(value)) return undefined;
  if (value.type === 'channel_verification' && typeof value.channelId === 'string' && typeof value.code === 'string') {
    return { type: 'channel_verification', channelId: value.channelId, code: value.code };
  }
  if (value.type === 'alert' && typeof value.alertId === 'string') {
    return {
      type: 'alert',
      alertId: value.alertId,
      repeatIndex: typeof value.repeatIndex === 'number' ? value.repeatIndex : 0,
      title: typeof value.title === 'string' && value.title !== '' ? value.title : 'Alveola',
      body: typeof value.body === 'string' ? value.body : '',
    };
  }
  return undefined;
}

/** Адрес карточки тревоги — тот же, что PATHS.alert (paths.ts). */
export function alertUrl(alertId: string): string {
  return `/alerts/${encodeURIComponent(alertId)}`;
}

/** Иконки оповещения (public/icons, R0.9.7). */
export const NOTIFICATION_ICON = '/icons/icon-192.png';
export const NOTIFICATION_BADGE = '/icons/badge-72.png';

export interface NotificationSpec {
  title: string;
  options: NotificationOptions & { renotify?: boolean };
}

/**
 * Оповещение о тревоге. tag — тревога: напоминание заменяет прежнее
 * оповещение той же тревоги, а не копит их в шторке; renotify — замена
 * всё равно звучит (иначе напоминание пришло бы беззвучно). data.url —
 * куда перейти по щелчку.
 */
export function alertNotification(message: AlertMessage): NotificationSpec {
  return {
    title: message.title,
    options: {
      body: message.body,
      tag: `alert-${message.alertId}`,
      renotify: true,
      icon: NOTIFICATION_ICON,
      badge: NOTIFICATION_BADGE,
      lang: 'ru',
      data: { url: alertUrl(message.alertId) },
    },
  };
}

/** Каналы оповещений пользователя — PATHS.channels (paths.ts). */
export const CHANNELS_URL = '/settings/notifications';

/**
 * Код подтверждения пришёл, а открытого окна приложения нет — передать
 * его некому. Браузер требует показать оповещение на каждое сообщение
 * (userVisibleOnly): оно зовёт открыть настройки, где канал «Ожидает
 * подтверждения» и код можно запросить заново.
 */
export function verificationNotification(): NotificationSpec {
  return {
    title: 'Alveola',
    options: {
      body: 'Откройте Alveola, чтобы завершить подключение уведомлений.',
      tag: 'channel-verification',
      icon: NOTIFICATION_ICON,
      badge: NOTIFICATION_BADGE,
      lang: 'ru',
      data: { url: CHANNELS_URL },
    },
  };
}

/** Сообщение без известного типа — общее оповещение без подробностей. */
export function fallbackNotification(): NotificationSpec {
  return {
    title: 'Alveola',
    options: { body: 'Новое уведомление. Откройте Alveola.', icon: NOTIFICATION_ICON, badge: NOTIFICATION_BADGE, lang: 'ru', data: { url: '/' } },
  };
}

/** Адрес перехода из data оповещения: только путь своего источника. */
export function clickTarget(data: unknown): string {
  if (isRecord(data) && typeof data.url === 'string' && /^\/(?![/\\])/.test(data.url)) return data.url;
  return '/';
}

/**
 * Как воркер обслуживает запрос:
 *   - network — не трогать: API (/api/**, в том числе /api/v1/**: данные,
 *     коды привязки, ETag, сессия — только с сервера), чужие источники,
 *     изменяющие методы;
 *   - navigation — переход по адресу приложения: сеть, без сети —
 *     index.html из кэша (маршруты SPA — один документ);
 *   - cache — файл сборки из списка предзагрузки: из кэша, без него — сеть.
 */
export type Route = 'network' | 'navigation' | 'cache';

export function routeRequest(
  request: Pick<Request, 'method' | 'mode' | 'url'>,
  origin: string,
  precached: ReadonlySet<string>,
): Route {
  if (request.method !== 'GET') return 'network';
  const url = new URL(request.url);
  if (url.origin !== origin) return 'network';
  if (url.pathname === '/api' || url.pathname.startsWith('/api/')) return 'network';
  if (request.mode === 'navigate') return 'navigation';
  return precached.has(url.pathname) ? 'cache' : 'network';
}

/** Префикс кэшей приложения: при активации удаляются чужие версии с ним. */
export const CACHE_PREFIX = 'alveola-shell-';

export function cacheName(version: string): string {
  return CACHE_PREFIX + version;
}

/** Кэши прежних версий: с префиксом приложения, кроме текущей. */
export function staleCaches(names: readonly string[], current: string): string[] {
  return names.filter((name) => name.startsWith(CACHE_PREFIX) && name !== current);
}
