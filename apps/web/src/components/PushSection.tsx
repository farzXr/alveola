// Push-уведомления в этом браузере (R0.9.7; US-903, FR-27a,
// NFR-COMPL-2, NFR-COMPL-3): включение с предупреждением о
// трансграничной передаче, ожидание подтверждения, повторная отправка
// кода, отключение.
//
// Предупреждение (crossBorderNotice из getPushConfig) показывается до
// подписки и принимается явно: Web Push идёт через службу push браузера
// за пределами России, и организация как оператор персональных данных
// должна знать, что туда уходит (псевдонимный идентификатор подписки и
// зашифрованное сообщение без персональных данных). Версия принятого
// текста уходит на сервер вместе с подпиской (consentVersion).
//
// Push в организации включает владелец (EN-R2.7c, R2.7.3): пока
// organizationEnabled = false, кнопки включения нет — сервер отклонил бы
// подписку (409); владельцу — ссылка на настройку организации.
import { Alert, Badge, Button, Group, Loader, Modal, Paper, Stack, Text, Title } from '@mantine/core';
import { useMutationState } from '@tanstack/react-query';
import { useState, type ReactNode } from 'react';
import { Link } from 'react-router';
import type { ContactChannel } from '../channels.ts';
import { errorMessage } from '../errors.ts';
import {
  browserChannel,
  pushErrorMessage,
  pushSupport,
  useBrowserPush,
  useDisablePush,
  useEnablePush,
  usePushConfig,
  verifyError,
  verifyMutationKey,
  type PushConfig,
} from '../pwa/push.ts';
import { useCan } from '../permissions.ts';
import { PATHS } from '../paths.ts';
import { ErrorAlert } from './ErrorAlert.tsx';

interface ConsentDialogProps {
  opened: boolean;
  notice: PushConfig['crossBorderNotice'];
  loading: boolean;
  onAccept: () => void;
  onClose: () => void;
}

/** Предупреждение о трансграничной передаче и явное согласие (NFR-COMPL-3). */
function ConsentDialog({ opened, notice, loading, onAccept, onClose }: ConsentDialogProps) {
  return (
    <Modal opened={opened} onClose={onClose} title="Передача данных за пределы России" size="lg">
      <Stack>
        <Text style={{ whiteSpace: 'pre-line' }}>{notice.text}</Text>
        <Text size="xs" c="dimmed">
          Версия предупреждения: {notice.version}. Согласие сохраняется вместе с подпиской этого браузера.
        </Text>
        <Group justify="flex-end">
          <Button variant="default" onClick={onClose}>
            Отмена
          </Button>
          <Button loading={loading} onClick={onAccept}>
            Принимаю, включить
          </Button>
        </Group>
      </Stack>
    </Modal>
  );
}

function Frame({ children }: { children: ReactNode }) {
  return (
    <Paper withBorder p="md">
      <Stack gap="sm">
        <Title order={4}>Push-уведомления в этом браузере</Title>
        {children}
      </Stack>
    </Paper>
  );
}

