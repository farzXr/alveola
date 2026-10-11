// Правила тревог организации (US-501, FR-52): все правила или правила
// выбранного устройства. Правило одного устройства быстрее всего завести
// со страницы устройства (NFR-USAB-1); здесь — обзор всех правил.
import { Center, Group, Loader, NativeSelect, Stack, Title } from '@mantine/core';
import { useState } from 'react';
import { ErrorAlert } from '../components/ErrorAlert.tsx';
import { RulesSection } from '../components/RulesSection.tsx';
import { useDeviceRows } from '../devices.ts';
import { useOrganizationId } from '../session.ts';

export function RulesPage() {
  const orgId = useOrganizationId();
  const devices = useDeviceRows(orgId);
  const [deviceId, setDeviceId] = useState('');

  return (
    <Stack>
      <Group justify="space-between" align="flex-end">
        <Title order={2}>Правила</Title>
        {devices.data && devices.data.length > 0 && (
          <NativeSelect
            label="Устройство"
            data={[
              { value: '', label: 'Все устройства' },
              ...devices.data.map((d) => ({ value: d.device.deviceId, label: d.name })),
            ]}
            value={deviceId}
            onChange={(event) => {
              setDeviceId(event.currentTarget.value);
            }}
          />
        )}
      </Group>
      {devices.isPending && (
        <Center p="xl">
          <Loader aria-label="Загрузка устройств" />
        </Center>
      )}
      {devices.isError && <ErrorAlert error={devices.error} title="Не удалось загрузить устройства" />}
      {/* Перечень устройств нужен для подписей и выбора устройства нового
          правила: без него таблица показала бы идентификаторы. */}
      {devices.data && (
        <RulesSection orgId={orgId} deviceId={deviceId === '' ? undefined : deviceId} devices={devices.data} />
      )}
    </Stack>
  );
}
