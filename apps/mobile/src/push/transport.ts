// Транспорты push приложения (R2.7.3; FR-27a, US-606): RuStore Push —
// локальный модуль Expo modules/alveola-push, FCM — expo-notifications.
// Экраны и логика регистрации (registration.ts) работают с интерфейсом
// PushTransport; тесты подставляют свои транспорты (src/test/push.ts).
//
// Порядок транспортов — порядок резидентности сервера (10d/05): RuStore
// Push (без трансграничной передачи) раньше FCM. Expo Push Service не
// используется: getExpoPushTokenAsync не вызывается, токен устройства
// уходит только на сервер Alveola.
import { requireOptionalNativeModule, type EventSubscription } from 'expo';
import * as Notifications from 'expo-notifications';

/** Данные сообщения push: строки (у RuStore Push и FCM значения данных — только строки). */
export type PushData = Record<string, string>;

export type NativeProvider = 'rustore' | 'fcm';

export interface PushTransport {
  provider: NativeProvider;
  /** Провайдер подключён к сборке и работает на устройстве. */
  available(): Promise<boolean>;
  /** Токен устройства у провайдера. */
  token(): Promise<string>;
  /** Новый токен (провайдер сменил прежний). */
  onToken(listener: (token: string) => void): () => void;
  /** Данные сообщения, пришедшего, пока приложение запущено. */
  onMessage(listener: (data: PushData) => void): () => void;
  /** Данные уведомления, по которому пользователь открыл приложение. */
  onOpen(listener: (data: PushData) => void): () => void;
  /** Данные уведомления, которым приложение запущено; однократно. */
  launchData(): Promise<PushData | undefined>;
}

/** Собрать строковые данные из объекта данных уведомления. */
export function stringData(raw: Record<string, unknown> | null | undefined): PushData {
  const out: PushData = {};
  for (const [k, v] of Object.entries(raw ?? {})) {
    if (typeof v === 'string') out[k] = v;
  }
  return out;
}

// ---------- RuStore Push ----------

interface AlveolaPushModule {
  ruStoreAvailable(): Promise<boolean>;
  ruStoreToken(): Promise<string>;
  takeLaunchData(): PushData | null;
  addListener(event: 'onRuStoreToken', listener: (e: { token: string }) => void): EventSubscription;
  addListener(event: 'onRuStoreMessage' | 'onRuStoreOpened', listener: (e: { data: PushData }) => void): EventSubscription;
}

/** RuStore Push через модуль AlveolaPush; без модуля (Jest, другая платформа) — недоступен. */
export function ruStoreTransport(native = requireOptionalNativeModule<AlveolaPushModule>('AlveolaPush')): PushTransport {
  return {
    provider: 'rustore',
    available: async () => (native === null ? false : native.ruStoreAvailable()),
    token: async () => {
      if (native === null) throw new Error('RuStore Push недоступен');
      return native.ruStoreToken();
    },
    onToken: (listener) => {
      const sub = native?.addListener('onRuStoreToken', (e) => {
        listener(e.token);
      });
      return () => sub?.remove();
    },
    onMessage: (listener) => {
      const sub = native?.addListener('onRuStoreMessage', (e) => {
        listener(e.data);
      });
      return () => sub?.remove();
    },
    onOpen: (listener) => {
      const sub = native?.addListener('onRuStoreOpened', (e) => {
        listener(e.data);
      });
      return () => sub?.remove();
    },
    launchData: () => Promise.resolve(native?.takeLaunchData() ?? undefined),
  };
}

// ---------- FCM (expo-notifications) ----------

/** Данные уведомления expo-notifications: content.data и данные сообщения Firebase. */
export function notificationData(n: Notifications.Notification): PushData {
  const trigger = n.request.trigger as { type?: string; remoteMessage?: { data?: Record<string, unknown> } } | null;
  return { ...stringData(n.request.content.data), ...stringData(trigger?.remoteMessage?.data) };
}

/**
 * FCM: токен устройства expo-notifications (на Android — токен
 * регистрации FCM). Без google-services.json в сборке Firebase не
 * инициализирован, getDevicePushTokenAsync отказывает — провайдер
 * недоступен.
 */
export function fcmTransport(): PushTransport {
  let cached: string | undefined;
  const token = async () => {
    const t = await Notifications.getDevicePushTokenAsync();
    if (t.type !== 'android' || typeof t.data !== 'string') throw new Error('Токен FCM не выдан');
    cached = t.data;
    return cached;
  };
  return {
    provider: 'fcm',
    available: async () => {
      try {
        await token();
        return true;
      } catch {
        return false;
      }
    },
    token: async () => cached ?? token(),
    onToken: (listener) => {
      const sub = Notifications.addPushTokenListener((t) => {
        if (typeof t.data === 'string') {
          cached = t.data;
          listener(t.data);
        }
      });
      return () => {
        sub.remove();
      };
    },
    onMessage: (listener) => {
      const sub = Notifications.addNotificationReceivedListener((n) => {
        listener(notificationData(n));
      });
      return () => {
        sub.remove();
      };
    },
    onOpen: (listener) => {
      const sub = Notifications.addNotificationResponseReceivedListener((r) => {
        listener(notificationData(r.notification));
      });
      return () => {
        sub.remove();
      };
    },
    launchData: () => {
      const r = Notifications.getLastNotificationResponse();
      if (r === null) return Promise.resolve(undefined);
      Notifications.clearLastNotificationResponse();
      return Promise.resolve(notificationData(r.notification));
    },
  };
}

/** Канал уведомлений Android alerts (AndroidChannelID сервера) и показ уведомлений в запущенном приложении. */
export async function prepareNotifications(): Promise<void> {
  Notifications.setNotificationHandler({
    handleNotification: () =>
      Promise.resolve({ shouldShowBanner: true, shouldShowList: true, shouldPlaySound: true, shouldSetBadge: false }),
  });
  await Notifications.setNotificationChannelAsync('alerts', {
    name: 'Тревоги',
    description: 'Оповещения о тревогах качества воздуха',
    importance: Notifications.AndroidImportance.HIGH,
  });
}

/** Разрешение на уведомления (Android 13+ спрашивает пользователя). */
export async function requestNotificationPermission(): Promise<boolean> {
  const current = await Notifications.getPermissionsAsync();
  if (current.granted) return true;
  const asked = await Notifications.requestPermissionsAsync();
  return asked.granted;
}
