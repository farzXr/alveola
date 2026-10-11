// Устройства организации (US-302, US-306): перечень с состоянием
// подключения, переход к привязке, отвязка с подтверждением.
//
// Кнопки «Привязать устройство» и «Отвязать» видны владельцу и
// администраторам (organization.administer, device.manage); остальные
// роли видят перечень.
import { Anchor, Button, Center, Group, Loader, Paper, Stack, Table, Text, Title } from '@mantine/core';
import { useState } from 'react';
import { Link } from 'react-router';
import { ConnectivityBadge } from '../components/ConnectivityBadge.tsx';
import { ErrorAlert } from '../components/ErrorAlert.tsx';
import { UnbindDialog } from '../components/UnbindDialog.tsx';
import { useDeviceRows, type DeviceRow } from '../devices.ts';
import { formatDateTime } from '../format.ts';
import { PATHS, devicePath } from '../paths.ts';
import { useCan } from '../permissions.ts';
import { useOrganizationId } from '../session.ts';

export function DevicesPage() {
  const orgId = useOrganizationId();
  const canBind = useCan('bindDevice');
  const canUnbind = useCan('unbindDevice');
  const rows = useDeviceRows(orgId);
  // Строка сохраняется целиком: после отвязки перечень перезагружается
  // без устройства, а окно с новым кодом должно остаться. opened отделён
  // от строки, чтобы содержимое не исчезало, пока окно гаснет; session —
  // ключ окна: каждое открытие — новый экземпляр с чистым состоянием.
  const [unbinding, setUnbinding] = useState<DeviceRow | null>(null);
  const [opened, setOpened] = useState(false);
  const [session, setSession] = useState(0);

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

      {rows.isPending && (
        <Center p="xl">
          <Loader aria-label="Загрузка устройств" />
        </Center>
      )}
      {rows.isError && <ErrorAlert error={rows.error} title="Не удалось загрузить устройства" />}
      {rows.data?.length === 0 && (
        <Paper withBorder p="xl">
          <Text c="dimmed">
            В организации пока нет устройств.
            {canBind
              ? ' Привяжите устройство по серийному номеру и коду с наклейки на корпусе.'
              : ' Привязать устройство может владелец или администратор организации.'}
          </Text>
        </Paper>
      )}
      {rows.data && rows.data.length > 0 && (
        <Table.ScrollContainer minWidth={640}>
          <Table striped highlightOnHover verticalSpacing="sm">
            <Table.Thead>
              <Table.Tr>
                <Table.Th>Устройство</Table.Th>
                <Table.Th>Серийный номер</Table.Th>
                <Table.Th>Связь</Table.Th>
                <Table.Th>Привязано</Table.Th>
                {canUnbind && <Table.Th aria-label="Действия" />}
              </Table.Tr>
            </Table.Thead>
            <Table.Tbody>
              {rows.data.map((row) => (
                <Table.Tr key={row.device.deviceId}>
                  <Table.Td>
                    <Anchor component={Link} to={devicePath(row.device.deviceId)} fw={500}>
                      {row.name}
                    </Anchor>
                  </Table.Td>
                  <Table.Td>{row.device.serialNumber}</Table.Td>
                  <Table.Td>
                    <ConnectivityBadge status={row.connectivity} />
                  </Table.Td>
                  <Table.Td>{row.device.boundAt ? formatDateTime(row.device.boundAt) : '—'}</Table.Td>
                  {canUnbind && (
                    <Table.Td>
                      <Group justify="flex-end">
                        <Button
                          size="xs"
                          variant="subtle"
                          color="red"
                          aria-label={`Отвязать ${row.name}`}
                          onClick={() => {
                            setUnbinding(row);
                            setSession((n) => n + 1);
                            setOpened(true);
                          }}
                        >
                          Отвязать
                        </Button>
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
        key={session}
        orgId={orgId}
        opened={opened}
        device={unbinding?.device ?? null}
        name={unbinding?.name ?? ''}
        onClose={() => {
          setOpened(false);
        }}
      />
    </Stack>
  );
}
