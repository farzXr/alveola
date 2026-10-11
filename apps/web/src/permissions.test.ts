import { describe, expect, it } from 'vitest';
import { can, grantableRoles, type Action, type OrgRole } from './permissions.ts';

describe('can', () => {
  // Схема отношений (authorization-model.md, раздел 1.1): привязка,
  // отвязка, правила и участники — administer (владелец, администратор),
  // подтверждение тревоги — operate (и оператор), подписка —
  // manage_billing (только владелец), наблюдатель — только просмотр.
  it.each<[OrgRole, Action[]]>([
    ['owner', ['bindDevice', 'unbindDevice', 'manageRules', 'acknowledgeAlert', 'manageMembers', 'viewSubscription']],
    ['admin', ['bindDevice', 'unbindDevice', 'manageRules', 'acknowledgeAlert', 'manageMembers']],
    ['operator', ['acknowledgeAlert']],
    ['viewer', []],
  ])('%s: %j', (role, allowed) => {
    const all: Action[] = [
      'bindDevice',
      'unbindDevice',
      'manageRules',
      'acknowledgeAlert',
      'manageMembers',
      'viewSubscription',
    ];
    expect(all.filter((a) => can(role, a))).toEqual(allowed);
  });

  it('без роли (нет организации) — ничего', () => {
    expect(can(undefined, 'acknowledgeAlert')).toBe(false);
  });
});

describe('grantableRoles', () => {
  // Инвариант сервера (tenant domain.CanGrant): роль владельца назначает
  // и отзывает только владелец.
  it('владелец назначает любую роль, в том числе владельца', () => {
    expect(grantableRoles('owner')).toEqual(['owner', 'admin', 'operator', 'viewer']);
    expect(grantableRoles('owner', 'owner')).toEqual(['owner', 'admin', 'operator', 'viewer']);
  });

  it('администратор — без роли владельца и не меняет роль владельца', () => {
    expect(grantableRoles('admin')).toEqual(['admin', 'operator', 'viewer']);
    expect(grantableRoles('admin', 'viewer')).toEqual(['admin', 'operator', 'viewer']);
    expect(grantableRoles('admin', 'owner')).toEqual([]);
  });

  it('оператор и наблюдатель ролей не назначают', () => {
    expect(grantableRoles('operator')).toEqual([]);
    expect(grantableRoles('viewer', 'viewer')).toEqual([]);
    expect(grantableRoles(undefined)).toEqual([]);
  });
});
