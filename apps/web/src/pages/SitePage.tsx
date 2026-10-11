// Площадка: закреплённые за ней устройства (US-206) и роли на ней
// (US-207, US-208, FR-55, FR-56).
//
// Устройства площадки видит каждый, кому видна площадка. Роли на площадке
// (listSiteRoles, site.administer) — владелец, администраторы организации
// и администратор этой площадки; выдают, меняют и отзывают их только
// владелец и администраторы организации (manageSites, решение Р-5):
// администратор площадки видит, у кого есть доступ, но назначить себя или
// других не может. Роль на площадке объединяется с ролью в организации —
// действует более широкая (FR-56).
import {
  Alert,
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
  Title,
} from '@mantine/core';
import { useState, type SubmitEvent } from 'react';
import { Link, useParams } from 'react-router';
import { ConnectivityBadge } from '../components/ConnectivityBadge.tsx';
import { ErrorAlert } from '../components/ErrorAlert.tsx';
import { useDeviceRows } from '../devices.ts';
import { errorMessage } from '../errors.ts';
import { formatDateTime } from '../format.ts';
import { memberName, roleLabel, useMembers } from '../members.ts';
import { PATHS, devicePath } from '../paths.ts';
import { SITE_ROLES, can, useAccess, type SiteRole } from '../permissions.ts';
import { useCurrentUser, useOrganizationId } from '../session.ts';
import { SITE_ROLE_LABELS } from '../roles.ts';
import {
  siteRoleError,
  useGrantSiteRole,
  useRevokeSiteRole,
  useSiteRoles,
  useSites,
  type Site,
} from '../sites.ts';

function siteRoleOptions() {
  return SITE_ROLES.map((role) => ({ value: role, label: SITE_ROLE_LABELS[role].label }));
}

function SiteDevices({ orgId, siteId }: { orgId: string; siteId: string }) {
  const rows = useDeviceRows(orgId);
  const own = rows.data?.filter((row) => row.device.siteId === siteId);
  return (
    <Stack gap="sm">
      <Title order={3}>Устройства площадки</Title>
      {rows.isPending && <Loader size="sm" aria-label="Загрузка устройств" />}
      {rows.isError && <ErrorAlert error={rows.error} title="Не удалось загрузить устройства" />}
      {own?.length === 0 && (
        <Paper withBorder p="md">
          <Text c="dimmed">
            За площадкой не закреплено ни одного устройства. Закрепить устройство можно на его странице или в перечне
            устройств.
          </Text>
        </Paper>
      )}
      {own && own.length > 0 && (
        <Table.ScrollContainer minWidth={480}>
          <Table striped verticalSpacing="sm">
            <Table.Thead>
              <Table.Tr>
                <Table.Th>Устройство</Table.Th>
                <Table.Th>Серийный номер</Table.Th>
                <Table.Th>Связь</Table.Th>
              </Table.Tr>
            </Table.Thead>
            <Table.Tbody>
              {own.map((row) => (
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
                </Table.Tr>
              ))}
            </Table.Tbody>
          </Table>
        </Table.ScrollContainer>
      )}
    </Stack>
  );
}

interface SiteRolesProps {
  orgId: string;
  site: Site;
  /** Выдавать, менять и отзывать роли (manageSites); иначе — только перечень. */
  canManage: boolean;
}

