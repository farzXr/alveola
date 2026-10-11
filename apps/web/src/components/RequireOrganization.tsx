// Экраны организации — только пользователю, который в ней состоит.
// Учётная запись без организации (создана на странице Keycloak, организация
// ещё не зарегистрирована) получает от GET /me ответ без organizationId
// (контракт, схема CurrentUser) и попадает на регистрацию организации.
import { Navigate, Outlet } from 'react-router';
import { PATHS } from '../paths.ts';
import { useCurrentUser } from '../session.ts';

export function RequireOrganization() {
  const user = useCurrentUser();
  if (user.organizationId === undefined) {
    return <Navigate to={PATHS.register} replace />;
  }
  return <Outlet />;
}
