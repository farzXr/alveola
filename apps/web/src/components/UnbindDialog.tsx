// Отвязка устройства с подтверждением (US-306, FR-17, FR-14b).
//
// Шаг 1 — подтверждение: что произойдёт с устройством, данными и кодом.
// Шаг 2 — новый код привязки. Код на корпусе после отвязки
// недействителен, а новый сервер возвращает один раз и дальше хранит
// только его имитовставку: закрыть окно с кодом случайно (щелчком мимо,
// Esc) нельзя. Код живёт только в состоянии этого окна: в кэш запросов он
// не попадает, после закрытия стирается (reset по окончании анимации
// закрытия, gcTime: 0 у изменения), а каждое открытие — новый экземпляр
// окна (key у вызывающего) с чистым состоянием.
import { Alert, Button, Code, CopyButton, Group, Modal, Stack, Text } from '@mantine/core';
import { useUnbindDevice, type Device } from '../devices.ts';
import { errorMessage } from '../errors.ts';

interface UnbindDialogProps {
  orgId: string;
  opened: boolean;
  /** Отвязываемое устройство; остаётся заданным, пока окно гаснет после закрытия. */
  device: Device | null;
  name: string;
  onClose: () => void;
}

export function UnbindDialog({ orgId, opened, device, name, onClose }: UnbindDialogProps) {
  const unbind = useUnbindDevice(orgId);
  const result = unbind.data;

  return (
    <Modal
      opened={opened}
      onClose={onClose}
      onExitTransitionEnd={() => {
        unbind.reset();
      }}
      title={result ? 'Устройство отвязано' : 'Отвязка устройства'}
      closeOnClickOutside={!result}
      closeOnEscape={!result}
      withCloseButton={!result}
    >
      {device && !result && (
        <Stack>
          <Text>
            Отвязать устройство «{name}» (серийный номер {device.serialNumber}) от организации?
          </Text>
          <Text size="sm">
            Устройство перестанет передавать показания в организацию, его открытые тревоги закроются. Собранные
            показания сохраняются до истечения срока хранения по тарифу.
          </Text>
          <Text size="sm">
            Код привязки на корпусе станет недействительным. Новый код будет показан один раз — без него устройство
            не привязать заново.
          </Text>
          {unbind.isError && (
            <Alert color="red" title="Устройство не отвязано" role="alert">
              {errorMessage(unbind.error)}
            </Alert>
          )}
          <Group justify="flex-end">
            <Button variant="default" onClick={onClose}>
              Отмена
            </Button>
            <Button
              color="red"
              loading={unbind.isPending}
              onClick={() => {
                unbind.mutate(device.deviceId);
              }}
            >
              Отвязать
            </Button>
          </Group>
        </Stack>
      )}
      {result && (
        <Stack>
          <Text>Новый код привязки устройства {result.device.serialNumber}:</Text>
          <Code block fz="xl" ta="center" aria-label="Новый код привязки">
            {result.claimCode}
          </Code>
          <Alert color="yellow" title="Код показывается один раз" role="alert">
            Запишите код или наклейте его на корпус поверх прежнего: после закрытия окна посмотреть его будет
            негде, а прежний код больше не действует.
          </Alert>
          <Group justify="flex-end">
            <CopyButton value={result.claimCode}>
              {({ copied, copy }) => (
                <Button variant="default" onClick={copy}>
                  {copied ? 'Скопировано' : 'Скопировать'}
                </Button>
              )}
            </CopyButton>
            <Button onClick={onClose}>Код записан</Button>
          </Group>
        </Stack>
      )}
    </Modal>
  );
}
