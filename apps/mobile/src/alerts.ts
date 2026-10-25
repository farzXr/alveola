// Подписи тревог (FR-31, US-602): состояние, важность и что произошло —
// одной строкой, как в журнале тревог веб-клиента (apps/web/src/alerts.ts).
import { METRICS, formatMetric } from '@alveola/domain';
import type { Alert } from './data.ts';

export const ALERT_STATES: Record<Alert['state'], string> = {
  firing: 'Активна',
  acknowledged: 'Подтверждена',
  resolved: 'Закрыта',
};

export const SEVERITIES: Record<Alert['severity'], string> = {
  info: 'Информация',
  warning: 'Предупреждение',
  critical: 'Критическая',
};

/**
 * Что произошло. Порог — снимок на момент срабатывания; знак сравнения в
 * тревоге не хранится, поэтому «порог», а не условие.
 */
export function describeAlert(alert: Alert): string {
  if (alert.kind === 'deviceOffline') {
    return alert.offlineReason === 'notReturnedAfterMaintenance'
      ? 'Устройство не вернулось после перезагрузки или обновления'
      : 'Нет связи с устройством';
  }
  if (alert.metric == null) return 'Нарушение порогового правила';
  const metric = alert.metric;
  const { label } = METRICS[metric];
  const value = alert.value == null ? '' : ` ${formatMetric(metric, alert.value)}`;
  const threshold = alert.threshold == null ? '' : `, порог ${formatMetric(metric, alert.threshold)}`;
  return `${label}${value}${threshold}`;
}
