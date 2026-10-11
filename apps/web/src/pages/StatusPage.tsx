// Страница состояния платформы (US-803, FR-36): состояние, фактическая
// доступность за 30 суток, окно планового обслуживания и инциденты —
// открытые и завершённые за неделю. Доступна без входа (вне RequireAuth):
// по ней клиент отличает проблему на своей стороне от проблемы платформы.
import { Alert, Anchor, Badge, Card, Group, Loader, Stack, Text, Title } from '@mantine/core';
import { Link } from 'react-router';
import { ErrorAlert } from '../components/ErrorAlert.tsx';
import { formatDateTime } from '../format.ts';
import { PATHS } from '../paths.ts';
import {
  formatAvailability,
  INCIDENT_SEVERITIES,
  PLATFORM_STATES,
  usePlatformStatus,
  type PlatformIncident,
} from '../platformStatus.ts';

function IncidentCard({ incident }: { incident: PlatformIncident }) {
  const severity = INCIDENT_SEVERITIES[incident.severity];
  return (
    <Card withBorder padding="sm" aria-label={`Инцидент от ${formatDateTime(incident.startedAt)}`}>
      <Group justify="space-between" wrap="nowrap" align="flex-start">
        <Text>{incident.summary}</Text>
        <Badge color={severity.color} variant="light">
          {severity.label}
        </Badge>
      </Group>
      <Text size="sm" c="dimmed" mt={4}>
        Начало: {formatDateTime(incident.startedAt)}
        {incident.resolvedAt ? ` · завершён: ${formatDateTime(incident.resolvedAt)}` : ' · продолжается'}
      </Text>
    </Card>
  );
}

export function StatusPage() {
  const status = usePlatformStatus();

  return (
    <Stack maw={760} mx="auto" p="md" gap="lg">
      <Group justify="space-between">
        <Title order={2}>Состояние платформы Alveola</Title>
        <Anchor component={Link} to={PATHS.dashboard} size="sm">
          В приложение
        </Anchor>
      </Group>
      {status.isPending && <Loader aria-label="Загрузка" />}
      {status.isError && <ErrorAlert error={status.error} title="Сводка недоступна" />}
      {status.data && <StatusContent status={status.data} />}
    </Stack>
  );
}

function StatusContent({ status }: { status: NonNullable<ReturnType<typeof usePlatformStatus>['data']> }) {
  const state = PLATFORM_STATES[status.state];
  const open = status.incidents.filter((i) => !i.resolvedAt);
  const resolved = status.incidents.filter((i) => i.resolvedAt);
  const window = status.maintenanceWindow;

  return (
    <>
      <Card withBorder padding="lg">
        <Group justify="space-between">
          <Badge size="xl" color={state.color} aria-label="Состояние">
            {state.label}
          </Badge>
          <Stack gap={0} align="flex-end">
            <Text size="xl" fw={600} aria-label="Доступность за 30 дней">
              {formatAvailability(status.availability30d)}
            </Text>
            <Text size="sm" c="dimmed">
              доступность за 30 дней
            </Text>
          </Stack>
        </Group>
      </Card>

      {window && (
        <Alert color="blue" title="Плановое обслуживание">
          <Text size="sm">
            {formatDateTime(window.from)} — {formatDateTime(window.to)}. {window.description}
          </Text>
          <Text size="sm" mt={4}>
            {window.criticalDeliveryPreserved
              ? 'Критические оповещения доставляются в течение всего окна.'
              : 'Во время окна доставка критических оповещений может задерживаться.'}
          </Text>
        </Alert>
      )}

      <Stack gap="sm">
        <Title order={4}>Открытые инциденты</Title>
        {open.length === 0 ? (
          <Text c="dimmed">Открытых инцидентов нет.</Text>
        ) : (
          open.map((incident) => <IncidentCard key={incident.id} incident={incident} />)
        )}
      </Stack>

      {resolved.length > 0 && (
        <Stack gap="sm">
          <Title order={4}>Завершённые за неделю</Title>
          {resolved.map((incident) => (
            <IncidentCard key={incident.id} incident={incident} />
          ))}
        </Stack>
      )}

      {status.dashboardUrl && (
        <Anchor href={status.dashboardUrl} target="_blank" rel="noreferrer" size="sm">
          Подробные показатели
        </Anchor>
      )}
    </>
  );
}
