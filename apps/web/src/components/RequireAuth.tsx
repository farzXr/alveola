// Защищённый маршрут: дети отображаются только при действующей сессии.
import { Alert, Button, Center, Loader, Stack } from '@mantine/core';
import { Navigate, Outlet, useLocation } from 'react-router';
import { PATHS, type LoginState } from '../paths.ts';
import { useSession } from '../session.ts';

export function RequireAuth() {
  const session = useSession();
  const location = useLocation();

  // Порядок проверок существенен: при неудачном фоновом обновлении
  // TanStack Query сохраняет прежние данные и одновременно выставляет
  // ошибку — пользователь с сессией не должен из-за этого терять экран.
  if (session.data) {
    return <Outlet />;
  }
  if (session.data === null) {
    const state: LoginState = { from: location.pathname + location.search };
    return <Navigate to={PATHS.login} replace state={state} />;
  }
  if (session.isError) {
    return (
      <Center h="100vh" p="md">
        <Stack maw={420}>
          <Alert color="red" title="Не удалось проверить сессию">
            {session.error.message}
          </Alert>
          <Button onClick={() => void session.refetch()} loading={session.isFetching}>
            Повторить
          </Button>
        </Stack>
      </Center>
    );
  }
  return (
    <Center h="100vh">
      <Loader aria-label="Проверка сессии" />
    </Center>
  );
}
