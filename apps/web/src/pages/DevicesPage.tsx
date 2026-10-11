// Устройства организации (US-302, US-306, US-206): перечень с состоянием
// подключения и площадкой, отбор по площадке, переход к привязке,
// закрепление за площадкой и отвязка с подтверждением.
//
// «Привязать устройство» видна владельцу и администраторам организации
// (organization.administer). «Площадка» и «Отвязать» — по праву
// device.manage на устройство строки: роли организации — у всех
// устройств, администратору площадки — у устройств его площадки (FR-56).
// Пользователь только с ролями на площадках видит лишь устройства своих
// площадок: перечень сужает сервер (FR-10a).
import { Anchor, Button, Center, Group, Loader, NativeSelect, Paper, Stack, Table, Text, Title } from '@mantine/core';
import { useState } from 'react';
import { Link } from 'react-router';
import { ConnectivityBadge } from '../components/ConnectivityBadge.tsx';
import { ErrorAlert } from '../components/ErrorAlert.tsx';
import { PlaceDeviceDialog } from '../components/PlaceDeviceDialog.tsx';
import { UnbindDialog } from '../components/UnbindDialog.tsx';
import { useDeviceRows, type DeviceRow } from '../devices.ts';
import { formatDateTime } from '../format.ts';
import { PATHS, devicePath } from '../paths.ts';
import { can, canSomewhere, useAccess } from '../permissions.ts';
import { useOrganizationId } from '../session.ts';
import { siteLabel, siteNames, useSites } from '../sites.ts';

/** Отбор по площадке: '' — все, UNASSIGNED — нераспределённые, иначе идентификатор площадки. */
const ALL = '';
const UNASSIGNED = 'unassigned';

function matches(row: DeviceRow, filter: string): boolean {
  if (filter === ALL) return true;
  if (filter === UNASSIGNED) return row.device.siteId === null;
  return row.device.siteId === filter;
}

/** Пустой перечень: роли площадки — пусто на её площадках; роли организации — в организации. */
function emptyText(orgWide: boolean, canBind: boolean): string {
  if (!orgWide) {
    return (
      'На ваших площадках пока нет устройств. Привязывает устройства и закрепляет их за площадками владелец или ' +
      'администратор организации.'
    );
  }
  return canBind
    ? 'В организации пока нет устройств. Привяжите устройство по серийному номеру и коду с наклейки на корпусе.'
    : 'В организации пока нет устройств. Привязать устройство может владелец или администратор организации.';
}

type Dialog = { kind: 'unbind'; row: DeviceRow } | { kind: 'place'; row: DeviceRow };

