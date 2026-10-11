// Участники организации и приглашения (US-201, US-211, US-214; FR-7,
// FR-8, FR-49, FR-50, FR-11a).
//
// Перечень участников видят все роли. Приглашение, перечень приглашений с
// отзывом, смена роли и исключение — владельцу и администраторам
// (organization.administer); роль владельца назначает, меняет и отзывает
// только владелец, поэтому администратор не видит «Владелец» в выборе и
// не может изменить или исключить владельца (grantableRoles). Роль
// организации можно снять — «Без роли организации» (role: none, FR-55):
// участнику остаются только площадки, на которых у него есть роли
// (выдаются на странице площадки, R1.3.12). Места пользователей —
// участники и действующие приглашения: занятость и предупреждение о
// пределе показываются над формой приглашения.
import {
  Alert,
  Badge,
  Button,
  Center,
  Group,
  Loader,
  Modal,
  NativeSelect,
  Paper,
  Stack,
  Table,
  Text,
  TextInput,
  Title,
} from '@mantine/core';
import { fieldErrors } from '@alveola/api-client';
import { useState, type SubmitEvent } from 'react';
import { ErrorAlert } from '../components/ErrorAlert.tsx';
import { errorMessage } from '../errors.ts';
import { formatDateTime } from '../format.ts';
import {
  inviteError,
  memberError,
  memberName,
  memberRoleInfo,
  revokeError,
  roleLabel,
  useInvitations,
  useInvite,
  useMembers,
  useRemoveMember,
  useRevokeInvitation,
  useUpdateMemberRole,
  type Member,
} from '../members.ts';
import { assignableRoles, grantableRoles, useCan, type MemberRole, type OrgRole } from '../permissions.ts';
import { ROLES } from '../roles.ts';
import { useCurrentUser, useOrganizationId } from '../session.ts';
import { usageRows, useUsage, warningText } from '../usage.ts';

function roleOptions(roles: readonly MemberRole[]) {
  return roles.map((role) => ({ value: role, label: memberRoleInfo(role).label }));
}

/** Места пользователей тарифа: занято, предел и предупреждение сервера. */
function Seats({ orgId }: { orgId: string }) {
  const usage = useUsage(orgId);
  const users = usage.data ? usageRows(usage.data).find((row) => row.resource === 'users') : undefined;
  if (!users) return null;
  return (
    <Stack gap={4}>
      <Text size="sm">
        Занято мест пользователей: {users.current} из {users.limit}
        {users.note ? ` — ${users.note}` : ''}.
      </Text>
      {users.warning && (
        <Alert color={users.warning.exhausted ? 'red' : 'yellow'} role="alert">
          {warningText(users.warning)}
        </Alert>
      )}
    </Stack>
  );
}

function InviteForm({ orgId, actorRole }: { orgId: string; actorRole: OrgRole | undefined }) {
  const invite = useInvite(orgId);
  const [email, setEmail] = useState('');
  // По умолчанию — наименее привилегированная роль (контракт,
  // InvitationRequest.role, бизнес-правило BRD §4).
  const [role, setRole] = useState<OrgRole>('viewer');
  const [missing, setMissing] = useState(false);
  const [sentTo, setSentTo] = useState<string | null>(null);

  const fields = fieldErrors(invite.error);
  const formError = invite.isError && fields.email === undefined && fields.role === undefined;

  const onSubmit = (event: SubmitEvent<HTMLFormElement>) => {
    event.preventDefault();
    const address = email.trim();
    setMissing(address === '');
    setSentTo(null);
    if (address === '') return;
    invite.mutate(
      { email: address, role },
      {
        onSuccess: (invitation) => {
          setSentTo(invitation.email);
          setEmail('');
        },
      },
    );
  };

  return (
    <Paper withBorder p="md">
      <Stack gap="sm">
        <Title order={4}>Пригласить участника</Title>
        <Seats orgId={orgId} />
        <form onSubmit={onSubmit} noValidate>
          <Group align="flex-start" gap="sm" wrap="wrap">
            <TextInput
              label="Адрес электронной почты"
              type="email"
              value={email}
              onChange={(event) => {
                setEmail(event.currentTarget.value);
              }}
              error={missing ? 'Укажите адрес' : fields.email}
              miw={260}
            />
            <NativeSelect
              label="Роль"
              data={roleOptions(grantableRoles(actorRole))}
              value={role}
              onChange={(event) => {
                setRole(event.currentTarget.value as OrgRole);
              }}
              description={ROLES[role].description}
              error={fields.role}
            />
            <Button type="submit" mt={25} loading={invite.isPending}>
              Пригласить
            </Button>
          </Group>
        </form>
        {sentTo && (
          <Alert color="green" role="status">
            Приглашение отправлено на {sentTo}. Ссылка в письме действует ограниченное время; до принятия
            приглашение занимает место пользователя.
          </Alert>
        )}
        {formError && (
          <Alert color="red" title="Приглашение не отправлено" role="alert">
            {inviteError(invite.error) ?? errorMessage(invite.error)}
          </Alert>
        )}
      </Stack>
    </Paper>
  );
}

