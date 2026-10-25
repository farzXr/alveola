// Какие действия показывать пользователю — по его ролям в организации и
// на площадках.
//
// Решение о доступе принимает сервер на каждый запрос (контракт, поля
// CurrentUser.orgRole и siteGrants: «для отображения»); клиент лишь не
// показывает кнопку, нажатие которой заведомо даст 403. Поэтому таблицы
// ниже — копия схемы отношений для отображения (authorization-model.md,
// раздел 1; internal/platform/authz/permify/schema.perm), а ответ 403
// экраны всё равно обрабатывают: роль могли сменить, пока страница
// открыта.
//
// Права на площадке объединяются с правами в организации (FR-56): более
// широкое выигрывает. Право на устройство выводится из права площадки
// устройства и права организации, поэтому действие над устройством,
// правилом или тревогой проверяется с площадкой ресурса (Device.siteId,
// ThresholdRule.effectiveSiteId, Alert.siteId). Нераспределённое
// устройство (siteId = null) доступно только ролям организации (FR-10a).
import type { Schema } from '@alveola/api-client';
import { useMemo } from 'react';
import { useCurrentUser, type CurrentUser } from './session.ts';

export type OrgRole = Schema<'Role'>;
export type SiteRole = Schema<'SiteRole'>;
/** Назначаемая роль участника: роль организации или none — без неё (FR-8, FR-55). */
export type MemberRole = Schema<'MemberRoleAssignment'>;

/** Действие интерфейса и право контракта (x-required-permission), которое оно требует. */
export type Action =
  /** bindDevice — organization.administer. */
  | 'bindDevice'
  /** unbindDevice — device.manage. */
  | 'unbindDevice'
  /**
   * assignDeviceToSite, detachDeviceFromSite — device.manage; закрепление
   * сверх того требует site.administer на целевую площадку (R1.3.5).
   */
  | 'placeDevice'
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
  /**
   * createSite, deleteSite, grantSiteRole, revokeSiteRole —
   * organization.administer (Р-5: роли на площадках выдаёт тот же, кто
   * администрирует организацию, — иначе администратор площадки повысил
   * бы себя).
   */
  | 'manageSites'
  /** updateSite, listSiteRoles — site.administer. */
  | 'administerSite'
  /**
   * listMembers, getUsage — organization.view: роль организации любая,
   * роли только на площадках мало (сервер отвечает 404).
   */
  | 'viewOrganization'
  /**
   * Свои каналы оповещений и подписка на push: listContactChannels,
   * createContactChannel, verifyContactChannel, removeContactChannel,
   * getPushConfig — self (R1.3.8): любой участник с ролью организации
   * или хотя бы одной площадки.
   */
  | 'manageOwnChannels'
  /** getSubscription — organization.manage_billing (FR-9). */
  | 'viewSubscription'
  /**
   * getSsoConfig, updateSsoConfig — organization.manage_billing: федерацию
   * корпоративного провайдера настраивает только владелец (SA/10, R1.8.3).
   */
  | 'configureSso'
  /**
   * getPushPolicy, updatePushPolicy — organization.manage_billing: push
   * в организации включает и выключает только владелец (EN-R2.7c, R2.7.3).
   */
  | 'configurePush'
  /**
   * listActivityLog — organization.manage_billing: журнал действий в
   * организации видит только владелец (SA/10, US-705; R2.7.1).
   */
  | 'viewActivityLog';

// organization: permission X = перечень ролей организации. device.manage
// и site.administer у ролей организации — organization.administer,
// device.acknowledge — organization.operate.
const ORG_ALLOWED: Record<Action, readonly OrgRole[]> = {
  bindDevice: ['owner', 'admin'],
  unbindDevice: ['owner', 'admin'],
  placeDevice: ['owner', 'admin'],
  manageRules: ['owner', 'admin'],
  acknowledgeAlert: ['owner', 'admin', 'operator'],
  manageMembers: ['owner', 'admin'],
  manageSites: ['owner', 'admin'],
  administerSite: ['owner', 'admin'],
  viewOrganization: ['owner', 'admin', 'operator', 'viewer'],
  manageOwnChannels: ['owner', 'admin', 'operator', 'viewer'],
  // Подписка и оплата — только владелец (SA/10-role-policy.md); прочим
  // getSubscription отвечает 403, и раздел им не показывается.
  viewSubscription: ['owner'],
  // Настройка федерации — только владелец (SA/10-role-policy.md; R1.8.3).
  configureSso: ['owner'],
  // Выключатель push организации — только владелец (EN-R2.7c; R2.7.3).
  configurePush: ['owner'],
  // Журнал действий в организации — только владелец (SA/10; R2.7.1).
  viewActivityLog: ['owner'],
};

