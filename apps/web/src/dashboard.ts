// Данные дашборда (US-901, US-905, FR-25a): по строке на каждое
// устройство организации — последнее показание, индекс, состояние
// подключения, признак устаревания и число открытых тревог.
//
// Три запроса вместо одного, потому что ни один из них не покрывает все
// устройства всеми полями:
//   - listDevices — все устройства организации (подпись, серийный номер);
//   - getLatestReadings — показания, но только у устройств, от которых
//     они уже есть: только что привязанное устройство в ответе
//     отсутствует (R0.6.7 читает последнее показание из ClickHouse);
//   - getDevicesStatus — состояние подключения всех устройств одним
//     запросом, в том числе тех, у которых показаний ещё нет.
// Запросы идут параллельно и объединяются в одну строку на устройство.
//
// Объединение ответов в строки (mergeDashboard) — в @alveola/domain: тем же
// кодом строит дашборд мобильное приложение (R2.7.2).
import { unwrap } from '@alveola/api-client';
import { mergeDashboard, type DashboardRow, type Device } from '@alveola/domain';
import { useQuery } from '@tanstack/react-query';
import { api } from './api.ts';

export type { DashboardRow, Device, DeviceStatus, LatestReading } from '@alveola/domain';

/**
 * Период автообновления. Устройство по умолчанию передаёт показание раз
 * в 30 с (FR-18), поэтому опрос чаще почти всегда возвращал бы то же
 * самое, а реже — показывал бы значение, отстающее больше чем на
 * интервал передачи. Потеря связи обнаруживается сервером за 90 с
 * (NFR-PERF-3), и 30 с опроса добавляют к ней не больше трети. Фоновая
 * вкладка не опрашивает (refetchIntervalInBackground по умолчанию false),
 * при возврате на вкладку данные обновляются сразу.
 */
export const DASHBOARD_REFRESH_MS = 30_000;

/** Наибольшая страница listDevices (контракт, параметр limit). */
const DEVICE_PAGE = 200;

/**
 * Все устройства организации: listDevices по страницам до конца перечня.
 * Нужен и дашборду, и экранам устройств, правил и тревог (R0.9.5).
 */
export async function listAllDevices(orgId: string): Promise<Device[]> {
  const devices: Device[] = [];
  let cursor: string | undefined;
  for (;;) {
    const page = await unwrap(
      api.GET('/organizations/{orgId}/devices', { params: { path: { orgId }, query: { limit: DEVICE_PAGE, cursor } } }),
    );
    devices.push(...page.items);
    const next = page.nextCursor ?? undefined;
    // Курсор, не продвинувший перечень, — конец: дефект сервера не
    // зацикливает вкладку.
    if (next === undefined || next === cursor) return devices;
    cursor = next;
  }
}

async function fetchDashboard(orgId: string): Promise<DashboardRow[]> {
  const path = { orgId };
  const [devices, latest, status] = await Promise.all([
    listAllDevices(orgId),
    unwrap(api.GET('/organizations/{orgId}/telemetry/latest', { params: { path } })),
    unwrap(api.GET('/organizations/{orgId}/devices/status', { params: { path } })),
  ]);
  return mergeDashboard(devices, latest.items, status.items);
}

export function dashboardQueryKey(orgId: string) {
  return ['dashboard', orgId] as const;
}

export function useDashboard(orgId: string) {
  return useQuery({
    queryKey: dashboardQueryKey(orgId),
    queryFn: () => fetchDashboard(orgId),
    refetchInterval: DASHBOARD_REFRESH_MS,
  });
}
