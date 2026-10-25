// Регистрация телефона как канала push (R2.7.3; FR-27a, US-606, US-903).
//
// Токен устройства — адрес канала PUSH: createContactChannel с
// pushProvider rustore либо fcm и версией принятого предупреждения о
// трансграничной передаче (crossBorderNotice из getPushConfig, одно
// согласие для любого провайдера). Сервер шлёт на токен код подтверждения
// сообщением только с данными (type = channel_verification); приложение
// получает его, пока запущено, и само вызывает verifyContactChannel —
// пользователь кода не вводит (10d/13, ownershipRule: токен рабочий и
// принадлежит этому экземпляру приложения).
//
// Провайдер — первый доступный на телефоне из подключённых на сервере, в
// порядке резидентности: RuStore Push, затем FCM. Какой канал — «этот
// телефон», приложение помнит в защищённом хранилище (канал, провайдер,
// токен, версия согласия): по нему показывает состояние, отключает и при
// смене токена провайдером заводит канал с новым токеном, а прежний
// удаляет.
import { unwrap, type ApiClient, type Schema } from '@alveola/api-client';
import type { SecureStorage } from '../auth/oidc.ts';
import type { NativeProvider, PushData, PushTransport } from './transport.ts';

export type ContactChannel = Schema<'ContactChannel'>;
export type PushConfig = Schema<'PushConfig'>;

/** Ключ защищённого хранилища: канал push этого телефона. */
export const PUSH_DEVICE_KEY = 'alveola.push.device';

export interface PushDevice {
  orgId: string;
  channelId: string;
  provider: NativeProvider;
  token: string;
  consentVersion: string;
}

export async function loadDevice(storage: SecureStorage, orgId: string): Promise<PushDevice | undefined> {
  const raw = await storage.getItemAsync(PUSH_DEVICE_KEY);
  if (raw === null) return undefined;
  try {
    const d = JSON.parse(raw) as PushDevice;
    return d.orgId === orgId ? d : undefined;
  } catch {
    return undefined;
  }
}

export async function saveDevice(storage: SecureStorage, d: PushDevice | undefined): Promise<void> {
  if (d === undefined) await storage.deleteItemAsync(PUSH_DEVICE_KEY);
  else await storage.setItemAsync(PUSH_DEVICE_KEY, JSON.stringify(d));
}

/** Первый доступный транспорт из подключённых на сервере, в порядке транспортов (резидентность). */
export async function chooseTransport(
  serverProviders: readonly string[],
  transports: readonly PushTransport[],
): Promise<PushTransport | undefined> {
  for (const t of transports) {
    if (serverProviders.includes(t.provider) && (await t.available())) return t;
  }
  return undefined;
}

export async function fetchPushConfig(api: ApiClient, orgId: string): Promise<PushConfig> {
  return unwrap(api.GET('/organizations/{orgId}/notifications/push-config', { params: { path: { orgId } } }));
}

async function createChannel(
  api: ApiClient,
  orgId: string,
  provider: NativeProvider,
  token: string,
  consentVersion: string,
): Promise<ContactChannel> {
  return unwrap(
    api.POST('/organizations/{orgId}/notifications/channels', {
      params: { path: { orgId } },
      body: { channel: 'push', pushProvider: provider, address: token, consentVersion },
    }),
  );
}

async function removeChannel(api: ApiClient, orgId: string, channelId: string): Promise<void> {
  const r = await api.DELETE('/organizations/{orgId}/notifications/channels/{channelId}', {
    params: { path: { orgId, channelId } },
  });
  // Канала уже нет (отозван выключением push владельцем) — цель достигнута.
  if (r.response.status === 404) return;
  await unwrap(Promise.resolve(r));
}

/**
 * Включить push на телефоне: токен выбранного транспорта — канал PUSH с
 * согласием consentVersion. Повтор с тем же токеном возвращает прежний
 * канал (сервер находит его по имитовставке) и повторно шлёт код
 * неподтверждённому.
 */
export async function enablePush(
  api: ApiClient,
  storage: SecureStorage,
  orgId: string,
  transport: PushTransport,
  consentVersion: string,
): Promise<ContactChannel> {
  const token = await transport.token();
  const channel = await createChannel(api, orgId, transport.provider, token, consentVersion);
  await saveDevice(storage, { orgId, channelId: channel.id, provider: transport.provider, token, consentVersion });
  return channel;
}

/** Отключить push на телефоне: канал удаляется, запись телефона стирается. */
export async function disablePush(api: ApiClient, storage: SecureStorage, device: PushDevice): Promise<void> {
  await removeChannel(api, device.orgId, device.channelId);
  await saveDevice(storage, undefined);
}

/**
 * Провайдер сменил токен: канал с новым токеном (та же версия согласия) и
 * удаление прежнего — оповещения на прежний токен уже не дойдут. false —
 * менять нечего (телефон не подключён, другой провайдер, тот же токен).
 */
export async function rotateToken(
  api: ApiClient,
  storage: SecureStorage,
  orgId: string,
  provider: NativeProvider,
  token: string,
): Promise<boolean> {
  const device = await loadDevice(storage, orgId);
  if (device === undefined || device.provider !== provider || device.token === token) return false;
  const channel = await createChannel(api, orgId, provider, token, device.consentVersion);
  await saveDevice(storage, { ...device, channelId: channel.id, token });
  await removeChannel(api, orgId, device.channelId);
  return true;
}

/**
 * Сообщение с кодом подтверждения канала (type = channel_verification):
 * verifyContactChannel. undefined — сообщение другого вида.
 */
export async function verifyFromMessage(api: ApiClient, orgId: string, data: PushData): Promise<ContactChannel | undefined> {
  if (data.type !== 'channel_verification' || data.channelId === undefined || data.code === undefined) return undefined;
  return unwrap(
    api.POST('/organizations/{orgId}/notifications/channels/{channelId}/verify', {
      params: { path: { orgId, channelId: data.channelId } },
      body: { code: data.code },
    }),
  );
}

/** Тревога уведомления (type = alert): идентификатор для перехода к карточке. */
export function alertFromData(data: PushData | undefined): string | undefined {
  if (data?.type !== 'alert') return undefined;
  return data.alertId !== undefined && data.alertId !== '' ? data.alertId : undefined;
}
