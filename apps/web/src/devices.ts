// Устройства организации: перечень с состоянием подключения, привязка по
// серийному номеру и коду с корпуса (US-302, FR-14, FR-15) и отвязка с
// новым кодом привязки (US-306, FR-14b).
import { unwrap, type Schema } from '@alveola/api-client';
import { useMutation, useQuery, useQueryClient, type QueryClient } from '@tanstack/react-query';
import { api } from './api.ts';
import { dashboardQueryKey, listAllDevices, type Device, type DeviceStatus } from './dashboard.ts';
import { usageQueryKey } from './usage.ts';

export type { Device } from './dashboard.ts';
export type DeviceUnbindResult = Schema<'DeviceUnbindResult'>;

export interface DeviceRow {
  device: Device;
  /** Подпись: помещение, если задано, иначе серийный номер. */
  name: string;
  connectivity: DeviceStatus;
}

/** Подпись устройства в списках и формах. */
export function deviceName(device: Device): string {
  return device.room ?? device.serialNumber;
}

export function devicesQueryKey(orgId: string) {
  return ['devices', orgId] as const;
}

/**
 * Устройства организации с состоянием подключения: listDevices по
 * страницам и getDevicesStatus одним запросом (как на дашборде, R0.9.3) —
 * без отдельного запроса на каждое устройство. Устройство без сведений о
 * подключении — «нет сведений», а не «не в сети».
 */
async function fetchDeviceRows(orgId: string): Promise<DeviceRow[]> {
  const [devices, status] = await Promise.all([
    listAllDevices(orgId),
    unwrap(api.GET('/organizations/{orgId}/devices/status', { params: { path: { orgId } } })),
  ]);
  const statusOf = new Map(status.items.map((s) => [s.deviceId, s]));
  return devices
    .map((device) => ({
      device,
      name: deviceName(device),
      connectivity: statusOf.get(device.deviceId) ?? { deviceId: device.deviceId, status: 'unknown' as const },
    }))
    .sort((a, b) => a.name.localeCompare(b.name, 'ru', { numeric: true }));
}

export function useDeviceRows(orgId: string) {
  return useQuery({ queryKey: devicesQueryKey(orgId), queryFn: () => fetchDeviceRows(orgId) });
}

/**
 * После привязки и отвязки устаревают все представления устройств:
 * перечень, дашборд, карточка; после отвязки — ещё правила и тревоги
 * (открытые тревоги устройства закрываются с основанием deviceUnbound,
 * R0.7.7), и использование пределов (число устройств, R0.9.6). То же
 * после переноса устройства на другую площадку (R1.3.12): площадка
 * правил устройства (effectiveSiteId) и открытых тревог следует за ним.
 * Перезагрузка идёт в фоне: результат изменения (новый код, переход на
 * страницу устройства) не ждёт её окончания.
 */
export function invalidateDevices(queryClient: QueryClient, orgId: string): void {
  const keys = [
    devicesQueryKey(orgId),
    dashboardQueryKey(orgId),
    ['device', orgId],
    ['rules', orgId],
    ['alerts', orgId],
    usageQueryKey(orgId),
  ];
  for (const queryKey of keys) {
    void queryClient.invalidateQueries({ queryKey });
  }
}

// --- Код привязки -------------------------------------------------------

/** Символов в коде привязки (FR-14b: не менее 50 бит — 10 символов base32). */
export const CLAIM_CODE_LENGTH = 10;

// Алфавит Crockford base32: цифры и латинские буквы без I, L, O и U.
const CLAIM_CODE = /^[0-9A-HJKMNP-TV-Z]{10}$/;

/**
 * Код привязки в каноническом виде либо undefined, если введённое кодом
 * быть не может. Правила те же, что у сервера (ParseClaimCode, R0.5.3):
 * регистр не важен, пробелы и дефисы (группы на наклейке — «ABCDE-FGHJK»)
 * отбрасываются, O читается как 0, I и L — как 1. Проверка на клиенте
 * лишь подсказывает опечатку до запроса: формат кода публичен, и отказ
 * по формату (422 /claim_code) попыткой подбора не считается.
 */
export function parseClaimCode(input: string): string | undefined {
  const code = input
    .toUpperCase()
    .replace(/[\s-]/g, '')
    .replace(/O/g, '0')
    .replace(/[IL]/g, '1');
  return CLAIM_CODE.test(code) ? code : undefined;
}

// --- Привязка и отвязка -------------------------------------------------

export interface BindInput {
  serialNumber: string;
  claimCode: string;
  room?: string;
  /** Площадка, за которой устройство закрепляется сразу (FR-54); нет — нераспределённое. */
  siteId?: string;
}

/**
 * Привязка (bindDevice). Ответы, которые экран различает: 404 — один на
 * «нет устройства, привязано к другой организации, код неверен, попытки
 * заблокированы» (FR-14a, FR-51); 429 quota-exceeded — предел устройств
 * тарифа (problem.quota); 409 — организация не принимает устройства
 * (причина в detail); 422 — нарушения по полям (/siteId — площадки нет).
 */
export function useBindDevice(orgId: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (input: BindInput) =>
      unwrap(api.POST('/organizations/{orgId}/devices', { params: { path: { orgId } }, body: input })),
    onSuccess: () => {
      invalidateDevices(queryClient, orgId);
    },
  });
}

/**
 * Отвязка (unbindDevice). Ответ несёт новый код привязки — он
 * показывается один раз: в кэш запросов он не попадает, а изменение с
 * ответом удаляется из кэша изменений сразу, как только окно его отпустит
 * (gcTime: 0 вместо 5 минут по умолчанию).
 */
export function useUnbindDevice(orgId: string) {
  const queryClient = useQueryClient();
  return useMutation({
    gcTime: 0,
    mutationFn: (deviceId: string) =>
      unwrap(api.DELETE('/organizations/{orgId}/devices/{deviceId}', { params: { path: { orgId, deviceId } } })),
    onSuccess: () => {
      invalidateDevices(queryClient, orgId);
    },
  });
}
