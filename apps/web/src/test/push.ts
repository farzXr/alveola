// Поддельные Push API и сервис-воркер для тестов страницы (R0.9.7):
// в jsdom нет ни navigator.serviceWorker, ни PushManager, ни
// Notification. fakePush ставит их, unfakePush снимает.
import { vi, type Mock } from 'vitest';
import { urlBase64ToUint8Array } from '../pwa/push.ts';

/** Ключ VAPID сервера в тестах (65 байт несжатой точки в base64url). */
export const VAPID_KEY = 'BIYSftUzj-gIs4oh75VMgXczX-HqmBqa01CSDeN8_2bU3HV02hC1QNhxSQWmH42nNTcmqeYB1cGDmoQl_dqsk-8'; // gitleaks:allow -- открытый ключ тестов
export const ENDPOINT = 'https://fcm.googleapis.com/fcm/send/dXJpOmV4YW1wbGU6c3Vic2NyaXB0aW9uOjEyMw3f9a';
/** Маска ENDPOINT, как её показывает сервер. */
export const MASK = 'fcm.googleapis.com/…3f9a';

export interface FakeSubscription {
  endpoint: string;
  options: { applicationServerKey: ArrayBuffer | null; userVisibleOnly: boolean };
  toJSON: () => unknown;
  unsubscribe: Mock<() => Promise<boolean>>;
}

export function fakeSubscription(key = VAPID_KEY, endpoint = ENDPOINT): FakeSubscription {
  return {
    endpoint,
    options: { applicationServerKey: urlBase64ToUint8Array(key).buffer, userVisibleOnly: true },
    toJSON: () => ({ endpoint, expirationTime: null, keys: { p256dh: 'p256dh-key', auth: 'auth-secret' } }),
    unsubscribe: vi.fn(() => Promise.resolve(true)),
  };
}

export interface PushOptions {
  /** Разрешение до запроса и ответ на запрос. */
  permission?: NotificationPermission;
  answer?: NotificationPermission;
  /** Подписка, уже оформленная в браузере. */
  subscription?: FakeSubscription | null;
  /** Воркер зарегистрирован (в dev-сервере — нет). */
  registered?: boolean;
}

/** Ставит поддельные API; возвращает их для проверок и событие сообщений воркера. */
export function fakePush(options: PushOptions = {}) {
  let subscription = options.subscription ?? null;
  const notification = {
    permission: options.permission ?? 'default',
    requestPermission: vi.fn(() => {
      notification.permission = options.answer ?? 'granted';
      return Promise.resolve(notification.permission);
    }),
  };
  const pushManager = {
    getSubscription: vi.fn(() => Promise.resolve(subscription)),
    subscribe: vi.fn((opts: PushSubscriptionOptionsInit) => {
      const key = opts.applicationServerKey as Uint8Array;
      subscription = {
        ...fakeSubscription(),
        options: { applicationServerKey: key.slice().buffer, userVisibleOnly: true },
      };
      return Promise.resolve(subscription);
    }),
  };
  const registration = { pushManager };
  // ServiceWorkerContainer: события message и регистрация.
  const container = Object.assign(new EventTarget(), {
    getRegistration: vi.fn(() => Promise.resolve(options.registered === false ? undefined : registration)),
    startMessages: vi.fn(),
  });
  vi.stubGlobal('Notification', notification);
  vi.stubGlobal('PushManager', function PushManager() {});
  Object.defineProperty(navigator, 'serviceWorker', { configurable: true, value: container });
  return {
    notification,
    pushManager,
    container,
    current: () => subscription,
    /** Сообщение воркера странице (client.postMessage). */
    postMessage(data: unknown) {
      container.dispatchEvent(new MessageEvent('message', { data }));
    },
  };
}

export function unfakePush(): void {
  // Свойство поставлено на экземпляр navigator; удаление открывает
  // отсутствие поддержки, как в jsdom по умолчанию.
  Reflect.deleteProperty(navigator, 'serviceWorker');
}
