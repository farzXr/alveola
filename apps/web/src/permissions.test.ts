import { describe, expect, it } from 'vitest';
import { can, type Action, type OrgRole } from './permissions.ts';

describe('can', () => {
  // Схема отношений (authorization-model.md, раздел 1.1): привязка,
  // отвязка и правила — administer (владелец, администратор),
  // подтверждение тревоги — operate (и оператор), наблюдатель — только
  // просмотр.
  it.each<[OrgRole, Action[]]>([
    ['owner', ['bindDevice', 'unbindDevice', 'manageRules', 'acknowledgeAlert']],
    ['admin', ['bindDevice', 'unbindDevice', 'manageRules', 'acknowledgeAlert']],
    ['operator', ['acknowledgeAlert']],
    ['viewer', []],
  ])('%s: %j', (role, allowed) => {
    const all: Action[] = ['bindDevice', 'unbindDevice', 'manageRules', 'acknowledgeAlert'];
    expect(all.filter((a) => can(role, a))).toEqual(allowed);
  });

  it('без роли (нет организации) — ничего', () => {
    expect(can(undefined, 'acknowledgeAlert')).toBe(false);
  });
});
