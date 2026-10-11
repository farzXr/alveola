// Критичность (правила и тревоги) и состояние тревоги — цветные метки.
import { Badge } from '@mantine/core';
import { ALERT_STATES, type AlertState } from '../alerts.ts';
import { SEVERITIES, type Severity } from '../rules.ts';

export function SeverityBadge({ severity }: { severity: Severity }) {
  const view = SEVERITIES[severity];
  return (
    <Badge color={view.color} variant="light">
      {view.label}
    </Badge>
  );
}

export function AlertStateBadge({ state }: { state: AlertState }) {
  const view = ALERT_STATES[state];
  return (
    <Badge color={view.color} variant={state === 'firing' ? 'filled' : 'light'}>
      {view.label}
    </Badge>
  );
}
