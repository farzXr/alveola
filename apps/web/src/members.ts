// Участники организации и приглашения (US-201, US-211, FR-7, FR-8, FR-49,
// FR-50) и приём приглашения по ссылке из письма.
//
// Правила контракта и сервера (R0.4.8–R0.4.11), на которые опирается
// экран:
//   - listMembers — активные участники (право organization.view, видят
//     все роли организации; участнику только с ролями на площадках —
//     404); приглашения, их отзыв, смена роли и исключение —
//     organization.administer (владелец и администратор, решение Р-5);
//   - роль организации можно снять (updateMemberRole с role: none,
//     контракт 1.3.24): область действия участника — только площадки, на
//     которых у него есть роли (FR-55);
//   - роль владельца назначает и отзывает только владелец (иначе 403);
//   - последнего владельца нельзя понизить или исключить — 409, причина
//     в detail (FR-50);
//   - приглашение занимает место пользователя до принятия, отзыва или
//     истечения: сверх предела тарифа — 429 quota-exceeded с полем quota
//     (FR-11a, US-214); на адрес уже действует приглашение или он
//     принадлежит участнику — 409;
//   - acceptInvitation: неверный, истёкший, использованный, отозванный
//     токен и приглашение на другой адрес — один ответ 404; учётная
//     запись уже в организации — 409.
import { ApiError, unwrap, type Schema } from '@alveola/api-client';
import { useMutation, useQuery, useQueryClient, type QueryClient } from '@tanstack/react-query';
import { api } from './api.ts';
import { MAX_PAGE, collectPages } from './pagination.ts';
import type { MemberRole, OrgRole } from './permissions.ts';
import { ROLES, type RoleInfo } from './roles.ts';
import { sessionQueryKey } from './session.ts';
import { usageQueryKey } from './usage.ts';

export type Member = Schema<'Member'>;
export type Invitation = Schema<'Invitation'>;

/** Снятие роли организации в выборе роли участника (MemberRoleAssignment none). */
export const NO_ORG_ROLE: RoleInfo = {
  label: 'Без роли организации',
  description: 'доступ только к площадкам, где есть роль',
};

/** Подпись и пояснение назначаемой роли участника, в том числе none. */
export function memberRoleInfo(role: MemberRole): RoleInfo {
  return role === 'none' ? NO_ORG_ROLE : ROLES[role];
}

/**
 * Роль участника по-русски. Роли уровня организации может не быть
 * (контракт 1.3.24, R1.3.6): область действия такого участника — только
 * площадки, на которых у него есть роли.
 */
export function roleLabel(role: OrgRole | undefined): string {
  return role ? ROLES[role].label : 'Только площадки';
}

/** Подпись участника: имя из учётной записи, без него — адрес. */
export function memberName(member: Pick<Member, 'displayName' | 'email'>): string {
  return member.displayName ?? member.email;
}

export function membersQueryKey(orgId: string) {
  return ['members', orgId] as const;
}

/**
 * Участники организации — все страницы (участников не больше предела
 * тарифа). enabled = false — перечень этому пользователю не нужен или
 * недоступен (роль только на площадках: сервер ответил бы 404).
 */
export function useMembers(orgId: string, enabled = true) {
  return useQuery({
    queryKey: membersQueryKey(orgId),
    queryFn: () =>
      collectPages((cursor) =>
        unwrap(api.GET('/organizations/{orgId}/members', { params: { path: { orgId }, query: { limit: MAX_PAGE, cursor } } })),
      ),
    enabled,
  });
}

export function invitationsQueryKey(orgId: string) {
  return ['invitations', orgId] as const;
}

/**
 * Действующие приглашения. Запрос только при праве (enabled): прочим
 * ролям listInvitations отвечает 403, и раздел им не показывается.
 */
export function useInvitations(orgId: string, enabled: boolean) {
  return useQuery({
    queryKey: invitationsQueryKey(orgId),
    queryFn: () =>
      collectPages((cursor) =>
        unwrap(
          api.GET('/organizations/{orgId}/invitations', { params: { path: { orgId }, query: { limit: MAX_PAGE, cursor } } }),
        ),
      ),
    enabled,
  });
}

/**
 * Состав организации изменился: перечни участников и приглашений и
 * использование пределов (места пользователей — участники и действующие
 * приглашения) перечитываются в фоне.
 */
function invalidateTeam(queryClient: QueryClient, orgId: string): void {
  for (const queryKey of [membersQueryKey(orgId), invitationsQueryKey(orgId), usageQueryKey(orgId)]) {
    void queryClient.invalidateQueries({ queryKey });
  }
}

export interface InviteInput {
  email: string;
  role: OrgRole;
}