// site: permission X = роли площадки OR organization.X; device:
// manage = site.administer, acknowledge = site.operate. Действий
// организации (привязка, участники, площадки, подписка) роль площадки не
// даёт: их здесь нет. Свои каналы (self) — любой роли площадки: ресурс
// пользователя, а не площадки, поэтому раздел показывается по
// canSomewhere.
const SITE_ALLOWED: Partial<Record<Action, readonly SiteRole[]>> = {
  unbindDevice: ['admin'],
  placeDevice: ['admin'],
  manageRules: ['admin'],
  acknowledgeAlert: ['admin', 'operator'],
  administerSite: ['admin'],
  manageOwnChannels: ['admin', 'operator', 'viewer'],
};

/** Роли пользователя для отображения: в организации и по площадкам. */
export interface Access {
  /** Роль организации; undefined — нет (только площадки или нет организации). */
  orgRole: OrgRole | undefined;
  /** Роль на площадке по её идентификатору (siteGrants в GET /me). */
  siteRoles: ReadonlyMap<string, SiteRole>;
}

export function accessOf(user: Pick<CurrentUser, 'orgRole' | 'siteGrants'>): Access {
  return {
    orgRole: user.orgRole,
    siteRoles: new Map((user.siteGrants ?? []).map((grant) => [grant.siteId, grant.role])),
  };
}

function orgAllows(role: OrgRole | undefined, action: Action): boolean {
  return role !== undefined && ORG_ALLOWED[action].includes(role);
}

/**
 * Разрешено ли действие над ресурсом площадки siteId (устройство,
 * правило, тревога, сама площадка). Без площадки (не задана или ресурс
 * нераспределён) решают только роли организации.
 */
export function can(access: Access, action: Action, siteId?: string | null): boolean {
  if (orgAllows(access.orgRole, action)) return true;
  if (siteId == null) return false;
  const role = access.siteRoles.get(siteId);
  return role !== undefined && (SITE_ALLOWED[action]?.includes(role) ?? false);
}

/**
 * Разрешено ли действие хоть над чем-то — в организации или на одной из
 * площадок: показывать ли столбец действий над перечнем или раздел
 * навигации.
 */
export function canSomewhere(access: Access, action: Action): boolean {
  if (orgAllows(access.orgRole, action)) return true;
  return [...access.siteRoles.values()].some((role) => SITE_ALLOWED[action]?.includes(role) ?? false);
}

/** Роли текущего пользователя. Вызывается под RequireAuth. */
export function useAccess(): Access {
  const user = useCurrentUser();
  return useMemo(() => accessOf(user), [user]);
}

/** Разрешено ли действие текущему пользователю над ресурсом площадки siteId. */
export function useCan(action: Action, siteId?: string | null): boolean {
  return can(useAccess(), action, siteId);
}

/** Все роли организации — от старшей к младшей (порядок в списках выбора). */
export const ORG_ROLES: readonly OrgRole[] = ['owner', 'admin', 'operator', 'viewer'];

/** Роли на площадке — от старшей к младшей; владельца на площадке нет (FR-60). */
export const SITE_ROLES: readonly SiteRole[] = ['admin', 'operator', 'viewer'];

/**
 * Роли, которые actor может назначить участнику с ролью current (current
 * не задан — приглашение нового или участник без роли организации).
 * Копия инварианта модели ролей сервера (tenant domain.CanGrant): роль
 * владельца назначает и отзывает только владелец. Администратор не видит
 * «Владелец» в выборе и не меняет роль владельца — иначе он назначил бы
 * владельцем себя, а сервер ответил бы 403. Пустой перечень — роль
 * участника этому пользователю не изменить.
 */
export function grantableRoles(actor: OrgRole | undefined, current?: OrgRole): OrgRole[] {
  if (!orgAllows(actor, 'manageMembers')) return [];
  if (actor === 'owner') return [...ORG_ROLES];
  if (current === 'owner') return [];
  return ORG_ROLES.filter((role) => role !== 'owner');
}

/**
 * Назначаемые участнику роли со «снятием роли организации» (none,
 * MemberRoleAssignment): после него область действия участника — только
 * его площадки (FR-55). Снять можно то же, что назначить: роль владельца
 * снимает только владелец (и не у последнего — это сервер объяснит 409).
 * Приглашение роль none не принимает — для него grantableRoles.
 */
export function assignableRoles(actor: OrgRole | undefined, current?: OrgRole): MemberRole[] {
  const roles = grantableRoles(actor, current);
  return roles.length === 0 ? [] : [...roles, 'none'];
}