export function PushSection({ orgId, channels }: { orgId: string; channels: readonly ContactChannel[] | undefined }) {
  const support = pushSupport();
  const supported = support === 'supported';
  const config = usePushConfig(orgId, supported);
  const browser = useBrowserPush(supported);
  const enable = useEnablePush(orgId);
  const disable = useDisablePush(orgId);
  const [consent, setConsent] = useState(false);
  const canConfigurePush = useCan('configurePush');
  // Итог последнего подтверждения кодом из сообщения воркера
  // (messages.ts запускает его на любом экране).
  const verifications = useMutationState({ filters: { mutationKey: verifyMutationKey(orgId) }, select: (m) => m.state });
  const lastVerify = verifications.at(-1);

  if (support === 'needs-install') {
    return (
      <Frame>
        <Text size="sm">
          На iPhone и iPad уведомления получает только установленное приложение. Откройте Alveola в Safari, нажмите
          «Поделиться» → «На экран „Домой“», запустите приложение с домашнего экрана и включите уведомления здесь.
        </Text>
      </Frame>
    );
  }
  if (support === 'unsupported') {
    return (
      <Frame>
        <Text size="sm" c="dimmed">
          Этот браузер не поддерживает push-уведомления. Оповещения приходят на электронную почту.
        </Text>
      </Frame>
    );
  }
  if (config.isPending || browser.isPending) {
    return (
      <Frame>
        <Loader size="sm" aria-label="Проверка push-уведомлений" />
      </Frame>
    );
  }
  if (config.isError) {
    return (
      <Frame>
        <ErrorAlert error={config.error} title="Не удалось получить параметры push" />
      </Frame>
    );
  }
  if (browser.isError) {
    return (
      <Frame>
        <ErrorAlert error={browser.error} title="Не удалось проверить подписку браузера" />
      </Frame>
    );
  }
  const { webPush, crossBorderNotice, organizationEnabled } = config.data;
  if (webPush === null) {
    return (
      <Frame>
        <Text size="sm" c="dimmed">
          Push-уведомления на сервере не настроены. Оповещения приходят на электронную почту.
        </Text>
      </Frame>
    );
  }
  const state = browser.data;
  if (state.registration === undefined) {
    return (
      <Frame>
        <Text size="sm" c="dimmed">
          Сервис-воркер приложения не зарегистрирован — push работает в собранном или установленном приложении.
          Обновите страницу.
        </Text>
      </Frame>
    );
  }

  const channel = browserChannel(channels, state.subscription);
  const active = channel !== undefined && state.subscription !== null;
  const enableWith = (consentVersion: string) => {
    enable.mutate(
      { vapidPublicKey: webPush.vapidPublicKey, consentVersion },
      {
        onSettled: () => {
          setConsent(false);
        },
      },
    );
  };

  return (
    <Frame>
      {!active && !organizationEnabled && (
        <Text size="sm" c="dimmed">
          Push-уведомления в организации не включены: их включает владелец организации. Оповещения приходят на
          электронную почту.{' '}
          {canConfigurePush && (
            <Link to={PATHS.organization}>Включить в настройках организации</Link>
          )}
        </Text>
      )}
      {!active && organizationEnabled && (
        <>
          <Text size="sm">
            Оповещения о тревогах будут приходить и в этот браузер (на телефоне — в установленное приложение), даже
            когда Alveola закрыта. Электронная почта остаётся основным каналом.
          </Text>
          {/* Запрет, уже установленный в браузере; после неудачной попытки
              его объясняет сообщение об ошибке ниже. */}
          {state.permission === 'denied' && !enable.isError && (
            <Alert color="yellow" role="alert">
              Уведомления для сайта запрещены в браузере. Разрешите их в настройках сайта (значок слева от адреса),
              затем включите здесь.
            </Alert>
          )}
          <Group>
            <Button
              onClick={() => {
                setConsent(true);
              }}
            >
              Включить уведомления
            </Button>
          </Group>
        </>
      )}
      {active && channel.verificationStatus === 'verified' && (
        <Group gap="sm">
          <Badge color="green" variant="light">
            Включены
          </Badge>
          <Text size="sm">Оповещения о тревогах приходят в этот браузер ({channel.maskedAddress}).</Text>
        </Group>
      )}
      {active && channel.verificationStatus === 'pending' && (
        <>
          <Group gap="sm">
            <Loader size="xs" aria-label="Ожидание подтверждения" />
            <Text size="sm">
              Ожидаем подтверждения от службы push браузера. Обычно это несколько секунд; страницу не закрывайте.
            </Text>
          </Group>
          <Group>
            <Button
              variant="default"
              size="xs"
              loading={enable.isPending}
              onClick={() => {
                enableWith(channel.consentVersion ?? crossBorderNotice.version);
              }}
            >
              Отправить код ещё раз
            </Button>
          </Group>
        </>
      )}
      {active && (
        <Group>
          <Button
            variant="subtle"
            color="red"
            size="xs"
            loading={disable.isPending}
            onClick={() => {
              disable.mutate({ push: state, channel });
            }}
          >
            Отключить в этом браузере
          </Button>
        </Group>
      )}
      {lastVerify?.status === 'error' && (
        <Alert color="red" title="Канал не подтверждён" role="alert">
          {verifyError(lastVerify.error) ?? errorMessage(lastVerify.error)}
        </Alert>
      )}
      {enable.isError && (
        <Alert color="red" title="Уведомления не включены" role="alert">
          {pushErrorMessage(enable.error) ?? errorMessage(enable.error)}
        </Alert>
      )}
      {disable.isError && (
        <Alert color="red" title="Уведомления не отключены" role="alert">
          {errorMessage(disable.error)}
        </Alert>
      )}
      <ConsentDialog
        opened={consent}
        notice={crossBorderNotice}
        loading={enable.isPending}
        onAccept={() => {
          enableWith(crossBorderNotice.version);
        }}
        onClose={() => {
          setConsent(false);
        }}
      />
    </Frame>
  );
}
