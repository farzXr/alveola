// Использование ресурсов относительно пределов тарифа (US-202, US-214,
// FR-11, FR-11a, FR-12).
//
// getUsage (право organization.view — видят все роли) отдаёт счётчики и
// пределы, а warnings — ресурсы, достигшие 80 % предела (14-pricing-
// model.md, раздел 4): exhausted — предел достигнут, добавление нового
// отклоняется (429 quota-exceeded); иначе — предупреждение «80 %
// лимита». Порог считает сервер: клиент показывает warnings, а не
// пересчитывает долю сам, — так экран и отказ 429 не расходятся.
//
// userCount — занятые места: участники и действующие приглашения (то же,
// что сверяется с пределом при приглашении); pendingInvitationCount —
// приглашения среди них.
import { unwrap, type Schema } from '@alveola/api-client';
import { useQuery } from '@tanstack/react-query';
import { api } from './api.ts';

export type UsageReport = Schema<'UsageReport'>;
export type UsageWarning = Schema<'UsageWarning'>;
export type UsageResource = UsageWarning['resource'];
export type Plan = NonNullable<UsageReport['plan']>;

/** Тарифы (14-pricing-model.md). */
export const PLANS: Record<Plan, string> = {
  trial: 'Пробный',
  basic: 'Basic',
  pro: 'Pro',
  enterprise: 'Enterprise',
};

export const USAGE_RESOURCES: Record<UsageResource, string> = {
  devices: 'Устройства',
  users: 'Пользователи',
  sites: 'Площадки',
};

export interface UsageRow {
  resource: UsageResource;
  label: string;
  current: number;
  limit: number;
  /** Пояснение под счётчиком: из чего складывается число. */
  note?: string;
  /** Предупреждение сервера: 80 % предела или предел достигнут. */
  warning?: UsageWarning;
}

/** Строки использования: устройства, пользователи (с приглашениями), площадки. */
export function usageRows(report: UsageReport): UsageRow[] {
  const warningOf = new Map(report.warnings.map((w) => [w.resource, w]));
  const invited = report.pendingInvitationCount ?? 0;
  const rows: Omit<UsageRow, 'label' | 'warning'>[] = [
    { resource: 'devices', current: report.deviceCount, limit: report.deviceLimit },
    {
      resource: 'users',
      current: report.userCount,
      limit: report.userLimit,
      note: invited > 0 ? `участники и приглашения, ожидающие ответа (${invited})` : 'участники организации',
    },
    { resource: 'sites', current: report.siteCount, limit: report.siteLimit },
  ];
  return rows.map((row) => ({ ...row, label: USAGE_RESOURCES[row.resource], warning: warningOf.get(row.resource) }));
}

/** Доля предела в процентах для полосы: 0–100, предел 0 — полная полоса при любом использовании. */
export function usagePercent(current: number, limit: number): number {
  if (limit <= 0) return current > 0 ? 100 : 0;
  return Math.min(100, Math.round((current / limit) * 100));
}

/**
 * Текст предупреждения (US-202: «предупреждение „80 % лимита“»; US-214:
 * «интерфейс показывает достижение предела»). Доля — из warnings
 * (utilization), с округлением вниз: 79,9 % — ещё не 80.
 */
export function warningText(warning: UsageWarning): string {
  if (warning.exhausted) {
    return `Достигнут предел тарифа: ${warning.current} из ${warning.limit}. Добавить новое нельзя — освободите место или смените тариф.`;
  }
  return `Использовано ${Math.floor(warning.utilization * 100)} % лимита: ${warning.current} из ${warning.limit}.`;
}

export function usageQueryKey(orgId: string) {
  return ['usage', orgId] as const;
}

export function useUsage(orgId: string) {
  return useQuery({
    queryKey: usageQueryKey(orgId),
    queryFn: () => unwrap(api.GET('/organizations/{orgId}/usage', { params: { path: { orgId } } })),
  });
}
