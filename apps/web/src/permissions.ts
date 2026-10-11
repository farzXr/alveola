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
  | 'acknowledgeAlert';

// device.manage = organization.administer, device.acknowledge =
// organization.operate (схема отношений: право устройства выводится из
// права организации). Наблюдатель (viewer) — только просмотр.
const ALLOWED: Record<Action, readonly OrgRole[]> = {
  bindDevice: ['owner', 'admin'],
  unbindDevice: ['owner', 'admin'],
  manageRules: ['owner', 'admin'],
  acknowledgeAlert: ['owner', 'admin', 'operator'],
};

/** Разрешено ли действие роли; без роли (нет организации) — нет. */
export function can(role: OrgRole | undefined, action: Action): boolean {
  return role !== undefined && ALLOWED[action].includes(role);
}

/** Разрешено ли действие текущему пользователю. Вызывается под RequireAuth. */
export function useCan(action: Action): boolean {
  return can(useCurrentUser().orgRole, action);
}
