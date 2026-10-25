// Макет защищённой части: шапка, боковая навигация, область экрана.
//
// Разделы, которые требуют роли организации (участники, использование
// тарифа — organization.view), пользователю только с ролями на площадках
// не показываются: сервер ответил бы ему 404. Свои оповещения (self)
// видны любому участнику — с ролью организации или хотя бы одной
// площадки. Внизу навигации — его роли (orgRole и siteGrants из GET /me,
// для отображения).
import { Anchor, AppShell, Burger, Button, Group, NavLink, Stack, Text, Title } from '@mantine/core';
import { useDisclosure } from '@mantine/hooks';
import { Link, Outlet, useMatch } from 'react-router';
import { PATHS } from '../paths.ts';
import { canSomewhere, useAccess, type Action } from '../permissions.ts';
import { ROLES, SITE_ROLE_LABELS } from '../roles.ts';
import { useInstallPrompt } from '../pwa/install.ts';
import { useServiceWorkerMessages } from '../pwa/messages.ts';
import { usePushResubscription } from '../pwa/resubscribe.ts';
import { useCurrentUser, useOrganizationId } from '../session.ts';
import { EmailVerificationBanner } from './EmailVerificationBanner.tsx';
import { LogoutButton } from './LogoutButton.tsx';
import { PrivacyPolicyLink } from './PrivacyPolicyLink.tsx';

interface NavItem {
  to: string;
  label: string;
  /** Совпадение только с самим адресом, без вложенных: для корня. */
  end?: boolean;
  /**
   * Право, без которого раздел не показывается (в организации или хотя бы
   * на одной площадке); нет — раздел виден всем.
   */
  requires?: Action;
}

const NAV: NavItem[] = [
  { to: PATHS.dashboard, label: 'Дашборд', end: true },
  { to: PATHS.devices, label: 'Устройства' },
  { to: PATHS.sites, label: 'Площадки' },
  { to: PATHS.rules, label: 'Правила' },
  { to: PATHS.alerts, label: 'Тревоги' },
  { to: PATHS.members, label: 'Участники', requires: 'viewOrganization' },
  { to: PATHS.deliveryLog, label: 'Журнал доставки' },
  // Журнал действий в организации — только владельцу (R2.7.1).
  { to: PATHS.activityLog, label: 'Журнал действий', requires: 'viewActivityLog' },
  { to: PATHS.organization, label: 'Организация', requires: 'viewOrganization' },
  // Свои каналы и подписка на push — self (R1.3.8): раздел виден и
  // пользователю только с ролями на площадках.
  { to: PATHS.channels, label: 'Мои оповещения', requires: 'manageOwnChannels' },
];

function NavItemLink({ item, onNavigate }: { item: NavItem; onNavigate: () => void }) {
  const match = useMatch({ path: item.to, end: item.end ?? false });
  return (
    <NavLink
      component={Link}
      to={item.to}
      label={item.label}
      active={match !== null}
      aria-current={match !== null ? 'page' : undefined}
      onClick={onNavigate}
    />
  );
}

/** Роли пользователя: в организации и на площадках (siteGrants с именами площадок). */
function MyAccess() {
  const user = useCurrentUser();
  const grants = user.siteGrants ?? [];
  return (
    <Stack gap={2} aria-label="Ваш доступ">
      <Text size="xs" c="dimmed">
        Ваша роль: {user.orgRole ? ROLES[user.orgRole].label.toLowerCase() : 'только площадки'}
      </Text>
      {grants.map((grant) => (
        <Text key={grant.siteId} size="xs" c="dimmed">
          {grant.siteName ?? 'Площадка'} — {SITE_ROLE_LABELS[grant.role].label.toLowerCase()}
        </Text>
      ))}
    </Stack>
  );
}

export function AppLayout() {
  const [opened, { toggle, close }] = useDisclosure();
  const user = useCurrentUser();
  const access = useAccess();
  // Сообщения сервис-воркера (R0.9.7): код подтверждения push и переход
  // по щелчку на оповещении — на любом экране организации; подписка,
  // сменённая браузером, перерегистрируется при открытии и по сообщению
  // воркера (R1.6.6).
  const orgId = useOrganizationId();
  const recheckPush = usePushResubscription(orgId);
  useServiceWorkerMessages(orgId, recheckPush);
  const install = useInstallPrompt();

  return (
    <AppShell
      header={{ height: 56 }}
      navbar={{ width: 240, breakpoint: 'sm', collapsed: { mobile: !opened } }}
      padding="md"
    >
      <AppShell.Header>
        <Group h="100%" px="md" justify="space-between">
          <Group gap="sm">
            <Burger opened={opened} onClick={toggle} hiddenFrom="sm" size="sm" aria-label="Меню" />
            <Title order={3}>Alveola</Title>
          </Group>
          <Group gap="sm" wrap="nowrap">
            {install && (
              <Button size="xs" variant="light" onClick={() => void install()}>
                Установить
              </Button>
            )}
            {/* Сводка состояния платформы (R1.7.2): та же страница, что
                открывается без входа. В шапке, а не в навигации: это не
                раздел организации. */}
            <Anchor component={Link} to={PATHS.status} size="sm">
              Состояние
            </Anchor>
            <Text size="sm" c="dimmed" visibleFrom="xs">
              {user.organizationName ?? user.email}
            </Text>
            <LogoutButton />
          </Group>
        </Group>
      </AppShell.Header>
      <AppShell.Navbar p="xs" component="nav" aria-label="Разделы">
        <AppShell.Section grow>
          {NAV.filter((item) => item.requires === undefined || canSomewhere(access, item.requires)).map((item) => (
            <NavItemLink key={item.to} item={item} onNavigate={close} />
          ))}
        </AppShell.Section>
        <AppShell.Section p="xs">
          <Stack gap="xs">
            <MyAccess />
            {/* Политика обработки ПДн (R1.8.6) — доступна и после входа. */}
            <PrivacyPolicyLink />
          </Stack>
        </AppShell.Section>
      </AppShell.Navbar>
      <AppShell.Main>
        <EmailVerificationBanner />
        <Outlet />
      </AppShell.Main>
    </AppShell>
  );
}
