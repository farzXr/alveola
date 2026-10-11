// Закрепление устройства за площадкой и открепление (US-206, FR-54).
//
// Площадки на выбор — те, где у пользователя есть site.administer: сервер
// закрепляет за площадкой, только если право на неё есть (иначе
// администратор площадки А раздавал бы устройства площадке Б, R1.3.5).
// Открепление делает устройство нераспределённым: его видят только роли
// организации (FR-10a) — администратор площадки после этого теряет к нему
// доступ, и окно предупреждает об этом заранее.
import { fieldErrors } from '@alveola/api-client';
import { Alert, Button, Group, Modal, NativeSelect, Stack, Text } from '@mantine/core';
import { useState } from 'react';
import type { Device } from '../devices.ts';
import { can, useAccess } from '../permissions.ts';
import { siteLabel, siteNames, usePlaceDevice, type Site } from '../sites.ts';
import { ErrorAlert } from './ErrorAlert.tsx';

/** Значение выбора «Не закреплено» (открепить). */
const DETACH = '';

interface PlaceDeviceProps {
  orgId: string;
  device: Device;
  name: string;
  sites: readonly Site[];
  onDone: (device: Device) => void;
  onCancel: () => void;
}

function PlaceDevice({ orgId, device, name, sites, onDone, onCancel }: PlaceDeviceProps) {
  const access = useAccess();
  const place = usePlaceDevice(orgId);
  const names = siteNames(sites);
  const targets = sites.filter((site) => site.siteId !== device.siteId && can(access, 'administerSite', site.siteId));
  const options = [
    ...targets.map((site) => ({ value: site.siteId, label: site.name })),
    // Открепить можно только закреплённое: device.manage у пользователя
    // уже есть (иначе окно не открылось бы).
    ...(device.siteId === null ? [] : [{ value: DETACH, label: 'Не закреплено (открепить)' }]),
  ];
  const [target, setTarget] = useState(options[0]?.value ?? DETACH);
  const server = fieldErrors(place.error);

  if (options.length === 0) {
    return (
      <Stack>
        <Text>
          Нет площадок, за которыми вы можете закрепить устройство «{name}».
          {can(access, 'manageSites') ? ' Создайте площадку в разделе «Площадки».' : ''}
        </Text>
        <Group justify="flex-end">
          <Button variant="default" onClick={onCancel}>
            Закрыть
          </Button>
        </Group>
      </Stack>
    );
  }

  const detach = target === DETACH;
  // Без роли организации нераспределённое устройство недоступно (FR-10a).
  const losesAccess = detach && access.orgRole === undefined;

  return (
    <Stack>
      <Text>
        Устройство «{name}»{' '}
        {device.siteId === null
          ? 'не закреплено ни за одной площадкой.'
          : `закреплено за площадкой «${siteLabel(device.siteId, names)}».`}
      </Text>
      <NativeSelect
        label="Площадка"
        data={options}
        value={target}
        onChange={(event) => {
          setTarget(event.currentTarget.value);
        }}
        error={server.siteId}
        data-autofocus
      />
      <Text size="sm" c="dimmed">
        {detach
          ? 'Устройство станет нераспределённым: его увидят только роли организации, роли площадки потеряют доступ.'
          : 'Доступ к устройству, правилам и тревогам получат роли выбранной площадки, роли прежней — потеряют.'}
      </Text>
      {losesAccess && (
        <Alert color="yellow" title="Вы потеряете доступ к устройству" role="alert">
          У вас нет роли в организации: после открепления устройство пропадёт из ваших перечней.
        </Alert>
      )}
      {place.isError && server.siteId === undefined && <ErrorAlert error={place.error} title="Площадка не изменена" />}
      <Group justify="flex-end">
        <Button variant="default" onClick={onCancel}>
          Отмена
        </Button>
        <Button
          color={detach ? 'red' : undefined}
          loading={place.isPending}
          onClick={() => {
            place.mutate({ deviceId: device.deviceId, siteId: detach ? null : target }, { onSuccess: onDone });
          }}
        >
          {detach ? 'Открепить' : 'Закрепить'}
        </Button>
      </Group>
    </Stack>
  );
}

interface PlaceDeviceDialogProps {
  orgId: string;
  opened: boolean;
  /** Устройство; остаётся заданным, пока окно гаснет после закрытия. */
  device: Device | null;
  name: string;
  /** Площадки в области действия пользователя (listSites). */
  sites: readonly Site[];
  onClose: () => void;
  /** Площадка изменена: ответ сервера — устройство с новой площадкой. */
  onPlaced?: (device: Device) => void;
}

/**
 * Окно выбора площадки. Состояние (выбор, ошибка) живёт в содержимом, а
 * каждое открытие — новый экземпляр (key у вызывающего), как у отвязки.
 */
export function PlaceDeviceDialog({ orgId, opened, device, name, sites, onClose, onPlaced }: PlaceDeviceDialogProps) {
  return (
    <Modal opened={opened} onClose={onClose} title="Площадка устройства">
      {device && (
        <PlaceDevice
          orgId={orgId}
          device={device}
          name={name}
          sites={sites}
          onCancel={onClose}
          onDone={(placed) => {
            onClose();
            onPlaced?.(placed);
          }}
        />
      )}
    </Modal>
  );
}
