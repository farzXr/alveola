// Журнал доставки оповещений (US-608, FR-31): кому, по какому каналу,
// когда и с каким результатом ушло оповещение, а при подавлении — почему.
//
// Фильтры — тревога (?alertId=, ссылка с карточки тревоги ведёт сюда с
// ним) и площадка тревоги (?siteId=, FR-57, R1.3.12). Новые первыми,
// постранично — «Показать ещё»; журнал обновляется сам, как журнал
// тревог. Пользователю только с ролями на площадках сервер отдаёт
// оповещения тревог его площадок, а перечень участников ему недоступен —
// адресаты показываются без имён.
import {
  Anchor,
  Badge,
  Button,
  Center,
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
import { Link, useSearchParams } from 'react-router';
import { CHANNELS } from '../channels.ts';
import { ErrorAlert } from '../components/ErrorAlert.tsx';
import {
  DELIVERY_STATUSES,
  deliveryReason,
  deliveryTime,
  recipientOf,
  useDeliveryLog,
  type Delivery,
} from '../deliveryLog.ts';
import { formatDateTime } from '../format.ts';
import { useMembers } from '../members.ts';
import { alertPath } from '../paths.ts';
import { useCan } from '../permissions.ts';
import { useCurrentUser, useOrganizationId } from '../session.ts';
import { useSites, type Site } from '../sites.ts';

interface FilterProps {
  alertId: string;
  siteId: string;
  /** Площадки области действия; пусто — отбора по площадке нет. */
  sites: readonly Site[];
  onChange: (next: { alertId: string; siteId: string }) => void;
}

function Filters({ alertId, siteId, sites, onChange }: FilterProps) {
  const [text, setText] = useState(alertId);
  const apply = (event: SubmitEvent<HTMLFormElement>) => {
    event.preventDefault();
    onChange({ alertId: text.trim(), siteId });
  };
  return (
    <Paper withBorder p="sm">
      <form onSubmit={apply} noValidate>
        <Group align="flex-end" gap="sm" wrap="wrap">
          {sites.length > 0 && (
            <NativeSelect
              label="Площадка"
              description="Площадка тревоги"
              data={[{ value: '', label: 'Все площадки' }, ...sites.map((s) => ({ value: s.siteId, label: s.name }))]}
              value={siteId}
              onChange={(event) => {
                onChange({ alertId, siteId: event.currentTarget.value });
              }}
            />
          )}
          <TextInput
            label="Тревога"
            description="Идентификатор тревоги; пусто — все оповещения"
            value={text}
            onChange={(event) => {
              setText(event.currentTarget.value);
            }}
            miw={340}
          />
          <Button type="submit">Показать</Button>
          {alertId !== '' && (
            <Button
              variant="default"
              onClick={() => {
                setText('');
                onChange({ alertId: '', siteId });
              }}
            >
              Все оповещения
            </Button>
          )}
        </Group>
      </form>
    </Paper>
  );
}

/** Пустой журнал: с отбором — «по нему ничего», без — «ещё не было». */
function emptyText(alertId: string, siteId: string): string {
  if (alertId !== '') return 'По этой тревоге оповещений нет.';
  if (siteId !== '') return 'По тревогам этой площадки оповещений нет.';
  return 'Оповещений пока не было.';
}

/** Результат: состояние и причина подавления или отказа. */
function Result({ delivery }: { delivery: Delivery }) {
  const status = DELIVERY_STATUSES[delivery.status];
  const reason = deliveryReason(delivery);
  return (
    <Stack gap={2}>
      <Badge color={status.color} variant="light">
        {status.label}
      </Badge>
      {reason && (
        <Text size="xs" c="dimmed">
          {reason}
        </Text>
      )}
      {delivery.attempt > 1 && (
        <Text size="xs" c="dimmed">
          попыток: {delivery.attempt}
        </Text>
      )}
    </Stack>
  );
}

/** О чём оповещение: тревога (с номером напоминания) или системное уведомление. */
function Subject({ delivery }: { delivery: Delivery }) {
  if (delivery.alertId == null) return <Text c="dimmed">Системное уведомление</Text>;
  const repeat = delivery.repeatIndex ?? 0;
  return (
    <Stack gap={2}>
      <Anchor component={Link} to={alertPath(delivery.alertId)}>
        Тревога
      </Anchor>
      <Text size="xs" c="dimmed">
        {repeat === 0 ? 'первичное оповещение' : `напоминание ${repeat}`}
      </Text>
    </Stack>
  );
}

export function DeliveryLogPage() {
  const orgId = useOrganizationId();
  const user = useCurrentUser();
  const [params, setParams] = useSearchParams();
  const alertId = params.get('alertId') ?? '';
  const siteId = params.get('siteId') ?? '';
  const log = useDeliveryLog(orgId, { alertId, siteId });
  const sites = useSites(orgId);
  // Имена адресатов — из перечня участников, если он доступен (роль
  // организации); иначе адресаты без имён (recipientOf с null).
  const canViewMembers = useCan('viewOrganization');
  const members = useMembers(orgId, canViewMembers);

  const byId = !canViewMembers ? null : members.data ? new Map(members.data.map((m) => [m.userId, m])) : undefined;
  const deliveries = log.data?.pages.flatMap((p) => p.items) ?? [];

  return (
    <Stack>
      <Group justify="space-between">
        <Title order={2}>Журнал доставки</Title>
        {log.isFetching && !log.isPending && <Loader size="sm" aria-label="Обновление журнала" />}
      </Group>
      <Filters
        key={alertId}
        alertId={alertId}
        siteId={siteId}
        sites={sites.data ?? []}
        onChange={(next) => {
          setParams({
            ...(next.alertId === '' ? {} : { alertId: next.alertId }),
            ...(next.siteId === '' ? {} : { siteId: next.siteId }),
          });
        }}
      />

      {log.isPending && (
        <Center p="xl">
          <Loader aria-label="Загрузка журнала" />
        </Center>
      )}
      {log.isError && <ErrorAlert error={log.error} title="Не удалось загрузить журнал" />}
      {log.data && deliveries.length === 0 && (
        <Paper withBorder p="xl">
          <Text c="dimmed">{emptyText(alertId, siteId)}</Text>
        </Paper>
      )}
      {deliveries.length > 0 && (
        <Table.ScrollContainer minWidth={880}>
          <Table striped verticalSpacing="sm">
            <Table.Thead>
              <Table.Tr>
                <Table.Th>Время</Table.Th>
                <Table.Th>Адресат</Table.Th>
                <Table.Th>Канал</Table.Th>
                <Table.Th>Результат</Table.Th>
                <Table.Th>Оповещение</Table.Th>
              </Table.Tr>
            </Table.Thead>
            <Table.Tbody>
              {deliveries.map((delivery) => {
                const at = deliveryTime(delivery);
                const recipient = recipientOf(delivery, byId, user.userId);
                return (
                  <Table.Tr key={delivery.id}>
                    <Table.Td>{at ? formatDateTime(at) : <Text c="dimmed">не отправлялось</Text>}</Table.Td>
                    <Table.Td>
                      <Text>{recipient.name}</Text>
                      {recipient.note && (
                        <Text size="xs" c="dimmed">
                          {recipient.note}
                        </Text>
                      )}
                    </Table.Td>
                    <Table.Td>
                      <Text>{CHANNELS[delivery.channel]}</Text>
                      <Text size="xs" c="dimmed">
                        {delivery.maskedAddress}
                      </Text>
                    </Table.Td>
                    <Table.Td>
                      <Result delivery={delivery} />
                    </Table.Td>
                    <Table.Td>
                      <Subject delivery={delivery} />
                    </Table.Td>
                  </Table.Tr>
                );
              })}
            </Table.Tbody>
          </Table>
        </Table.ScrollContainer>
      )}
      {log.hasNextPage && (
        <Group justify="center">
          <Button variant="default" onClick={() => void log.fetchNextPage()} loading={log.isFetchingNextPage}>
            Показать ещё
          </Button>
        </Group>
      )}
    </Stack>
  );
}
