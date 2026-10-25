// Организация: использование пределов тарифа (US-202, US-214; FR-11,
// FR-11a, FR-12) и подписка (FR-39, FR-42; только владелец).
//
// Использование видят все роли (organization.view): счётчики устройств,
// пользователей (участники и действующие приглашения) и площадок
// относительно пределов и предупреждения сервера — «80 % лимита» и
// «достигнут предел». Подписку видит только владелец
// (organization.manage_billing): остальным раздел не показывается и
// запрос не отправляется. До подключения оплаты (R3) подписка только
// читается: изменить тариф из интерфейса нельзя. Вход через корпоративный
// SSO (R1.8.3) и push-уведомления организации (EN-R2.7c, R2.7.3)
// настраивает тоже только владелец (SsoSection, PushPolicySection).
import { Alert, Badge, Center, Group, Loader, Paper, Progress, SimpleGrid, Stack, Text, Title } from '@mantine/core';
import type { ReactNode } from 'react';
import { ErrorAlert } from '../components/ErrorAlert.tsx';
import { PushPolicySection } from '../components/PushPolicySection.tsx';
import { SsoSection } from '../components/SsoSection.tsx';
import { formatDateTime } from '../format.ts';
import { useCan } from '../permissions.ts';
import { useOrganizationId } from '../session.ts';
import { SUBSCRIPTION_STATUSES, useSubscription } from '../subscription.ts';
import { PLANS, usagePercent, usageRows, useUsage, warningText, type UsageRow } from '../usage.ts';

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

function UsageCard({ row }: { row: UsageRow }) {
  const color = row.warning ? (row.warning.exhausted ? 'red' : 'yellow') : 'blue';
  return (
    <Paper withBorder p="md">
      <Stack gap={6}>
        <Group justify="space-between">
          <Text fw={500}>{row.label}</Text>
          <Text>
            {row.current} из {row.limit}
          </Text>
        </Group>
        <Progress value={usagePercent(row.current, row.limit)} color={color} aria-label={row.label} />
        {row.note && (
          <Text size="xs" c="dimmed">
            {row.note}
          </Text>
        )}
        {row.warning && (
          <Alert color={color} role="alert" p="xs">
            {warningText(row.warning)}
          </Alert>
        )}
      </Stack>
    </Paper>
  );
}

function UsageSection({ orgId }: { orgId: string }) {
  const usage = useUsage(orgId);
  if (usage.isPending) {
    return (
      <Center p="xl">
        <Loader aria-label="Загрузка использования" />
      </Center>
    );
  }
  if (usage.isError) return <ErrorAlert error={usage.error} title="Не удалось загрузить использование" />;
  const report = usage.data;
  return (
    <Stack gap="sm">
      <Group gap="sm">
        <Title order={3}>Использование тарифа</Title>
        {report.plan && <Badge variant="light">{PLANS[report.plan]}</Badge>}
        {report.limitsOverridden && (
          <Badge variant="outline" color="gray">
            пределы расширены
          </Badge>
        )}
      </Group>
      <SimpleGrid cols={{ base: 1, sm: 3 }}>
        {usageRows(report).map((row) => (
          <UsageCard key={row.resource} row={row} />
        ))}
      </SimpleGrid>
      <Paper withBorder p="md">
        <SimpleGrid cols={{ base: 1, sm: 3 }}>
          {report.rulesPerDeviceLimit !== undefined && (
            <Field label="Правил на устройство">
              до {report.rulesPerDeviceLimit}
              {report.maxRulesOnSingleDevice !== undefined ? ` (больше всего — ${report.maxRulesOnSingleDevice})` : ''}
            </Field>
          )}
          {report.totalRuleCount !== undefined && <Field label="Правил всего">{report.totalRuleCount}</Field>}
          {report.historyRetentionDays !== undefined && (
            <Field label="Хранение истории показаний">{report.historyRetentionDays} сут</Field>
          )}
        </SimpleGrid>
      </Paper>
    </Stack>
  );
}

function SubscriptionSection({ orgId }: { orgId: string }) {
  const subscription = useSubscription(orgId, true);
  if (subscription.isPending) return <Loader size="sm" aria-label="Загрузка подписки" />;
  if (subscription.isError) return <ErrorAlert error={subscription.error} title="Не удалось загрузить подписку" />;
  const s = subscription.data;
  const status = SUBSCRIPTION_STATUSES[s.status];
  // Период не определён (null): пробный период не начат — адрес
  // владельца не подтверждён (FR-5) — либо оплаченного периода нет.
  const period =
    s.periodStart != null && s.periodEnd != null
      ? `${formatDateTime(s.periodStart)} — ${formatDateTime(s.periodEnd)}`
      : s.status === 'trial'
        ? 'не начат: пробный период начнётся после подтверждения адреса владельца'
        : 'оплаченного периода нет';
  return (
    <Stack gap="sm">
      <Title order={3}>Подписка</Title>
      <Paper withBorder p="md">
        <Stack gap="sm">
          <Group gap="sm">
            <Text fw={500}>Тариф {PLANS[s.plan]}</Text>
            <Badge color={status.color} variant="light">
              {status.label}
            </Badge>
          </Group>
          <Text size="sm" c="dimmed">
            {status.hint}
          </Text>
          <SimpleGrid cols={{ base: 1, sm: 2 }}>
            <Field label={s.status === 'trial' || s.status === 'pendingPayment' ? 'Пробный период' : 'Текущий период'}>
              {period}
            </Field>
            {s.gracePeriodEndsAt != null && (
              <Field label="Льготный период до">{formatDateTime(s.gracePeriodEndsAt)}</Field>
            )}
            {s.billedDeviceCount !== undefined && <Field label="Устройств к оплате">{s.billedDeviceCount}</Field>}
          </SimpleGrid>
          <Text size="xs" c="dimmed">
            Оформление подписки и смена тарифа станут доступны после подключения оплаты.
          </Text>
        </Stack>
      </Paper>
    </Stack>
  );
}

export function OrganizationPage() {
  const orgId = useOrganizationId();
  const canViewSubscription = useCan('viewSubscription');
  const canConfigureSso = useCan('configureSso');
  const canConfigurePush = useCan('configurePush');
  return (
    <Stack>
      <Title order={2}>Организация</Title>
      <UsageSection orgId={orgId} />
      {canViewSubscription && <SubscriptionSection orgId={orgId} />}
      {canConfigureSso && <SsoSection orgId={orgId} />}
      {canConfigurePush && <PushPolicySection orgId={orgId} />}
    </Stack>
  );
}
