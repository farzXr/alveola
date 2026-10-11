// Какие действия показывать пользователю — по его роли в организации.
//
// Решение о доступе принимает сервер на каждый запрос (контракт, поле
// CurrentUser.orgRole: «для отображения»); клиент лишь не показывает
// кнопку, нажатие которой заведомо даст 403. Поэтому таблица ниже —
// копия схемы отношений для отображения (authorization-model.md,
// раздел 1.1; internal/platform/authz), а ответ 403 экраны всё равно
// обрабатывают: роль могли сменить, пока страница открыта.
import type { Schema } from '@alveola/api-client';
import { useCurrentUser } from './session.ts';

export type OrgRole = Schema<'Role'>;

/** Действие интерфейса и право контракта (x-required-permission), которое оно требует. */
export type Action =
  /** bindDevice — organization.administer. */
  | 'bindDevice'
  /** unbindDevice — device.manage. */
  | 'unbindDevice'
  /** createRule, updateRule, deleteRule — device.manage. */
  | 'manageRules'
  /** acknowledgeAlert — device.acknowledge. */
  | 'acknowledgeAlert'
  /**
   * listInvitations, createInvitation, revokeInvitation, updateMemberRole,
   * removeMember — organization.administer (решение Р-5: выдача ролей —
   * то же право, что администрирование).
   */
  | 'manageMembers'
  /** getSubscription — organization.manage_billing (FR-9). */
  | 'viewSubscription';

// device.manage = organization.administer, device.acknowledge =
// organization.operate (схема отношений: право устройства выводится из
// права организации). Наблюдатель (viewer) — только просмотр.
const ALLOWED: Record<Action, readonly OrgRole[]> = {
  bindDevice: ['owner', 'admin'],
  unbindDevice: ['owner', 'admin'],
  manageRules: ['owner', 'admin'],
  acknowledgeAlert: ['owner', 'admin', 'operator'],
  manageMembers: ['owner', 'admin'],
  // Подписка и оплата — только владелец (SA/10-role-policy.md); прочим
  // getSubscription отвечает 403, и раздел им не показывается.
  viewSubscription: ['owner'],
};

/** Разрешено ли действие роли; без роли (нет организации) — нет. */
export function can(role: OrgRole | undefined, action: Action): boolean {
  return role !== undefined && ALLOWED[action].includes(role);
}

/** Разрешено ли действие текущему пользователю. Вызывается под RequireAuth. */
export function useCan(action: Action): boolean {
  return can(useCurrentUser().orgRole, action);
}

/** Все роли организации — от старшей к младшей (порядок в списках выбора). */
export const ORG_ROLES: readonly OrgRole[] = ['owner', 'admin', 'operator', 'viewer'];

/**
 * Роли, которые actor может назначить участнику с ролью current (current
 * не задан — приглашение нового). Копия инварианта модели ролей сервера
 * (tenant domain.CanGrant): роль владельца назначает и отзывает только
 * владелец. Администратор не видит «Владелец» в выборе и не меняет роль
 * владельца — иначе он назначил бы владельцем себя, а сервер ответил бы
 * 403. Пустой перечень — роль участника этому пользователю не изменить.
 */
export function grantableRoles(actor: OrgRole | undefined, current?: OrgRole): OrgRole[] {
  if (!can(actor, 'manageMembers')) return [];
  if (actor === 'owner') return [...ORG_ROLES];
  if (current === 'owner') return [];
  return ORG_ROLES.filter((role) => role !== 'owner');
}