/** Приглашение (createInvitation): письмо со ссылкой уходит приглашённому. */
export function useInvite(orgId: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (input: InviteInput) =>
      unwrap(api.POST('/organizations/{orgId}/invitations', { params: { path: { orgId } }, body: input })),
    onSuccess: () => {
      invalidateTeam(queryClient, orgId);
    },
  });
}

/** Отзыв приглашения: 404 — уже принято, отозвано или истекло, перечень всё равно перечитывается. */
export function useRevokeInvitation(orgId: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (invitationId: string) =>
      unwrap(
        api.DELETE('/organizations/{orgId}/invitations/{invitationId}', { params: { path: { orgId, invitationId } } }),
      ),
    onSettled: () => {
      invalidateTeam(queryClient, orgId);
    },
  });
}

export interface RoleChange {
  userId: string;
  /** Новая роль организации; none — снять её (остаются роли на площадках). */
  role: MemberRole;
}

/**
 * Смена роли (updateMemberRole). Новая роль действует со следующего
 * запроса участника; свою роль сервер меняет так же, и тогда
 * перечитывается сессия — orgRole в ней определяет кнопки экранов.
 */
export function useUpdateMemberRole(orgId: string, selfId: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ userId, role }: RoleChange) =>
      unwrap(
        api.PATCH('/organizations/{orgId}/members/{userId}', { params: { path: { orgId, userId } }, body: { role } }),
      ),
    onSettled: (_member, _error, { userId }) => {
      void queryClient.invalidateQueries({ queryKey: membersQueryKey(orgId) });
      if (userId === selfId) void queryClient.invalidateQueries({ queryKey: sessionQueryKey });
    },
  });
}

/** Исключение участника (removeMember): учётная запись отключается, сессии завершаются. */
export function useRemoveMember(orgId: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (userId: string) =>
      unwrap(api.DELETE('/organizations/{orgId}/members/{userId}', { params: { path: { orgId, userId } } })),
    onSettled: () => {
      invalidateTeam(queryClient, orgId);
    },
  });
}

/**
 * Пояснение отказа приглашения. 409 у createInvitation — без пояснения
 * сервера (общий detail «Операция нарушает ограничение»), поэтому текст —
 * по описанию ответа в контракте. 429 quota-exceeded и 422 сюда не
 * попадают: первое называет errorMessage по полю quota, второе — поля
 * формы.
 */
export function inviteError(error: unknown): string | undefined {
  if (!(error instanceof ApiError)) return undefined;
  if (error.status === 409) {
    return 'На этот адрес уже действует приглашение в организацию, либо он принадлежит её участнику.';
  }
  if (error.status === 403) {
    return 'Недостаточно прав: приглашают владелец и администраторы, а с ролью «Владелец» — только владелец.';
  }
  return undefined;
}

/** Пояснение отказа отзыва: 404 — приглашение уже не действует. */
export function revokeError(error: unknown): string | undefined {
  if (error instanceof ApiError && error.status === 404) {
    return 'Приглашение уже принято, отозвано или истекло. Перечень обновлён.';
  }
  return undefined;
}

/**
 * Пояснение отказа смены роли и исключения. 409 (последний владелец)
 * сервер объясняет сам — detail показывает errorMessage; 403 — роль
 * владельца трогает только владелец (роль пользователя могли сменить,
 * пока страница открыта); 404 — участник уже исключён.
 */
export function memberError(error: unknown): string | undefined {
  if (!(error instanceof ApiError)) return undefined;
  if (error.status === 403) return 'Недостаточно прав: роль владельца назначает, меняет и отзывает только владелец.';
  if (error.status === 404) return 'Участника уже нет в организации. Перечень обновлён.';
  return undefined;
}

// --- Приём приглашения -----------------------------------------------------

/** Приём приглашения по токену из ссылки письма (acceptInvitation). */
export function useAcceptInvitation() {
  return useMutation({
    mutationFn: (token: string) => unwrap(api.POST('/invitations/{token}/accept', { params: { path: { token } } })),
  });
}

/** Пояснение отказа приёма: 404 — все причины одним ответом, 409 — учётная запись уже в организации. */
export function acceptError(error: unknown): string | undefined {
  if (!(error instanceof ApiError)) return undefined;
  if (error.status === 404) {
    return (
      'Приглашение недействительно: ссылка неверна, срок приглашения истёк, оно уже принято или отозвано, ' +
      'либо вы вошли учётной записью с другим адресом. Войдите с адресом, на который пришло письмо, или попросите ' +
      'администратора организации пригласить вас снова.'
    );
  }
  if (error.status === 409) {
    return 'Учётная запись уже состоит в организации. Чтобы принять приглашение, войдите другой учётной записью.';
  }
  return undefined;
}