export function DevicesPage() {
  const orgId = useOrganizationId();
  const access = useAccess();
  const canBind = can(access, 'bindDevice');
  const actions = canSomewhere(access, 'unbindDevice') || canSomewhere(access, 'placeDevice');
  const rows = useDeviceRows(orgId);
  const sites = useSites(orgId);
  const names = siteNames(sites.data);
  const [filter, setFilter] = useState(ALL);
  // Строка сохраняется целиком: после отвязки перечень перезагружается
  // без устройства, а окно с новым кодом должно остаться. opened отделён
  // от строки, чтобы содержимое не исчезало, пока окно гаснет; session —
  // ключ окна: каждое открытие — новый экземпляр с чистым состоянием.
  const [dialog, setDialog] = useState<Dialog | null>(null);
  const [opened, setOpened] = useState(false);
  const [session, setSession] = useState(0);
  const open = (next: Dialog) => {
    setDialog(next);
    setSession((n) => n + 1);
    setOpened(true);
  };
  const close = () => {
    setOpened(false);
  };

  const shown = rows.data?.filter((row) => matches(row, filter));
  const hasSites = (sites.data?.length ?? 0) > 0;
  // Нераспределённые устройства видны только ролям организации (FR-10a):
  // носителю роли площадки отбор «Не закреплено» всегда пуст.
  const filterOptions = [
    { value: ALL, label: 'Все площадки' },
    ...(sites.data ?? []).map((site) => ({ value: site.siteId, label: site.name })),
    ...(access.orgRole === undefined ? [] : [{ value: UNASSIGNED, label: 'Не закреплено' }]),
  ];

  return (
    <Stack>
      <Group justify="space-between">
        <Title order={2}>Устройства</Title>
        {canBind && (
          <Button component={Link} to={PATHS.bindDevice}>
            Привязать устройство
          </Button>
        )}
      </Group>
      {hasSites && (
        <NativeSelect
          label="Площадка"
          data={filterOptions}
          value={filter}
          onChange={(event) => {
            setFilter(event.currentTarget.value);
          }}
          maw={320}
        />
      )}

      {rows.isPending && (
        <Center p="xl">
          <Loader aria-label="Загрузка устройств" />
        </Center>
      )}
      {rows.isError && <ErrorAlert error={rows.error} title="Не удалось загрузить устройства" />}
      {rows.data?.length === 0 && (
        <Paper withBorder p="xl">
          <Text c="dimmed">{emptyText(access.orgRole !== undefined, canBind)}</Text>
        </Paper>
      )}
      {rows.data && rows.data.length > 0 && shown?.length === 0 && (
        <Paper withBorder p="xl">
          <Text c="dimmed">Устройств с такой площадкой нет.</Text>
        </Paper>
      )}
      {shown && shown.length > 0 && (
        <Table.ScrollContainer minWidth={760}>
          <Table striped highlightOnHover verticalSpacing="sm">
            <Table.Thead>
              <Table.Tr>
                <Table.Th>Устройство</Table.Th>
                <Table.Th>Серийный номер</Table.Th>
                <Table.Th>Площадка</Table.Th>
                <Table.Th>Связь</Table.Th>
                <Table.Th>Привязано</Table.Th>
                {actions && <Table.Th aria-label="Действия" />}
              </Table.Tr>
            </Table.Thead>
            <Table.Tbody>
              {shown.map((row) => (
                <Table.Tr key={row.device.deviceId}>
                  <Table.Td>
                    <Anchor component={Link} to={devicePath(row.device.deviceId)} fw={500}>
                      {row.name}
                    </Anchor>
                  </Table.Td>
                  <Table.Td>{row.device.serialNumber}</Table.Td>
                  <Table.Td>
                    <Text size="sm" c={row.device.siteId === null ? 'dimmed' : undefined}>
                      {siteLabel(row.device.siteId, names)}
                    </Text>
                  </Table.Td>
                  <Table.Td>
                    <ConnectivityBadge status={row.connectivity} />
                  </Table.Td>
                  <Table.Td>{row.device.boundAt ? formatDateTime(row.device.boundAt) : '—'}</Table.Td>
                  {actions && (
                    <Table.Td>
                      <Group gap="xs" justify="flex-end" wrap="nowrap">
                        {can(access, 'placeDevice', row.device.siteId) && (
                          <Button
                            size="xs"
                            variant="default"
                            aria-label={`Площадка ${row.name}`}
                            onClick={() => {
                              open({ kind: 'place', row });
                            }}
                          >
                            Площадка
                          </Button>
                        )}
                        {can(access, 'unbindDevice', row.device.siteId) && (
                          <Button
                            size="xs"
                            variant="subtle"
                            color="red"
                            aria-label={`Отвязать ${row.name}`}
                            onClick={() => {
                              open({ kind: 'unbind', row });
                            }}
                          >
                            Отвязать
                          </Button>
                        )}
                      </Group>
                    </Table.Td>
                  )}
                </Table.Tr>
              ))}
            </Table.Tbody>
          </Table>
        </Table.ScrollContainer>
      )}

      <UnbindDialog
        key={`unbind-${session}`}
        orgId={orgId}
        opened={opened && dialog?.kind === 'unbind'}
        device={dialog?.kind === 'unbind' ? dialog.row.device : null}
        name={dialog?.kind === 'unbind' ? dialog.row.name : ''}
        onClose={close}
      />
      <PlaceDeviceDialog
        key={`place-${session}`}
        orgId={orgId}
        opened={opened && dialog?.kind === 'place'}
        device={dialog?.kind === 'place' ? dialog.row.device : null}
        name={dialog?.kind === 'place' ? dialog.row.name : ''}
        sites={sites.data ?? []}
        onClose={close}
      />
    </Stack>
  );
}
