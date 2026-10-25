// Запросы экранов приложения (TanStack Query, как у веб-клиента):
// текущий пользователь, дашборд, история устройства, тревоги и их
// подтверждение. Функции запросов — обычные async-функции от клиента API
// (проверяются тестами с подменённым fetch), хуки — тонкие обёртки.
//
// Набор функций — то, что 13a, раздел 9.3, называет функциями мобильного
// клиента: просмотр текущих показателей, просмотр истории, получение
// оповещения, подтверждение тревоги.
import { unwrap, type ApiClient, type Schema } from '@alveola/api-client';
import { mergeDashboard, type DashboardRow, type Device } from '@alveola/domain';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useServices } from './services.tsx';

export type CurrentUser = Schema<'CurrentUser'>;
export type Alert = Schema<'Alert'>;
export type AggregatePoint = Schema<'AggregatePoint'>;

/**
 * Период автообновления дашборда и тревог — как у веб-клиента (R0.9.3):
 * устройство передаёт показание раз в 30 с (FR-18), чаще опрашивать
 * бессмысленно. Приложение в фоне не опрашивает (TanStack Query следит за
 * AppState через focusManager, App.tsx).
 */
export const REFRESH_MS = 30_000;

/** Наибольшая страница перечня (параметр limit контракта). */
const PAGE = 200;

export async function fetchMe(api: ApiClient): Promise<CurrentUser> {
  return unwrap(api.GET('/me'));
}

/** Все устройства организации по страницам. */
export async function listAllDevices(api: ApiClient, orgId: string): Promise<Device[]> {
  const devices: Device[] = [];
  let cursor: string | undefined;
  for (;;) {
    const page = await unwrap(
      api.GET('/organizations/{orgId}/devices', { params: { path: { orgId }, query: { limit: PAGE, cursor } } }),
    );
    devices.push(...page.items);
    const next = page.nextCursor ?? undefined;
    // Курсор, не продвинувший перечень, — конец перечня.
    if (next === undefined || next === cursor) return devices;
    cursor = next;
  }
}

export async function fetchDashboard(api: ApiClient, orgId: string): Promise<DashboardRow[]> {
  const path = { orgId };
  const [devices, latest, status] = await Promise.all([
    listAllDevices(api, orgId),
    unwrap(api.GET('/organizations/{orgId}/telemetry/latest', { params: { path } })),
    unwrap(api.GET('/organizations/{orgId}/devices/status', { params: { path } })),
  ]);
  return mergeDashboard(devices, latest.items, status.items);
}

/** Окно истории на экране устройства — сутки по часам: 24 точки, без выбора разрешения. */
export const HISTORY_WINDOW_MS = 24 * 3600 * 1000;

/**
 * История устройства за последние сутки, по часам (среднее и максимум).
 * Разрешение hour допускает окно в сутки при любом сроке хранения
 * (контракт: окно шире допустимого — 400, R0.6.6), поэтому повторного
 * запроса с другим разрешением не бывает.
 */
export async function fetchHistory(api: ApiClient, orgId: string, deviceId: string, now: number): Promise<AggregatePoint[]> {
  const history = await unwrap(
    api.GET('/organizations/{orgId}/devices/{deviceId}/telemetry/history', {
      params: {
        path: { orgId, deviceId },
        query: { from: new Date(now - HISTORY_WINDOW_MS).toISOString(), to: new Date(now).toISOString(), resolution: 'hour' },
      },
    }),
  );
  // При resolution = hour точки — агрегаты (AggregatePoint), у них есть samples.
  return history.points.filter((p): p is AggregatePoint => 'samples' in p);
}

/** Открытые тревоги (активные и подтверждённые), новые первыми — то, с чем работает дежурный. */
export async function fetchOpenAlerts(api: ApiClient, orgId: string): Promise<Alert[]> {
  const page = await unwrap(
    api.GET('/organizations/{orgId}/alerts', {
      params: { path: { orgId }, query: { state: ['firing', 'acknowledged'], limit: 50 } },
    }),
  );
  return page.items;
}

export async function fetchAlert(api: ApiClient, orgId: string, alertId: string): Promise<Alert> {
  return unwrap(api.GET('/organizations/{orgId}/alerts/{alertId}', { params: { path: { orgId, alertId } } }));
}

export async function acknowledgeAlert(api: ApiClient, orgId: string, alertId: string): Promise<Alert> {
  return unwrap(api.POST('/organizations/{orgId}/alerts/{alertId}/ack', { params: { path: { orgId, alertId } } }));
}

// --- Хуки экранов ---------------------------------------------------------

export function useMe() {
  const { api } = useServices();
  return useQuery({ queryKey: ['me'], queryFn: () => fetchMe(api) });
}

export function useDashboard(orgId: string) {
  const { api } = useServices();
  return useQuery({ queryKey: ['dashboard', orgId], queryFn: () => fetchDashboard(api, orgId), refetchInterval: REFRESH_MS });
}

export function useHistory(orgId: string, deviceId: string) {
  const { api } = useServices();
  return useQuery({ queryKey: ['history', orgId, deviceId], queryFn: () => fetchHistory(api, orgId, deviceId, Date.now()) });
}

export function useOpenAlerts(orgId: string) {
  const { api } = useServices();
  return useQuery({ queryKey: ['alerts', orgId], queryFn: () => fetchOpenAlerts(api, orgId), refetchInterval: REFRESH_MS });
}

export function useAlert(orgId: string, alertId: string) {
  const { api } = useServices();
  return useQuery({ queryKey: ['alert', orgId, alertId], queryFn: () => fetchAlert(api, orgId, alertId) });
}

/** Подтверждение тревоги (US-602): после него — свежие карточка, перечень и дашборд. */
export function useAcknowledge(orgId: string) {
  const { api } = useServices();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (alertId: string) => acknowledgeAlert(api, orgId, alertId),
    onSuccess: async (alert) => {
      qc.setQueryData(['alert', orgId, alert.id], alert);
      await Promise.all([
        qc.invalidateQueries({ queryKey: ['alerts', orgId] }),
        qc.invalidateQueries({ queryKey: ['dashboard', orgId] }),
      ]);
    },
  });
}
