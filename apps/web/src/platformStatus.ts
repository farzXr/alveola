// Сводка состояния платформы (US-803, FR-36; GET /status, R1.7.2):
// одинакова для всех организаций (BR-21) и доступна без входа — клиент,
// у которого не работает вход, должен узнать, что проблема на стороне
// платформы.
import { unwrap, type Schema } from '@alveola/api-client';
import { useQuery } from '@tanstack/react-query';
import { api } from './api.ts';
import { formatNumber } from './format.ts';

export type PlatformStatus = Schema<'PlatformStatus'>;
export type PlatformState = PlatformStatus['state'];
export type PlatformIncident = PlatformStatus['incidents'][number];
export type IncidentSeverity = PlatformIncident['severity'];

/** Состояния платформы: подпись и цвет Mantine. */
export const PLATFORM_STATES: Record<PlatformState, { label: string; color: string }> = {
  operational: { label: 'Работает штатно', color: 'green' },
  degraded: { label: 'Работает с деградацией', color: 'yellow' },
  majorOutage: { label: 'Недоступна', color: 'red' },
  maintenance: { label: 'Плановое обслуживание', color: 'blue' },
};

/** Уровни серьёзности инцидента (04-sla.md, раздел 4.1). */
export const INCIDENT_SEVERITIES: Record<IncidentSeverity, { label: string; color: string }> = {
  sev1: { label: 'Критический', color: 'red' },
  sev2: { label: 'Существенный', color: 'orange' },
  sev3: { label: 'Незначительный', color: 'gray' },
};

/**
 * Доступность в процентах с тремя знаками: 0,99954 → «99,954 %». Сотые
 * доли процента различают 43 минуты и 4 минуты простоя за 30 суток —
 * округление до целых показало бы «100 %» и там, и там.
 */
export function formatAvailability(share: number): string {
  return `${formatNumber(share * 100, 3)} %`;
}

/**
 * Сводка состояния. Страница опрашивает её раз в 5 минут: операция
 * анонимная, и её предел частоты — общее ведро анонимных путей адреса
 * (10 запросов в минуту, R1.3.11), которое делят все сотрудники офиса за
 * одним адресом, в том числе при входе.
 */
export function usePlatformStatus() {
  return useQuery({
    queryKey: ['platform-status'],
    queryFn: () => unwrap(api.GET('/status')),
    staleTime: 60_000,
    refetchInterval: 300_000,
  });
}