function SiteRoles({ orgId, site, canManage }: SiteRolesProps) {
  const user = useCurrentUser();
  const grants = useSiteRoles(orgId, site.siteId, true);
  // Участники — для выбора, кому выдать роль, и для имён: перечень
  // участников (organization.view) есть у всех, кто роли выдаёт.
  const members = useMembers(orgId, canManage);
  const grant = useGrantSiteRole(orgId, site.siteId, user.userId);
  const revoke = useRevokeSiteRole(orgId, site.siteId, user.userId);
  const [userId, setUserId] = useState('');
  const [role, setRole] = useState<SiteRole>('viewer');

  const byId = new Map(members.data?.map((m) => [m.userId, m]));
  const granted = new Set(grants.data?.map((g) => g.userId));
  const candidates = members.data?.filter((m) => !granted.has(m.userId)) ?? [];
  // Выбранный участник мог получить роль (перечень обновился): тогда —
  // первый из оставшихся.
  const chosen = candidates.some((m) => m.userId === userId) ? userId : (candidates[0]?.userId ?? '');

  const submit = (event: SubmitEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (chosen === '') return;
    grant.mutate({ userId: chosen, role });
  };

  const failed = grant.isError ? grant.error : revoke.isError ? revoke.error : null;

  return (
    <Stack gap="sm">
      <Title order={3}>Роли на площадке</Title>
      <Text size="sm" c="dimmed">
        Роль на площадке даёт доступ только к её устройствам, правилам и тревогам и объединяется с ролью в организации —
        действует более широкая. Участнику без роли организации (раздел «Участники») доступны только площадки, на
        которых у него есть роли.
      </Text>
      {canManage && (
        <Paper withBorder p="md">
          <form onSubmit={submit} noValidate>
            <Group align="flex-end" gap="sm" wrap="wrap">
              <NativeSelect
                label="Участник"
                data={candidates.map((m) => ({ value: m.userId, label: `${memberName(m)} — ${roleLabel(m.role)}` }))}
                value={chosen}
                onChange={(event) => {
                  setUserId(event.currentTarget.value);
                }}
                disabled={candidates.length === 0}
                miw={280}
              />
              <NativeSelect
                label="Роль на площадке"
                data={siteRoleOptions()}
                value={role}
                onChange={(event) => {
                  setRole(event.currentTarget.value as SiteRole);
                }}
              />
              <Button type="submit" loading={grant.isPending && grant.variables.userId === chosen} disabled={chosen === ''}>
                Выдать роль
              </Button>
            </Group>
            <Text size="xs" c="dimmed" mt={4}>
              {SITE_ROLE_LABELS[role].description}
            </Text>
          </form>
        </Paper>
      )}
      {failed != null && (
        <Alert color="red" title="Роль не изменена" role="alert">
          {siteRoleError(failed) ?? errorMessage(failed)}
        </Alert>
      )}
      {grants.isPending && <Loader size="sm" aria-label="Загрузка ролей" />}
      {grants.isError && <ErrorAlert error={grants.error} title="Не удалось загрузить роли" />}
      {grants.data?.length === 0 && <Text c="dimmed">Ролей на площадке пока нет: её видят только роли организации.</Text>}
      {grants.data && grants.data.length > 0 && (
        <Table.ScrollContainer minWidth={560}>
          <Table striped verticalSpacing="sm">
            <Table.Thead>
              <Table.Tr>
                <Table.Th>Участник</Table.Th>
                <Table.Th>Роль на площадке</Table.Th>
                <Table.Th>Выдана</Table.Th>
                {canManage && <Table.Th aria-label="Действия" />}
              </Table.Tr>
            </Table.Thead>
            <Table.Tbody>
              {grants.data.map((g) => {
                const member = byId.get(g.userId);
                const name = member ? memberName(member) : (g.email ?? g.userId);
                return (
                  <Table.Tr key={g.userId}>
                    <Table.Td>
                      <Group gap="xs" wrap="nowrap">
                        <Text fw={500}>{name}</Text>
                        {g.userId === user.userId && (
                          <Badge variant="light" size="sm">
                            вы
                          </Badge>
                        )}
                      </Group>
                      {member?.displayName && (
                        <Text size="xs" c="dimmed">
                          {member.email}
                        </Text>
                      )}
                    </Table.Td>
                    <Table.Td>
                      {canManage ? (
                        <NativeSelect
                          aria-label={`Роль ${name} на площадке`}
                          data={siteRoleOptions()}
                          value={g.role}
                          disabled={grant.isPending}
                          onChange={(event) => {
                            grant.mutate({ userId: g.userId, role: event.currentTarget.value as SiteRole });
                          }}
                          size="xs"
                          w={220}
                        />
                      ) : (
                        SITE_ROLE_LABELS[g.role].label
                      )}
                    </Table.Td>
                    <Table.Td>{formatDateTime(g.grantedAt)}</Table.Td>
                    {canManage && (
                      <Table.Td>
                        <Group justify="flex-end">
                          <Button
                            size="xs"
                            variant="subtle"
                            color="red"
                            aria-label={`Отозвать роль ${name}`}
                            loading={revoke.isPending && revoke.variables === g.userId}
                            onClick={() => {
                              revoke.mutate(g.userId);
                            }}
                          >
                            Отозвать
                          </Button>
                        </Group>
                      </Table.Td>
                    )}
                  </Table.Tr>
                );
              })}
            </Table.Tbody>
          </Table>
        </Table.ScrollContainer>
      )}
    </Stack>
  );
}

export function SitePage() {
  const orgId = useOrganizationId();
  const { siteId = '' } = useParams();
  const access = useAccess();
  const sites = useSites(orgId);
  const site = sites.data?.find((s) => s.siteId === siteId);
  const role = access.siteRoles.get(siteId);

  return (
    <Stack>
      <Anchor component={Link} to={PATHS.sites} size="sm">
        ← Площадки
      </Anchor>
      {sites.isPending && (
        <Center p="xl">
          <Loader aria-label="Загрузка площадки" />
        </Center>
      )}
      {sites.isError && <ErrorAlert error={sites.error} title="Не удалось загрузить площадку" />}
      {/* Перечень площадок уже сужен до области действия: площадки нет в
          нём — её нет вовсе или она недоступна (FR-51, без различия). */}
      {sites.data && !site && (
        <Alert color="gray" title="Площадка недоступна" role="alert">
          Площадки нет, либо она вне вашей области действия.
        </Alert>
      )}
      {site && (
        <>
          <div>
            <Title order={2}>{site.name}</Title>
            {site.description && (
              <Text size="sm" c="dimmed">
                {site.description}
              </Text>
            )}
            {role && (
              <Text size="sm" mt={4}>
                Ваша роль на площадке: {SITE_ROLE_LABELS[role].label.toLowerCase()}
              </Text>
            )}
          </div>
          <SiteDevices orgId={orgId} siteId={siteId} />
          {can(access, 'administerSite', siteId) && (
            <SiteRoles orgId={orgId} site={site} canManage={can(access, 'manageSites')} />
          )}
        </>
      )}
    </Stack>
  );
}
