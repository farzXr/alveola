// Приём приглашения по ссылке из письма (US-201, FR-7; UC_ACCEPT_INVITE).
//
// Путь приглашённого: ссылка /invitations/{token} → RequireAuth уводит на
// вход с возвратом сюда → на странице Keycloak вход или «Регистрация»
// (учётная запись создаётся самим приглашённым, как у владельца, US-101)
// → возврат на эту страницу уже с сессией, но без организации → «Принять
// приглашение» → POST /invitations/{token}/accept.
//
// Принятие — по нажатию, а не при открытии страницы: переход по ссылке
// (в том числе предпросмотр письма почтовой программой) не должен сам
// добавлять учётную запись в организацию.
//
// Привязку учётной записи к организации Identity & Access выполняет по
// событию асинхронно (как при регистрации организации, R0.9.2), поэтому
// после ответа 200 экран опрашивает GET /me, пока в нём не появится
// organizationId, и переводит на дашборд.
import { Alert, Button, Group, Loader, Text } from '@mantine/core';
import { Link, Navigate, useParams } from 'react-router';
import { AuthLayout } from '../components/AuthLayout.tsx';
import { ErrorAlert } from '../components/ErrorAlert.tsx';
import { LogoutButton } from '../components/LogoutButton.tsx';
import { errorMessage } from '../errors.ts';
import { acceptError, roleLabel, useAcceptInvitation } from '../members.ts';
import { PATHS } from '../paths.ts';
import { isMember, useCurrentUser, useSession } from '../session.ts';

/** Период опроса /me после принятия — как после регистрации организации. */
const ACCEPT_POLL_MS = 2_000;

export function AcceptInvitationPage() {
  const { token = '' } = useParams();
  const user = useCurrentUser();
  const accept = useAcceptInvitation();
  const accepted = accept.data;
  const session = useSession(accepted ? ACCEPT_POLL_MS : false);

  // Учётная запись подключена к организации приглашения: дальше — приложение.
  // Участие — по роли, а не по organizationId: учётная запись входа через
  // корпоративный SSO привязана к организации и до принятия (R1.8.3).
  if (accepted && isMember(user)) {
    return <Navigate to={PATHS.dashboard} replace />;
  }

  if (accepted) {
    return (
      <AuthLayout title="Приглашение принято">
        <Text>
          Вы присоединились к организации с ролью «{roleLabel(accepted.role)}».
        </Text>
        <Group gap="sm">
          <Loader size="sm" aria-label="Ожидание организации" />
          <Text size="sm">Подключаем учётную запись к организации…</Text>
        </Group>
        {session.isError && <ErrorAlert error={session.error} title="Не удалось проверить состояние" />}
      </AuthLayout>
    );
  }

  // Учётная запись уже в организации: сервер ответил бы 409 — экран
  // объясняет это сразу, не отправляя запрос. Учётная запись входа через
  // SSO без ролей приглашение своей организации принимает (R1.8.3).
  if (isMember(user)) {
    return (
      <AuthLayout title="Приглашение в организацию">
        <Alert color="yellow" role="alert">
          Вы вошли как {user.email}, и эта учётная запись уже состоит в организации
          {user.organizationName ? ` «${user.organizationName}»` : ''}. Учётная запись состоит только в одной
          организации: чтобы принять приглашение, выйдите и войдите учётной записью с адресом, на который пришло
          письмо.
        </Alert>
        <Group justify="space-between">
          <Button component={Link} to={PATHS.dashboard} variant="default">
            В свою организацию
          </Button>
          <LogoutButton />
        </Group>
      </AuthLayout>
    );
  }

  return (
    <AuthLayout title="Приглашение в организацию">
      <Text>
        Вас пригласили в организацию на платформе Alveola. Приглашение действует для адреса, на который пришло письмо;
        вы вошли как <b>{user.email}</b>.
      </Text>
      {accept.isError && (
        <Alert color="red" title="Приглашение не принято" role="alert">
          {acceptError(accept.error) ?? errorMessage(accept.error)}
        </Alert>
      )}
      <Button
        fullWidth
        loading={accept.isPending}
        onClick={() => {
          accept.mutate(token);
        }}
      >
        Принять приглашение
      </Button>
      <Group justify="flex-end">
        <LogoutButton />
      </Group>
    </AuthLayout>
  );
}
