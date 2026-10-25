// Журнал действий в организации (US-705, FR-35a; R2.7.1): кто из
// участников или какая автоматика что сделали, над каким объектом и
// когда. Действий сотрудников платформы здесь нет — они в журнале
// операторов.
//
// Раздел виден только владельцу (organization.manage_billing); на
// тарифе без журнала сервер отвечает 403 plan-feature-unavailable, и
// экран вместо таблицы объясняет, на каких тарифах журнал доступен.
// Отбор — вид действия и участник (?action=, ?actorUserId=); новые
// первыми, постранично — «Показать ещё».
import { Anchor, Badge, Button, Center, Group, Loader, NativeSelect, Paper, Stack, Table, Text, Title } from '@mantine/core';
import { Link, useSearchParams } from 'react-router';
import {
  ACTIVITY_ACTIONS,
  ACTIVITY_TARGETS,
  FILTER_ACTIONS,
  actorOf,
  isPlanUnavailable,
  reasonLabel,
  useActivityLog,
  type ActivityAction,
  type ActivityEntry,
} from '../activityLog.ts';
import { ErrorAlert } from '../components/ErrorAlert.tsx';
import { errorMessage } from '../errors.ts';
import { formatDateTime } from '../format.ts';
import { memberName, useMembers } from '../members.ts';
import { PATHS, sitePath } from '../paths.ts';
import { useCurrentUser, useOrganizationId } from '../session.ts';
import { useSites } from '../sites.ts';

function isAction(value: string | null): value is ActivityAction {
  return value !== null && value in ACTIVITY_ACTIONS;
}

/** Объект действия: тип, площадка и основание. */
function Target({ entry, siteName }: { entry: ActivityEntry; siteName: string | undefined }) {
  const reason = reasonLabel(entry.reasonCode);
  return (
    <Stack gap={2}>
      <Text>{ACTIVITY_TARGETS[entry.targetType]}</Text>
      {entry.siteId != null && (
        <Anchor component={Link} to={sitePath(entry.siteId)} size="xs">
          {siteName ?? 'Площадка'}
        </Anchor>
      )}
      {reason && (
        <Text size="xs" c="dimmed">
          основание: {reason}
        </Text>
      )}
    </Stack>
  );
}

export function ActivityLogPage() {
  const orgId = useOrganizationId();
  const user = useCurrentUser();
  const [params, setParams] = useSearchParams();
  const rawAction = params.get('action');
  const action = isAction(rawAction) ? rawAction : '';
  const actorUserId = params.get('actorUserId') ?? '';
  const log = useActivityLog(orgId, { action, actorUserId });
  const members = useMembers(orgId);
  const sites = useSites(orgId);

  const siteNames = new Map((sites.data ?? []).map((s) => [s.siteId, s.name]));
  const entries = log.data?.pages.flatMap((p) => p.items) ?? [];
  const filtered = action !== '' || actorUserId !== '';
  const setFilter = (next: { action: string; actorUserId: string }) => {
    setParams({
      ...(next.action === '' ? {} : { action: next.action }),
      ...(next.actorUserId === '' ? {} : { actorUserId: next.actorUserId }),
    });
  };

  return (
    <Stack>
      <Group justify="space-between">
        <Title order={2}>Журнал действий</Title>
        {log.isFetching && !log.isPending && <Loader size="sm" aria-label="Обновление журнала" />}
      </Group>

      {log.isError && isPlanUnavailable(log.error) ? (
        <Paper withBorder p="xl">
          <Stack gap="xs">
            <Text>{errorMessage(log.error)}</Text>
            <Anchor component={Link} to={PATHS.organization}>
              Тариф организации
            </Anchor>
          </Stack>
        </Paper>
      ) : (
        <>
          <Paper withBorder p="sm">
            <Group align="flex-end" gap="sm" wrap="wrap">
              <NativeSelect
                label="Действие"
                data={[
                  { value: '', label: 'Все действия' },
                  ...FILTER_ACTIONS.map((a) => ({ value: a, label: ACTIVITY_ACTIONS[a] })),
                ]}
                value={action}
                onChange={(event) => {
                  setFilter({ action: event.currentTarget.value, actorUserId });
                }}
              />
              <NativeSelect
                label="Участник"
                description="Действия автоматики — только без отбора по участнику"
                data={[
                  { value: '', label: 'Все участники и автоматика' },
                  ...(members.data ?? []).map((m) => ({ value: m.userId, label: memberName(m) })),
                ]}
                value={actorUserId}
                onChange={(event) => {
                  setFilter({ action, actorUserId: event.currentTarget.value });
                }}
              />
              {filtered && (
                <Button
                  variant="default"
                  onClick={() => {
                    setFilter({ action: '', actorUserId: '' });
                  }}
                >
                  Сбросить отбор
                </Button>
              )}
            </Group>
          </Paper>

          {log.isPending && (
            <Center p="xl">
              <Loader aria-label="Загрузка журнала" />
            </Center>
          )}
          {log.isError && <ErrorAlert error={log.error} title="Не удалось загрузить журнал" />}
          {log.data && entries.length === 0 && (
            <Paper withBorder p="xl">
              <Text c="dimmed">{filtered ? 'По этому отбору действий нет.' : 'Действий пока не было.'}</Text>
            </Paper>
          )}
          {entries.length > 0 && (
            <Table.ScrollContainer minWidth={820}>
              <Table striped verticalSpacing="sm">
                <Table.Thead>
                  <Table.Tr>
                    <Table.Th>Время</Table.Th>
                    <Table.Th>Кто</Table.Th>
                    <Table.Th>Действие</Table.Th>
                    <Table.Th>Объект</Table.Th>
                  </Table.Tr>
                </Table.Thead>
                <Table.Tbody>
                  {entries.map((entry) => {
                    const actor = actorOf(entry, user.userId);
                    return (
                      <Table.Tr key={entry.id}>
                        <Table.Td>{formatDateTime(entry.occurredAt)}</Table.Td>
                        <Table.Td>
                          <Group gap="xs">
                            <Text>{actor.name}</Text>
                            {entry.actorType === 'system' && (
                              <Badge variant="light" color="gray">
                                автоматика
                              </Badge>
                            )}
                          </Group>
                          {actor.note && entry.actorType === 'user' && (
                            <Text size="xs" c="dimmed">
                              {actor.note}
                            </Text>
                          )}
                        </Table.Td>
                        <Table.Td>{ACTIVITY_ACTIONS[entry.action]}</Table.Td>
                        <Table.Td>
                          <Target entry={entry} siteName={entry.siteId == null ? undefined : siteNames.get(entry.siteId)} />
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
        </>
      )}
    </Stack>
  );
}
