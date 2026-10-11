// Журнал тревог (FR-31) с фильтрами по состоянию, площадке (FR-57,
// R1.3.12), устройству и периоду и подтверждением тревоги (US-602,
// FR-22a, FR-29).
//
// Кнопка «Подтвердить» — у активных тревог и только при праве
// device.acknowledge на устройство тревоги (владелец, администратор,
// оператор организации; дежурный и администратор площадки тревоги);
// наблюдатель видит журнал без неё.
import {
  Alert,
  Anchor,
  Button,
  Center,
  Checkbox,
  Group,
  Loader,
  NativeSelect,
  Paper,
  Stack,
  Table,
  Text,
  TextInput,
  Title,
} from '@mantine/core';
import { useState, type SubmitEvent } from 'react';
import { Link } from 'react-router';
import {
  ALERT_PERIODS,
  ALERT_STATES,
  DEFAULT_ALERT_FILTERS,
  RESOLUTIONS,
  acknowledgeError,
  describeAlert,
  useAcknowledgeAlert,
  useAlertJournal,
  type Alert as AlertItem,
  type AlertFilters,
  type AlertPeriod,
  type AlertState,
} from '../alerts.ts';
import { AlertStateBadge, SeverityBadge } from '../components/AlertBadges.tsx';
import { ErrorAlert } from '../components/ErrorAlert.tsx';
import { useDeviceRows } from '../devices.ts';
import { errorMessage } from '../errors.ts';
import { formatDateTime } from '../format.ts';
import { alertPath, devicePath } from '../paths.ts';
import { can, canSomewhere, useAccess } from '../permissions.ts';
import { useOrganizationId } from '../session.ts';
import { useSites } from '../sites.ts';

const UNBOUND_DEVICE = 'Отвязанное устройство';

/** Когда и чем закончилась тревога: подтверждение и закрытие с основанием. */
function StateDetails({ alert }: { alert: AlertItem }) {
  return (
    <Stack gap={2}>
      <AlertStateBadge state={alert.state} />
      {alert.acknowledgedAt && (
        <Text size="xs" c="dimmed">
          подтверждена {formatDateTime(alert.acknowledgedAt)}
        </Text>
      )}
      {alert.resolvedAt && (
        <Text size="xs" c="dimmed">
          закрыта {formatDateTime(alert.resolvedAt)}
          {alert.resolution ? `: ${RESOLUTIONS[alert.resolution]}` : ''}
        </Text>
      )}
    </Stack>
  );
}

function Filters({
  filters,
  onChange,
  devices,
  sites,
}: {
  filters: AlertFilters;
  onChange: (next: AlertFilters) => void;
  devices: { value: string; label: string }[];
  /** Площадки области действия; пусто — отбора по площадке нет. */
  sites: { value: string; label: string }[];
}) {
  const [period, setPeriod] = useState<AlertPeriod>('all');
  const [from, setFrom] = useState('');
  const [to, setTo] = useState('');
  const [rangeError, setRangeError] = useState<string | null>(null);

  // Окно «за последние N» отсчитывается в момент выбора (обработчик
  // события, а не отрисовка): конец открыт, и новые тревоги в журнал
  // попадают при автообновлении.
  const choosePeriod = (value: AlertPeriod) => {
    setPeriod(value);
    const seconds = ALERT_PERIODS[value].seconds;
    if (value === 'custom') return;
    onChange({
      ...filters,
      from: seconds === undefined ? undefined : new Date(Date.now() - seconds * 1000).toISOString(),
      to: undefined,
    });
  };

  const applyRange = (event: SubmitEvent<HTMLFormElement>) => {
    event.preventDefault();
    const start = from === '' ? undefined : new Date(from);
    const end = to === '' ? undefined : new Date(to);
    if (start === undefined && end === undefined) {
      setRangeError('Укажите начало, конец или обе границы');
      return;
    }
    if (start && end && start >= end) {
      setRangeError('Начало периода должно быть раньше конца');
      return;
    }
    setRangeError(null);
    onChange({ ...filters, from: start?.toISOString(), to: end?.toISOString() });
  };

  return (
    <Paper withBorder p="sm">
      <Stack gap="sm">
        <Group align="flex-end" gap="lg" wrap="wrap">
          <Checkbox.Group
            label="Состояние"
            value={filters.states}
            onChange={(value) => {
              onChange({ ...filters, states: value });
            }}
          >
            <Group gap="md" mt={6}>
              {(Object.keys(ALERT_STATES) as AlertState[]).map((state) => (
                <Checkbox key={state} value={state} label={ALERT_STATES[state].label} />
              ))}
            </Group>
          </Checkbox.Group>
          {sites.length > 0 && (
            <NativeSelect
              label="Площадка"
              data={[{ value: '', label: 'Все площадки' }, ...sites]}
              value={filters.siteId}
              onChange={(event) => {
                onChange({ ...filters, siteId: event.currentTarget.value });
              }}
            />
          )}
          <NativeSelect
            label="Устройство"
            data={[{ value: '', label: 'Все устройства' }, ...devices]}
            value={filters.deviceId}
            onChange={(event) => {
              onChange({ ...filters, deviceId: event.currentTarget.value });
            }}
          />
          <NativeSelect
            label="Период"
            data={(Object.keys(ALERT_PERIODS) as AlertPeriod[]).map((value) => ({
              value,
              label: ALERT_PERIODS[value].label,
            }))}
            value={period}
            onChange={(event) => {
              choosePeriod(event.currentTarget.value as AlertPeriod);
            }}
          />
        </Group>
        {period === 'custom' && (
          <form onSubmit={applyRange} noValidate>
            <Group align="flex-start" gap="sm">
              <TextInput
                type="datetime-local"
                label="С"
                value={from}
                onChange={(event) => {
                  setFrom(event.currentTarget.value);
                }}
              />
              <TextInput
                type="datetime-local"
                label="По"
                value={to}
                onChange={(event) => {
                  setTo(event.currentTarget.value);
                }}
                error={rangeError}
              />
              <Button type="submit" mt={25}>
                Показать
              </Button>
            </Group>
          </form>
        )}
        {filters.states.length === 0 && (
          <Text size="xs" c="dimmed">
            Состояние не выбрано — показаны тревоги во всех состояниях.
          </Text>
        )}
      </Stack>
    </Paper>
  );
}

