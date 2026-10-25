// Push-уведомления организации — выключатель владельца (EN-R2.7c, R2.7.3;
// 08-threat-model…, раздел 5.7, мера 3). Только владелец
// (organization.manage_billing).
//
// Включение — после предупреждения об обязанностях организации как
// оператора персональных данных (уведомление Роскомнадзора по ст. 12,
// согласие участников, договор поручения): текст и его версия — из
// ответа сервера (ownerNotice), версия уходит с запросом. Выключение
// подтверждается отдельно: оно отзывает push-подписки всех участников.
import { Alert, Badge, Button, Group, Loader, Modal, Paper, Stack, Text, Title } from '@mantine/core';
import { useState, type ReactNode } from 'react';
import { errorMessage } from '../errors.ts';
import { formatDateTime } from '../format.ts';
import { pushPolicyState, usePushPolicy, useSetPushPolicy } from '../pushPolicy.ts';
import { ErrorAlert } from './ErrorAlert.tsx';

function Frame({ children }: { children: ReactNode }) {
  return (
    <Paper withBorder p="md">
      <Stack gap="sm">
        <Title order={3}>Push-уведомления организации</Title>
        {children}
      </Stack>
    </Paper>
  );
}

export function PushPolicySection({ orgId }: { orgId: string }) {
  const policy = usePushPolicy(orgId);
  const save = useSetPushPolicy(orgId);
  const [dialog, setDialog] = useState<'enable' | 'disable' | null>(null);

  if (policy.isPending) {
    return (
      <Frame>
        <Loader size="sm" aria-label="Загрузка настройки push" />
      </Frame>
    );
  }
  if (policy.isError) {
    return (
      <Frame>
        <ErrorAlert error={policy.error} title="Не удалось получить настройку push" />
      </Frame>
    );
  }
  const p = policy.data;
  const state = pushPolicyState(p);
  const close = () => {
    setDialog(null);
  };

  return (
    <Frame>
      <Group gap="sm">
        <Badge color={state.color} variant="light">
          {state.label}
        </Badge>
        <Text size="sm">{state.text}</Text>
      </Group>
      {p.decided && p.changedAt && (
        <Text size="xs" c="dimmed">
          Изменено {formatDateTime(p.changedAt)}
          {p.enabled && p.acceptedNoticeVersion ? `; принято предупреждение версии ${p.acceptedNoticeVersion}` : ''}.
        </Text>
      )}
      <Text size="sm" c="dimmed">
        Push-уведомления доставляются через службы push (RuStore, Google, Apple, производителей браузеров); часть из
        них расположена за пределами России. Электронная почта работает всегда.
      </Text>
      <Group>
        {!(p.enabled && p.decided) && (
          <Button
            onClick={() => {
              setDialog('enable');
            }}
          >
            Включить push-уведомления
          </Button>
        )}
        {p.enabled && (
          <Button
            variant="default"
            color="red"
            onClick={() => {
              setDialog('disable');
            }}
          >
            Выключить push-уведомления
          </Button>
        )}
      </Group>
      {save.isSuccess && save.data.enabled && <Alert color="green">Push-уведомления включены.</Alert>}
      {save.isSuccess && !save.data.enabled && (
        <Alert color="green">Push-уведомления выключены, подписки участников отозваны.</Alert>
      )}
      {save.isError && (
        <Alert color="red" title="Настройка не изменена" role="alert">
          {errorMessage(save.error)}
        </Alert>
      )}
      <Modal opened={dialog === 'enable'} onClose={close} title="Обязанности организации при push-уведомлениях" size="lg">
        <Stack>
          <Text style={{ whiteSpace: 'pre-line' }}>{p.ownerNotice.text}</Text>
          <Text size="xs" c="dimmed">
            Версия предупреждения: {p.ownerNotice.version}. Ваше решение и версия сохраняются.
          </Text>
          <Group justify="flex-end">
            <Button variant="default" onClick={close}>
              Отмена
            </Button>
            <Button
              loading={save.isPending}
              onClick={() => {
                save.mutate({ enabled: true, ownerNoticeVersion: p.ownerNotice.version }, { onSettled: close });
              }}
            >
              Принимаю, включить
            </Button>
          </Group>
        </Stack>
      </Modal>
      <Modal opened={dialog === 'disable'} onClose={close} title="Выключить push-уведомления?">
        <Stack>
          <Text>
            Push-подписки всех участников организации будут отозваны; оповещения продолжат приходить по электронной
            почте. Включить push снова можно в любой момент, но участникам придётся подключить устройства заново.
          </Text>
          <Group justify="flex-end">
            <Button variant="default" onClick={close}>
              Отмена
            </Button>
            <Button
              color="red"
              loading={save.isPending}
              onClick={() => {
                save.mutate({ enabled: false }, { onSettled: close });
              }}
            >
              Выключить
            </Button>
          </Group>
        </Stack>
      </Modal>
    </Frame>
  );
}
