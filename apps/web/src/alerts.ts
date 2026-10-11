// Журнал тревог (FR-31), карточка тревоги, подтверждение (US-602,
// FR-22a, FR-29) и ручное закрытие (US-506, FR-22d).
//
// Правила контракта и сервера (R0.7.2, R0.7.5), на которые опирается
// экран:
//   - listAlerts — новые первыми; state — массив состояний; интервал
//     срабатывания [from, to); постранично по nextCursor;
//   - acknowledgeAlert: повторное подтверждение — 200 с той же тревогой,
//     закрытая тревога — 409, роль без права device.acknowledge
//     (наблюдатель) — 403;
//   - resolveAlert (R1.6.1): комментарий обязателен (3–500 символов,
//     иначе 422 с полем /comment), закрытая тревога — 409, право — то же
//     device.acknowledge; закрывший и комментарий — resolvedByUserId и
//     resolutionComment тревоги;
//   - тревога о потере связи (kind deviceOffline) — без правила, метрики,
//     значения и порога; offlineReason notReturnedAfterMaintenance —
//     устройство отключилось штатно (перезагрузка, обновление прошивки) и
//     не вернулось за 10 минут (R1.2.5);
//   - доступ следует за устройством: тревогу устройства, отвязанного от
//     организации, карточкой не открыть (404), она остаётся в журнале;
//   - siteIds — отбор по площадке тревоги (Alert.siteId, FR-57); носителю
//     роли площадки сервер сужает журнал до его площадок сам, а
//     нераспределённые устройства ему не видны (R1.3.7). Право на
//     подтверждение — device.acknowledge на устройство тревоги: роли
//     организации operate и выше либо дежурный и администратор площадки.
import { ApiError, unwrap, type Schema } from '@alveola/api-client';
import { keepPreviousData, useInfiniteQuery, useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api } from './api.ts';
import { dashboardQueryKey } from './dashboard.ts';
import { formatNumber } from './format.ts';
import { METRICS } from './history.ts';
import { formatMetricValue } from './rules.ts';

export type Alert = Schema<'Alert'>;
export type AlertState = Alert['state'];
export type AlertResolution = NonNullable<Alert['resolution']>;

export const ALERT_STATES: Record<AlertState, { label: string; color: string }> = {
  firing: { label: 'Активна', color: 'red' },
  acknowledged: { label: 'Подтверждена', color: 'yellow' },
  resolved: { label: 'Закрыта', color: 'gray' },
};

/** Основание закрытия тревоги (Alert.resolution). */
export const RESOLUTIONS: Record<AlertResolution, string> = {
  recoveryConfirmed: 'показатель вернулся к норме',
  manual: 'закрыта вручную',
  deviceOnline: 'связь восстановлена',
  deviceUnbound: 'устройство отвязано',
  ruleDeleted: 'правило удалено',
};

/**
 * Что произошло, одной строкой. Порог тревоги — снимок на момент
 * срабатывания (правило могли изменить), значение — float32 показания,
 * округлённое до точности показателя. Знак сравнения в тревоге не
 * хранится: пишется «порог», а не условие.
 */
export function describeAlert(alert: Alert): string {
  if (alert.kind === 'deviceOffline') {
    return alert.offlineReason === 'notReturnedAfterMaintenance'
      ? 'Устройство не вернулось после перезагрузки или обновления'
      : 'Нет связи с устройством';
  }
  if (alert.metric == null) return 'Нарушение порогового правила';
  const { label, unit, digits } = METRICS[alert.metric];
  const value = alert.value == null ? '' : ` ${formatNumber(alert.value, digits)}${unit === '' ? '' : ` ${unit}`}`;
  const threshold = alert.threshold == null ? '' : `, порог ${formatMetricValue(alert.metric, alert.threshold)}`;
  return `${label}${value}${threshold}`;
}

// --- Фильтры журнала -------------------------------------------------------

/** Готовые периоды журнала; «Свой» — поля начала и конца. */
export const ALERT_PERIODS = {
  all: { label: 'За всё время', seconds: undefined },
  '24h': { label: 'За 24 ч', seconds: 86_400 },
  '7d': { label: 'За 7 сут', seconds: 7 * 86_400 },
  '30d': { label: 'За 30 сут', seconds: 30 * 86_400 },
  custom: { label: 'Свой период', seconds: undefined },
} as const;

export type AlertPeriod = keyof typeof ALERT_PERIODS;

export interface AlertFilters {
  /** Пусто — все состояния (параметр state не передаётся). */
  states: AlertState[];
  /** Пусто — все устройства. */
  deviceId: string;
  /** Пусто — все площадки области действия (параметр siteIds не передаётся). */
  siteId: string;
  /** Начало и конец интервала срабатывания, ISO 8601; undefined — без границы. */
  from?: string;
  to?: string;
}

/**
 * Журнал по умолчанию — открытые тревоги (активные и подтверждённые, но не
 * закрытые): с ними работает оператор, и именно их число дашборд
 * показывает в колонке «Тревоги» (R0.9.3).
 */
export const DEFAULT_ALERT_FILTERS: AlertFilters = { states: ['firing', 'acknowledged'], deviceId: '', siteId: '' };

/** Записей журнала на страницу (контракт, параметр limit — по умолчанию 50). */
export const ALERT_PAGE = 50;

