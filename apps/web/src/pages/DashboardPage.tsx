// Дашборд — основной экран продукта (US-901, US-905, FR-25a): текущие
// CO₂, температура, влажность и индекс по каждому устройству, состояние
// подключения, признак устаревания показания, число открытых тревог.
//
// Пользователю только с ролями на площадках сервер отдаёт устройства его
// площадок, без нераспределённых (US-904, FR-10a): экран показывает то,
// что пришло, и не предлагает ему привязку — она требует роли
// администратора организации.
import { Alert, Anchor, Badge, Button, Center, Group, Loader, Paper, Stack, Table, Text, Title } from '@mantine/core';
import { Link } from 'react-router';
import { AqiBadge } from '../components/AqiBadge.tsx';
import { ConnectivityBadge } from '../components/ConnectivityBadge.tsx';
import { ErrorAlert } from '../components/ErrorAlert.tsx';
import { useDashboard, type DashboardRow } from '../dashboard.ts';
import { errorMessage } from '../errors.ts';
import { formatDateTime, formatNumber, formatTime } from '../format.ts';
import { PATHS, devicePath } from '../paths.ts';
import { can, useAccess } from '../permissions.ts';
import { useOrganizationId } from '../session.ts';

const STALE_HINT = 'Показание старше трёх интервалов передачи: значение не отражает текущее состояние помещения';

/** Значение показания или прочерк, если метрики в показании нет. */
function Metric({ value, digits, dimmed }: { value: number | undefined; digits: number; dimmed: boolean }) {
  return <Text c={dimmed ? 'dimmed' : undefined}>{value === undefined ? '—' : formatNumber(value, digits)}</Text>;
}

function Row({ row }: { row: DashboardRow }) {
  const { device, reading } = row;
  // Устаревшее значение показывается, но приглушённо и с отметкой: без
  // признака дашборд выдавал бы его за текущее (схема LatestReading,
  // поле stale).
  const stale = reading?.stale === true;
  const alerts = reading?.activeAlertCount ?? 0;
  return (
    <Table.Tr>
      <Table.Td>
        <Anchor component={Link} to={devicePath(device.deviceId)} fw={500}>
          {row.name}
        </Anchor>
        {row.name !== device.serialNumber && (
          <Text size="xs" c="dimmed">
            {device.serialNumber}
          </Text>
        )}
      </Table.Td>
      <Table.Td>
        <ConnectivityBadge status={row.connectivity} />
      </Table.Td>
      {reading === undefined ? (
        <Table.Td colSpan={5}>
          <Text c="dimmed">Показаний ещё не было</Text>
        </Table.Td>
      ) : (
        <>
          <Table.Td>
            <Metric value={reading.co2Ppm} digits={0} dimmed={stale} />
          </Table.Td>
          <Table.Td>
            <Metric value={reading.temperatureC} digits={1} dimmed={stale} />
          </Table.Td>
          <Table.Td>
            <Metric value={reading.humidityPct} digits={0} dimmed={stale} />
          </Table.Td>
          <Table.Td>
            <AqiBadge aqi={reading.aqi} category={reading.aqiCategory} />
          </Table.Td>
          <Table.Td>
            <Group gap={6} wrap="nowrap">
              <Text size="sm" c={stale ? 'dimmed' : undefined}>
                {formatDateTime(reading.observedAt)}
              </Text>
              {stale && (
                <Badge color="orange" variant="outline" size="sm" title={STALE_HINT}>
                  устарело
                </Badge>
              )}
            </Group>
          </Table.Td>
        </>
      )}
      <Table.Td>
        {alerts > 0 ? (
          <Anchor component={Link} to={PATHS.alerts} aria-label={`Открытых тревог: ${alerts}`}>
            <Badge color="red">{alerts}</Badge>
          </Anchor>
        ) : (
          <Text c="dimmed">0</Text>
        )}
      </Table.Td>
    </Table.Tr>
  );
}

function EmptyState() {
  const access = useAccess();
  // Роль только на площадках: пусто именно на её площадках.
  if (access.orgRole === undefined) {
    return (
      <Paper withBorder p="xl">
        <Stack align="flex-start">
          <Text fw={500}>На ваших площадках пока нет устройств</Text>
          <Text size="sm" c="dimmed">
            Устройства закрепляет за площадками владелец или администратор организации — их показания появятся здесь.
          </Text>
        </Stack>
      </Paper>
    );
  }
  const canBind = can(access, 'bindDevice');
  return (
    <Paper withBorder p="xl">
      <Stack align="flex-start">
        <Text fw={500}>В организации пока нет устройств</Text>
        <Text size="sm" c="dimmed">
          {canBind
            ? 'Привяжите устройство по серийному номеру и коду с наклейки на корпусе — его показания появятся здесь.'
            : 'Привязать устройство может владелец или администратор организации — его показания появятся здесь.'}
        </Text>
        {canBind && (
          <Button component={Link} to={PATHS.bindDevice}>
            Привязать устройство
          </Button>
        )}
      </Stack>
    </Paper>
  );
}

export function DashboardPage() {
  const orgId = useOrganizationId();
  const dashboard = useDashboard(orgId);

  const header = (
    <Group justify="space-between" mb="md">
      <Title order={2}>Дашборд</Title>
      {dashboard.data && (
        <Group gap="sm">
          <Text size="sm" c="dimmed">
            Обновлено в {formatTime(dashboard.dataUpdatedAt)}
          </Text>
          <Button variant="default" size="xs" onClick={() => void dashboard.refetch()} loading={dashboard.isFetching}>
            Обновить
          </Button>
        </Group>
      )}
    </Group>
  );

  if (dashboard.isPending) {
    return (
      <>
        {header}
        <Center p="xl">
          <Loader aria-label="Загрузка показаний" />
        </Center>
      </>
    );
  }

  if (dashboard.isError && dashboard.data === undefined) {
    return (
      <>
        {header}
        <Stack align="flex-start">
          <ErrorAlert error={dashboard.error} title="Не удалось загрузить показания" />
          <Button onClick={() => void dashboard.refetch()} loading={dashboard.isFetching}>
            Повторить
          </Button>
        </Stack>
      </>
    );
  }

  const rows = dashboard.data;
  return (
    <>
      {header}
      {/* Фоновое обновление не удалось, но прежние данные есть: они
          остаются на экране с пометкой, с какого они времени. */}
      {dashboard.isError && (
        <Alert color="yellow" mb="md" title="Данные не обновились">
          {errorMessage(dashboard.error)} Показаны данные на {formatTime(dashboard.dataUpdatedAt)}.
        </Alert>
      )}
      {rows.length === 0 ? (
        <EmptyState />
      ) : (
        <Table.ScrollContainer minWidth={960}>
          <Table striped highlightOnHover verticalSpacing="sm">
            <Table.Thead>
              <Table.Tr>
                <Table.Th>Устройство</Table.Th>
                <Table.Th>Связь</Table.Th>
                <Table.Th>CO₂, ppm</Table.Th>
                <Table.Th>Температура, °C</Table.Th>
                <Table.Th>Влажность, %</Table.Th>
                <Table.Th>Индекс качества воздуха</Table.Th>
                <Table.Th>Показание</Table.Th>
                <Table.Th>Тревоги</Table.Th>
              </Table.Tr>
            </Table.Thead>
            <Table.Tbody>
              {rows.map((row) => (
                <Row key={row.device.deviceId} row={row} />
              ))}
            </Table.Tbody>
          </Table>
        </Table.ScrollContainer>
      )}
    </>
  );
}
