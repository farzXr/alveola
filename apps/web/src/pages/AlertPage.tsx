// Карточка тревоги (getAlert) с подтверждением (US-602) и ручным
// закрытием с комментарием (US-506).
//
// Доступ к тревоге следует за устройством: тревогу устройства, которое
// отвязано от организации, карточкой не открыть — сервер отвечает 404
// так же, как на несуществующую (FR-51). Экран называет обе причины и
// ведёт в журнал, где такая тревога остаётся.
import { ApiError } from '@alveola/api-client';
import { Alert, Anchor, Button, Group, Loader, Paper, SimpleGrid, Stack, Text, Title } from '@mantine/core';
import { useState, type ReactNode } from 'react';
import { Link, useParams } from 'react-router';
import { RESOLUTIONS, acknowledgeError, describeAlert, useAcknowledgeAlert, useAlert } from '../alerts.ts';
import { AlertStateBadge, SeverityBadge } from '../components/AlertBadges.tsx';
import { ErrorAlert } from '../components/ErrorAlert.tsx';
import { ResolveAlertDialog } from '../components/ResolveAlertDialog.tsx';
import { errorMessage } from '../errors.ts';
import { formatDateTime } from '../format.ts';
import { PATHS, deliveryLogPath, devicePath } from '../paths.ts';
import { can, useAccess } from '../permissions.ts';
import { useOrganizationId } from '../session.ts';

function Field({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div>
      <Text size="xs" c="dimmed">
        {label}
      </Text>
      <Text>{children}</Text>
    </div>
  );
}

export function AlertPage() {
  const orgId = useOrganizationId();
  const { alertId = '' } = useParams();
  const access = useAccess();
  const alert = useAlert(orgId, alertId);
  const ack = useAcknowledgeAlert(orgId);
  const [resolving, setResolving] = useState(false);

  const back = (
    <Anchor component={Link} to={PATHS.alerts} size="sm">
      ← Журнал тревог
    </Anchor>
  );

  if (alert.isPending) {
    return (
      <Stack>
        {back}
        <Loader aria-label="Загрузка тревоги" />
      </Stack>
    );
  }
  if (alert.isError) {
    const notFound = alert.error instanceof ApiError && alert.error.status === 404;
    return (
      <Stack>
        {back}
        {notFound ? (
          <Alert color="gray" title="Тревога недоступна" role="alert">
            Тревоги нет, либо она относится к устройству, которое отвязано от организации или вне вашей области
            действия: тревоги отвязанных устройств остаются в журнале, но карточкой не открываются.
          </Alert>
        ) : (
          <ErrorAlert error={alert.error} title="Не удалось загрузить тревогу" />
        )}
      </Stack>
    );
  }

  const a = alert.data;
  return (
    <Stack>
      {back}
      <Group justify="space-between" align="flex-start">
        <div>
          <Title order={2}>{describeAlert(a)}</Title>
          <Group gap="xs" mt={4}>
            <AlertStateBadge state={a.state} />
            <SeverityBadge severity={a.severity} />
          </Group>
        </div>
        {/* Право — на устройство тревоги: площадка тревоги следует за
            устройством, пока тревога открыта (R1.3.7). */}
        {a.state !== 'resolved' && can(access, 'acknowledgeAlert', a.siteId) && (
          <Group gap="xs">
            {a.state === 'firing' && (
              <Button
                loading={ack.isPending}
                onClick={() => {
                  ack.mutate(a.id);
                }}
              >
                Подтвердить
              </Button>
            )}
            {/* Ручное закрытие — то же право device.acknowledge (R1.6.1). */}
            <Button
              variant="default"
              onClick={() => {
                setResolving(true);
              }}
            >
              Закрыть
            </Button>
          </Group>
        )}
      </Group>
      <ResolveAlertDialog
        orgId={orgId}
        opened={resolving}
        alert={a}
        onClose={() => {
          setResolving(false);
        }}
      />
      {ack.isError && (
        <Alert color="red" title="Тревога не подтверждена" role="alert">
          {acknowledgeError(ack.error) ?? errorMessage(ack.error)}
        </Alert>
      )}
      <Paper withBorder p="md">
        <SimpleGrid cols={{ base: 1, sm: 2 }}>
          <Field label="Устройство">
            <Anchor component={Link} to={devicePath(a.deviceId)}>
              Страница устройства
            </Anchor>
          </Field>
          <Field label="Сработала">{formatDateTime(a.triggeredAt)}</Field>
          <Field label="Тип">{a.kind === 'deviceOffline' ? 'Потеря связи' : 'Нарушение порога'}</Field>
          {/* Напоминание — повтор оповещения о той же тревоге; номер 0 —
              первичное оповещение (Alert.repeatIndex). */}
          <Field label="Напоминаний отправлено">{a.repeatIndex}</Field>
          {/* Кому и как ушли оповещения о тревоге (US-608, R0.9.6). */}
          <Field label="Оповещения">
            <Anchor component={Link} to={deliveryLogPath(a.id)}>
              Журнал доставки по тревоге
            </Anchor>
          </Field>
          <Field label="Подтверждение">{a.acknowledgedAt ? formatDateTime(a.acknowledgedAt) : '—'}</Field>
          <Field label="Закрытие">
            {a.resolvedAt
              ? `${formatDateTime(a.resolvedAt)}${a.resolution ? `: ${RESOLUTIONS[a.resolution]}` : ''}`
              : '—'}
          </Field>
          {a.resolutionComment && <Field label="Комментарий закрывшего">{a.resolutionComment}</Field>}
        </SimpleGrid>
      </Paper>
    </Stack>
  );
}