function Invitations({ orgId }: { orgId: string }) {
  const invitations = useInvitations(orgId, true);
  const revoke = useRevokeInvitation(orgId);
  const pending = invitations.data?.filter((i) => i.status === 'pending') ?? [];

  return (
    <Stack gap="sm">
      <Title order={3}>Приглашения</Title>
      {invitations.isPending && <Loader size="sm" aria-label="Загрузка приглашений" />}
      {invitations.isError && <ErrorAlert error={invitations.error} title="Не удалось загрузить приглашения" />}
      {revoke.isError && (
        <Alert color="red" title="Приглашение не отозвано" role="alert">
          {revokeError(revoke.error) ?? errorMessage(revoke.error)}
        </Alert>
      )}
      {invitations.data && pending.length === 0 && <Text c="dimmed">Действующих приглашений нет.</Text>}
      {pending.length > 0 && (
        <Table.ScrollContainer minWidth={560}>
          <Table striped verticalSpacing="sm">
            <Table.Thead>
              <Table.Tr>
                <Table.Th>Адрес</Table.Th>
                <Table.Th>Роль</Table.Th>
                <Table.Th>Действует до</Table.Th>
                <Table.Th aria-label="Действия" />
              </Table.Tr>
            </Table.Thead>
            <Table.Tbody>
              {pending.map((invitation) => (
                <Table.Tr key={invitation.id}>
                  <Table.Td>{invitation.email}</Table.Td>
                  <Table.Td>{ROLES[invitation.role].label}</Table.Td>
                  <Table.Td>{formatDateTime(invitation.expiresAt)}</Table.Td>
                  <Table.Td>
                    <Group justify="flex-end">
                      <Button
                        size="xs"
                        variant="subtle"
                        color="red"
                        aria-label={`Отозвать приглашение ${invitation.email}`}
                        loading={revoke.isPending && revoke.variables === invitation.id}
                        onClick={() => {
                          revoke.mutate(invitation.id);
                        }}
                      >
                        Отозвать
                      </Button>
                    </Group>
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

interface RemoveDialogProps {
  orgId: string;
  opened: boolean;
  member: Member | null;
  self: boolean;
  onClose: () => void;
}

/** Исключение с подтверждением: последствия для учётной записи и сессий. */
function RemoveDialog({ orgId, opened, member, self, onClose }: RemoveDialogProps) {
  const remove = useRemoveMember(orgId);
  return (
    <Modal
      opened={opened}
      onClose={onClose}
      onExitTransitionEnd={() => {
        remove.reset();
      }}
      title="Исключение участника"
    >
      {member && (
        <Stack>
          <Text>
            Исключить {memberName(member)} ({member.email}, {roleLabel(member.role).toLowerCase()}) из организации?
          </Text>
          <Text size="sm">
            Учётная запись будет отключена, роль отозвана, открытые сеансы завершены. Вернуть участника можно только
            новым приглашением.
            {self && ' Вы исключаете себя: после этого вход в организацию станет невозможен.'}
          </Text>
          {remove.isError && (
            <Alert color="red" title="Участник не исключён" role="alert">
              {memberError(remove.error) ?? errorMessage(remove.error)}
            </Alert>
          )}
          <Group justify="flex-end">
            <Button variant="default" onClick={onClose}>
              Отмена
            </Button>
            <Button
              color="red"
              loading={remove.isPending}
              onClick={() => {
                remove.mutate(member.userId, { onSuccess: onClose });
              }}
            >
              Исключить
            </Button>
          </Group>
        </Stack>
      )}
    </Modal>
  );
}

export function MembersPage() {
  const orgId = useOrganizationId();
  const user = useCurrentUser();
  const canManage = useCan('manageMembers');
  const members = useMembers(orgId);
  const changeRole = useUpdateMemberRole(orgId, user.userId);
  // Как у отвязки (R0.9.5): участник окна хранится отдельно от opened,
  // чтобы содержимое не исчезало, пока окно гаснет; session — ключ окна.
  const [removing, setRemoving] = useState<Member | null>(null);
  const [opened, setOpened] = useState(false);
  const [session, setSession] = useState(0);

  return (
    <Stack>
      <Title order={2}>Участники</Title>
      {canManage && <InviteForm orgId={orgId} actorRole={user.orgRole} />}

      {canManage && (
        <Text size="sm" c="dimmed">
          «Без роли организации» — участнику доступны только площадки, на которых у него есть роли; роли на площадках
          выдаются на странице площадки (раздел «Площадки»).
        </Text>
      )}
      {changeRole.isError && (
        <Alert color="red" title="Роль не изменена" role="alert">
          {memberError(changeRole.error) ?? errorMessage(changeRole.error)}
        </Alert>
      )}
      {members.isPending && (
        <Center p="xl">
          <Loader aria-label="Загрузка участников" />
        </Center>
      )}
      {members.isError && <ErrorAlert error={members.error} title="Не удалось загрузить участников" />}
      {members.data && (
        <Table.ScrollContainer minWidth={640}>
          <Table striped verticalSpacing="sm">
            <Table.Thead>
              <Table.Tr>
                <Table.Th>Участник</Table.Th>
                <Table.Th>Роль</Table.Th>
                <Table.Th>В организации с</Table.Th>
                {canManage && <Table.Th aria-label="Действия" />}
              </Table.Tr>
            </Table.Thead>
            <Table.Tbody>
              {members.data.map((member) => {
                const roles = assignableRoles(user.orgRole, member.role);
                const self = member.userId === user.userId;
                const name = memberName(member);
                return (
                  <Table.Tr key={member.userId}>
                    <Table.Td>
                      {/* Badge — блочный элемент: внутри Text (<p>) он
                          дал бы недопустимую разметку. */}
                      <Group gap="xs" wrap="nowrap">
                        <Text fw={500}>{name}</Text>
                        {self && (
                          <Badge variant="light" size="sm">
                            вы
                          </Badge>
                        )}
                      </Group>
                      {member.displayName && (
                        <Text size="xs" c="dimmed">
                          {member.email}
                        </Text>
                      )}
                    </Table.Td>
                    <Table.Td>
                      {/* Участник без роли организации — значение none:
                          роль ему назначают тем же выбором. */}
                      {roles.length > 0 ? (
                        <NativeSelect
                          aria-label={`Роль ${name}`}
                          data={roleOptions(roles)}
                          value={member.role ?? 'none'}
                          disabled={changeRole.isPending}
                          onChange={(event) => {
                            changeRole.mutate({ userId: member.userId, role: event.currentTarget.value as MemberRole });
                          }}
                          size="xs"
                          w={220}
                        />
                      ) : (
                        roleLabel(member.role)
                      )}
                    </Table.Td>
                    <Table.Td>{member.joinedAt ? formatDateTime(member.joinedAt) : '—'}</Table.Td>
                    {canManage && (
                      <Table.Td>
                        {roles.length > 0 && (
                          <Group justify="flex-end">
                            <Button
                              size="xs"
                              variant="subtle"
                              color="red"
                              aria-label={`Исключить ${name}`}
                              onClick={() => {
                                setRemoving(member);
                                setSession((n) => n + 1);
                                setOpened(true);
                              }}
                            >
                              Исключить
                            </Button>
                          </Group>
                        )}
                      </Table.Td>
                    )}
                  </Table.Tr>
                );
              })}
            </Table.Tbody>
          </Table>
        </Table.ScrollContainer>
      )}

      {canManage && <Invitations orgId={orgId} />}

      <RemoveDialog
        key={session}
        orgId={orgId}
        opened={opened}
        member={removing}
        self={removing?.userId === user.userId}
        onClose={() => {
          setOpened(false);
        }}
      />
    </Stack>
  );
}
