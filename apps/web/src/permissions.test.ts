import { describe, expect, it } from 'vitest';
import {
  accessOf,
  assignableRoles,
  can,
  canSomewhere,
  grantableRoles,
  type Access,
  type Action,
  type OrgRole,
  type SiteRole,
} from './permissions.ts';

const ALL: Action[] = [
  'bindDevice',
  'unbindDevice',
  'placeDevice',
  'manageRules',
  'acknowledgeAlert',
  'manageMembers',
  'manageSites',
  'administerSite',
  'viewOrganization',
  'manageOwnChannels',
  'viewSubscription',
  'configureSso',
  'configurePush',
  'viewActivityLog',
];

const SITE_A = 'site-a';
const SITE_B = 'site-b';

function org(role: OrgRole): Access {
  return accessOf({ orgRole: role });
}

function sites(grants: Record<string, SiteRole>): Access {
  return accessOf({ siteGrants: Object.entries(grants).map(([siteId, role]) => ({ siteId, role })) });
}

describe('can: роли организации', () => {
  // Схема отношений (authorization-model.md, раздел 1): привязка,
  // отвязка, площадки, правила и участники — administer (владелец,
  // администратор), подтверждение тревоги — operate (и оператор),
  // перечни организации — view (все), свои каналы — self (все), подписка,
  // федерация SSO и журнал действий — manage_billing (только владелец).
  // Роль организации действует на всех площадках и на нераспределённых
  // устройствах.
  it.each<[OrgRole, Action[]]>([
    ['owner', ALL],
    [
      'admin',
      [
        'bindDevice',
        'unbindDevice',
        'placeDevice',
        'manageRules',
        'acknowledgeAlert',
        'manageMembers',
        'manageSites',
        'administerSite',
        'viewOrganization',
        'manageOwnChannels',
      ],
    ],
    ['operator', ['acknowledgeAlert', 'viewOrganization', 'manageOwnChannels']],
    ['viewer', ['viewOrganization', 'manageOwnChannels']],
  ])('%s: %j', (role, allowed) => {
    const access = org(role);
    expect(ALL.filter((a) => can(access, a))).toEqual(allowed);
    expect(ALL.filter((a) => can(access, a, SITE_A))).toEqual(allowed);
    expect(ALL.filter((a) => can(access, a, null))).toEqual(allowed);
  });

  it('без ролей (нет организации) — ничего', () => {
    expect(ALL.filter((a) => can(accessOf({}), a, SITE_A))).toEqual([]);
  });
});

describe('can: роли на площадках', () => {
  // site: permission X = роли площадки OR organization.X; device.manage =
  // site.administer, device.acknowledge = site.operate (FR-56). Действий
  // организации роль площадки не даёт; свои каналы (self) — даёт любая.
  it('администратор площадки — устройства, правила, тревоги и сама площадка; только на ней', () => {
    const access = sites({ [SITE_A]: 'admin' });
    expect(ALL.filter((a) => can(access, a, SITE_A))).toEqual([
      'unbindDevice',
      'placeDevice',
      'manageRules',
      'acknowledgeAlert',
      'administerSite',
      'manageOwnChannels',
    ]);
    expect(ALL.filter((a) => can(access, a, SITE_B))).toEqual([]);
  });

  it('дежурный площадки — подтверждение тревог; наблюдатель — только просмотр; оба — свои каналы', () => {
    expect(ALL.filter((a) => can(sites({ [SITE_A]: 'operator' }), a, SITE_A))).toEqual([
      'acknowledgeAlert',
      'manageOwnChannels',
    ]);
    expect(ALL.filter((a) => can(sites({ [SITE_A]: 'viewer' }), a, SITE_A))).toEqual(['manageOwnChannels']);
  });

  it('US-208: администратор на А и наблюдатель на Б меняет правила только на А', () => {
    const access = sites({ [SITE_A]: 'admin', [SITE_B]: 'viewer' });
    expect(can(access, 'manageRules', SITE_A)).toBe(true);
    expect(can(access, 'manageRules', SITE_B)).toBe(false);
  });

  it('нераспределённое устройство (siteId null) — только ролям организации (FR-10a)', () => {
    const access = sites({ [SITE_A]: 'admin' });
    expect(can(access, 'unbindDevice', null)).toBe(false);
    expect(can(access, 'unbindDevice')).toBe(false);
  });

  it('роль организации и роль площадки объединяются: действует более широкая', () => {
    const access = accessOf({ orgRole: 'viewer', siteGrants: [{ siteId: SITE_A, role: 'admin' }] });
    expect(can(access, 'manageRules', SITE_A)).toBe(true);
    expect(can(access, 'manageRules', SITE_B)).toBe(false);
    expect(can(access, 'viewOrganization')).toBe(true);
  });
});

describe('canSomewhere', () => {
  it('роль организации или подходящая роль хоть на одной площадке', () => {
    expect(canSomewhere(org('admin'), 'unbindDevice')).toBe(true);
    expect(canSomewhere(sites({ [SITE_A]: 'viewer', [SITE_B]: 'admin' }), 'unbindDevice')).toBe(true);
    expect(canSomewhere(sites({ [SITE_A]: 'operator' }), 'unbindDevice')).toBe(false);
    expect(canSomewhere(sites({ [SITE_A]: 'operator' }), 'acknowledgeAlert')).toBe(true);
    expect(canSomewhere(sites({ [SITE_A]: 'admin' }), 'manageSites')).toBe(false);
  });

  it('свои каналы (self) — любой роли организации или хотя бы одной площадки; без ролей — нет', () => {
    expect(canSomewhere(sites({ [SITE_A]: 'viewer' }), 'manageOwnChannels')).toBe(true);
    expect(canSomewhere(org('viewer'), 'manageOwnChannels')).toBe(true);
    expect(canSomewhere(accessOf({}), 'manageOwnChannels')).toBe(false);
    expect(canSomewhere(sites({ [SITE_A]: 'viewer' }), 'viewOrganization')).toBe(false);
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

describe('assignableRoles', () => {
  // MemberRoleAssignment none — снять роль организации (FR-55): снять
  // можно то же, что назначить.
  it('к назначаемым ролям добавляется «без роли организации»', () => {
    expect(assignableRoles('owner', 'owner')).toEqual(['owner', 'admin', 'operator', 'viewer', 'none']);
    expect(assignableRoles('admin', 'operator')).toEqual(['admin', 'operator', 'viewer', 'none']);
    expect(assignableRoles('admin', undefined)).toEqual(['admin', 'operator', 'viewer', 'none']);
  });

  it('роль владельца администратор не снимает; без права — ничего', () => {
    expect(assignableRoles('admin', 'owner')).toEqual([]);
    expect(assignableRoles('viewer', 'viewer')).toEqual([]);
  });
});