/**
 * Период автообновления журнала — тот же, что у дашборда (R0.9.3):
 * оператор держит журнал открытым и должен видеть новые тревоги без
 * перезагрузки страницы.
 */
export const ALERTS_REFRESH_MS = 30_000;

/**
 * Параметры запроса listAlerts из фильтров журнала. Площадка в отборе —
 * одна: siteIds из одного элемента одинаков в форме explode: false
 * контракта (siteIds=a,b) и в форме openapi-fetch по умолчанию
 * (siteIds=a&siteIds=b), поэтому своя сериализация не нужна.
 */
export function alertQuery(filters: AlertFilters, cursor: string | undefined) {
  return {
    state: filters.states.length > 0 ? filters.states : undefined,
    deviceId: filters.deviceId === '' ? undefined : filters.deviceId,
    siteIds: filters.siteId === '' ? undefined : [filters.siteId],
    from: filters.from,
    to: filters.to,
    limit: ALERT_PAGE,
    cursor,
  };
}

export function alertsQueryKey(orgId: string, filters?: AlertFilters) {
  return filters === undefined ? (['alerts', orgId] as const) : (['alerts', orgId, filters] as const);
}

/** Журнал тревог по страницам: «Показать ещё» запрашивает следующую по nextCursor. */
export function useAlertJournal(orgId: string, filters: AlertFilters) {
  return useInfiniteQuery({
    queryKey: alertsQueryKey(orgId, filters),
    queryFn: ({ pageParam }) =>
      unwrap(api.GET('/organizations/{orgId}/alerts', { params: { path: { orgId }, query: alertQuery(filters, pageParam) } })),
    initialPageParam: undefined as string | undefined,
    // Курсор, не продвинувший журнал, — конец: дефект сервера не
    // зацикливает «Показать ещё».
    getNextPageParam: (last, _pages, current) => {
      const next = last.nextCursor ?? undefined;
      return next === current ? undefined : next;
    },
    // При смене фильтра прежние строки остаются на экране до ответа.
    placeholderData: keepPreviousData,
    refetchInterval: ALERTS_REFRESH_MS,
  });
}

export function alertQueryKey(orgId: string, alertId: string) {
  return ['alerts', orgId, 'card', alertId] as const;
}

/** Карточка тревоги (getAlert). */
export function useAlert(orgId: string, alertId: string) {
  return useQuery({
    queryKey: alertQueryKey(orgId, alertId),
    queryFn: () => unwrap(api.GET('/organizations/{orgId}/alerts/{alertId}', { params: { path: { orgId, alertId } } })),
  });
}

/**
 * Подтверждение тревоги. Подтверждённая тревога сразу попадает в
 * карточку; журнал и дашборд перечитываются и после отказа: 409 значит,
 * что тревога уже закрыта, и строка с кнопкой «Подтвердить» устарела.
 */
export function useAcknowledgeAlert(orgId: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (alertId: string) =>
      unwrap(api.POST('/organizations/{orgId}/alerts/{alertId}/ack', { params: { path: { orgId, alertId } } })),
    onSuccess: (alert) => {
      queryClient.setQueryData(alertQueryKey(orgId, alert.id), alert);
    },
    onSettled: () => {
      void queryClient.invalidateQueries({ queryKey: alertsQueryKey(orgId) });
      void queryClient.invalidateQueries({ queryKey: dashboardQueryKey(orgId) });
    },
  });
}

/** Сообщение об отказе подтверждения: 409 и 403 — своими словами, прочее — detail. */
export function acknowledgeError(error: unknown): string | undefined {
  if (!(error instanceof ApiError)) return undefined;
  if (error.status === 409) return 'Тревога уже закрыта — подтверждать нечего. Журнал обновлён.';
  if (error.status === 403) {
    return (
      'Подтверждать тревоги могут владелец, администраторы и операторы организации, а также дежурные и ' +
      'администраторы площадки тревоги.'
    );
  }
  return undefined;
}

/** Пределы длины комментария ручного закрытия (resolveAlert: comment). */
export const RESOLUTION_COMMENT_MIN = 3;
export const RESOLUTION_COMMENT_MAX = 500;

/**
 * Ручное закрытие тревоги с комментарием. Как у подтверждения: закрытая
 * тревога сразу попадает в карточку, журнал и дашборд перечитываются и
 * после отказа.
 */
export function useResolveAlert(orgId: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ alertId, comment }: { alertId: string; comment: string }) =>
      unwrap(
        api.POST('/organizations/{orgId}/alerts/{alertId}/resolve', {
          params: { path: { orgId, alertId } },
          body: { comment },
        }),
      ),
    onSuccess: (alert) => {
      queryClient.setQueryData(alertQueryKey(orgId, alert.id), alert);
    },
    onSettled: () => {
      void queryClient.invalidateQueries({ queryKey: alertsQueryKey(orgId) });
      void queryClient.invalidateQueries({ queryKey: dashboardQueryKey(orgId) });
    },
  });
}

/** Сообщение об отказе ручного закрытия: 409 и 403 — своими словами, прочее — detail. */
export function resolveError(error: unknown): string | undefined {
  if (!(error instanceof ApiError)) return undefined;
  if (error.status === 409) return 'Тревога уже закрыта. Журнал обновлён.';
  if (error.status === 403) {
    return (
      'Закрывать тревоги вручную могут владелец, администраторы и операторы организации, а также дежурные и ' +
      'администраторы площадки тревоги.'
    );
  }
  return undefined;
}
