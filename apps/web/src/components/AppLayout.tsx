// Макет защищённой части: шапка, боковая навигация, область экрана.
import { AppShell, Burger, Button, Group, NavLink, Text, Title } from '@mantine/core';
import { useDisclosure } from '@mantine/hooks';
import { Link, Outlet, useMatch } from 'react-router';
import { PATHS } from '../paths.ts';
import { useInstallPrompt } from '../pwa/install.ts';
import { useServiceWorkerMessages } from '../pwa/messages.ts';
import { useCurrentUser, useOrganizationId } from '../session.ts';
import { EmailVerificationBanner } from './EmailVerificationBanner.tsx';
import { LogoutButton } from './LogoutButton.tsx';

interface NavItem {
  to: string;
  label: string;
  /** Совпадение только с самим адресом, без вложенных: для корня. */
  end?: boolean;
}

const NAV: NavItem[] = [
  { to: PATHS.dashboard, label: 'Дашборд', end: true },
  { to: PATHS.devices, label: 'Устройства' },
  { to: PATHS.rules, label: 'Правила' },
  { to: PATHS.alerts, label: 'Тревоги' },
  { to: PATHS.members, label: 'Участники' },
  { to: PATHS.deliveryLog, label: 'Журнал доставки' },
  { to: PATHS.organization, label: 'Организация' },
  { to: PATHS.channels, label: 'Мои оповещения' },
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

export function AppLayout() {
  const [opened, { toggle, close }] = useDisclosure();
  const user = useCurrentUser();
  // Сообщения сервис-воркера (R0.9.7): код подтверждения push и переход
  // по щелчку на оповещении — на любом экране организации.
  useServiceWorkerMessages(useOrganizationId());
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
            <Text size="sm" c="dimmed" visibleFrom="xs">
              {user.organizationName ?? user.email}
            </Text>
            <LogoutButton />
          </Group>
        </Group>
      </AppShell.Header>
      <AppShell.Navbar p="xs" component="nav" aria-label="Разделы">
        {NAV.map((item) => (
          <NavItemLink key={item.to} item={item} onNavigate={close} />
        ))}
      </AppShell.Navbar>
      <AppShell.Main>
        <EmailVerificationBanner />
        <Outlet />
      </AppShell.Main>
    </AppShell>
  );
}
