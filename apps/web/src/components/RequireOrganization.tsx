// Экраны организации — только пользователю, который в ней состоит.
// Учётная запись без организации (создана на странице Keycloak, организация
// ещё не зарегистрирована) получает от GET /me ответ без organizationId
// (контракт, схема CurrentUser) и попадает на регистрацию организации.
//
// Учётная запись входа через корпоративный SSO (R1.8.3) привязана к
// организации провайдера с первого входа, но ролей в ней не имеет, пока не
// примет приглашение: регистрация своей организации ей недоступна, а
// экраны организации ответили бы 404 на каждый запрос. Ей показывается,
// что доступ выдаёт администратор организации приглашением.
import { Alert, Group, Text } from '@mantine/core';
import { Navigate, Outlet } from 'react-router';
import { PATHS } from '../paths.ts';
import { isMember, useCurrentUser } from '../session.ts';
import { AuthLayout } from './AuthLayout.tsx';
import { LogoutButton } from './LogoutButton.tsx';

export function RequireOrganization() {
  const user = useCurrentUser();
  if (user.organizationId === undefined) {
    return <Navigate to={PATHS.register} replace />;
  }
  if (!isMember(user)) {
    return (
      <AuthLayout title="Доступ не выдан">
        <Alert color="yellow" role="alert">
          Вы вошли через корпоративную учётную запись {user.email}
          {user.organizationName ? ` организации «${user.organizationName}»` : ''}, но доступа к её данным у вас пока
          нет.
        </Alert>
        <Text>
          Попросите администратора организации отправить вам приглашение на этот адрес и откройте ссылку из письма.
        </Text>
        <Group justify="flex-end">
          <LogoutButton />
        </Group>
      </AuthLayout>
    );
  }
  return <Outlet />;
}
