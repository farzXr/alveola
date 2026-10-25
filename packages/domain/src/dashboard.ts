// Строки дашборда (US-901, US-905, FR-25a): по строке на устройство из
// трёх ответов API — перечня устройств, последних показаний и состояний
// подключения. Общие для веб- и мобильного клиента; перенесено из
// apps/web/src/dashboard.ts в R2.7.2.
//
// Три ответа, потому что ни один не покрывает все устройства всеми
// полями: getLatestReadings — только устройства, от которых показания уже
// есть; getDevicesStatus — состояние всех, в том числе без показаний;
// listDevices — подписи и серийные номера.
import type { components } from '@alveola/api-client';

type Schemas = components['schemas'];
export type Device = Schemas['Device'];
export type LatestReading = Schemas['LatestReading'];
export type DeviceStatus = Schemas['DeviceStatus'];

export interface DashboardRow {
  device: Device;
  /** Подпись строки: помещение, если задано, иначе серийный номер. */
  name: string;
  /** Последнее показание; undefined — показаний ещё не было. */
  reading: LatestReading | undefined;
  connectivity: DeviceStatus;
}

/** Строки дашборда из трёх ответов; порядок — по подписи устройства. */
export function mergeDashboard(devices: Device[], readings: LatestReading[], statuses: DeviceStatus[]): DashboardRow[] {
  const readingOf = new Map(readings.map((r) => [r.deviceId, r]));
  const statusOf = new Map(statuses.map((s) => [s.deviceId, s]));
  const rows = devices.map((device): DashboardRow => {
    const reading = readingOf.get(device.deviceId);
    const name = device.room ?? reading?.room ?? device.serialNumber;
    // Состояние — из пакетного запроса состояний; если устройства там нет
    // (привязано между запросами), — из показания; если нет и его,
    // «нет сведений», а не «не в сети».
    const connectivity = statusOf.get(device.deviceId) ??
      reading?.connectivity ?? { deviceId: device.deviceId, status: 'unknown' as const };
    return { device, name, reading, connectivity };
  });
  return rows.sort((a, b) => a.name.localeCompare(b.name, 'ru', { numeric: true }));
}