export function AlertsPage() {
  const orgId = useOrganizationId();
  const access = useAccess();
  // Столбец действий — если хоть одну тревогу можно подтвердить.
  const canAcknowledge = canSomewhere(access, 'acknowledgeAlert');
  const [filters, setFilters] = useState<AlertFilters>(DEFAULT_ALERT_FILTERS);
  const devices = useDeviceRows(orgId);
  const sites = useSites(orgId);
  const journal = useAlertJournal(orgId, filters);
  const ack = useAcknowledgeAlert(orgId);

  const names = new Map(devices.data?.map((d) => [d.device.deviceId, d.name]));
  const options = devices.data?.map((d) => ({ value: d.device.deviceId, label: d.name })) ?? [];
  const siteOptions = sites.data?.map((site) => ({ value: site.siteId, label: site.name })) ?? [];
  const alerts = journal.data?.pages.flatMap((p) => p.items) ?? [];

  return (
    <Stack>
      <Group justify="space-between">
        <Title order={2}>Тревоги</Title>
        {journal.isFetching && !journal.isPending && <Loader size="sm" aria-label="Обновление журнала" />}
      </Group>
      <Filters filters={filters} onChange={setFilters} devices={options} sites={siteOptions} />

      {ack.isError && (
        <Alert color="red" title="Тревога не подтверждена" role="alert">
          {acknowledgeError(ack.error) ?? errorMessage(ack.error)}
        </Alert>
      )}
      {journal.isPending && (
        <Center p="xl">
          <Loader aria-label="Загрузка тревог" />
        </Center>
      )}
      {journal.isError && <ErrorAlert error={journal.error} title="Не удалось загрузить журнал" />}
      {journal.data && alerts.length === 0 && (
        <Paper withBorder p="xl">
          <Text c="dimmed">Тревог с такими условиями нет.</Text>
        </Paper>
      )}
      {alerts.length > 0 && (
        <Table.ScrollContainer minWidth={880}>
          <Table striped verticalSpacing="sm">
            <Table.Thead>
              <Table.Tr>
                <Table.Th>Сработала</Table.Th>
                <Table.Th>Устройство</Table.Th>
                <Table.Th>Событие</Table.Th>
                <Table.Th>Критичность</Table.Th>
                <Table.Th>Состояние</Table.Th>
                {canAcknowledge && <Table.Th aria-label="Действия" />}
              </Table.Tr>
            </Table.Thead>
            <Table.Tbody>
              {alerts.map((alert) => {
                const name = names.get(alert.deviceId);
                return (
                  <Table.Tr key={alert.id}>
                    <Table.Td>
                      {/* Тревогу отвязанного устройства карточкой не открыть
                          (404): ссылка — только у устройств организации. */}
                      {name === undefined ? (
                        formatDateTime(alert.triggeredAt)
                      ) : (
                        <Anchor component={Link} to={alertPath(alert.id)}>
                          {formatDateTime(alert.triggeredAt)}
                        </Anchor>
                      )}
                    </Table.Td>
                    <Table.Td>
                      {name === undefined ? (
                        // Пока перечень устройств грузится, отвязанным
                        // устройство не называется.
                        <Text c="dimmed">{devices.data ? UNBOUND_DEVICE : '…'}</Text>
                      ) : (
                        <Anchor component={Link} to={devicePath(alert.deviceId)}>
                          {name}
                        </Anchor>
                      )}
                    </Table.Td>
                    <Table.Td>{describeAlert(alert)}</Table.Td>
                    <Table.Td>
                      <SeverityBadge severity={alert.severity} />
                    </Table.Td>
                    <Table.Td>
                      <StateDetails alert={alert} />
                    </Table.Td>
                    {canAcknowledge && (
                      <Table.Td>
                        {alert.state === 'firing' && can(access, 'acknowledgeAlert', alert.siteId) && (
                          <Button
                            size="xs"
                            loading={ack.isPending && ack.variables === alert.id}
                            onClick={() => {
                              ack.mutate(alert.id);
                            }}
                          >
                            Подтвердить
                          </Button>
                        )}
                      </Table.Td>
                    )}
                  </Table.Tr>
                );
              })}
            </Table.Tbody>
          </Table>
        </Table.ScrollContainer>
      )}
      {journal.hasNextPage && (
        <Group justify="center">
          <Button variant="default" onClick={() => void journal.fetchNextPage()} loading={journal.isFetchingNextPage}>
            Показать ещё
          </Button>
        </Group>
      )}
    </Stack>
  );
}
