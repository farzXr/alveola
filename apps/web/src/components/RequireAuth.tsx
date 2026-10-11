// Защищённый маршрут: дети отображаются только при действующей сессии.
import { Alert, Button, Center, Loader, Stack } from '@mantine/core';
import { useQueryClient } from '@tanstack/react-query';
import { useEffect } from 'react';
import { Navigate, Outlet, useLocation } from 'react-router';
import { PATHS, type LoginState } from '../paths.ts';
import { CurrentUserContext, forgetSessionData, useSession } from '../session.ts';

export function RequireAuth() {
  const session = useSession();
  const location = useLocation();
  const queryClient = useQueryClient();
  const signedOut = session.data === null;

  // Сессии нет (выход, 401 от любого запроса): данные организации
  // удаляются из кэша. Эффект выполняется после фиксации отрисовки, в
  // которой экраны уже размонтированы, — ни один из них не заведёт свой
  // запрос заново, а снова они смонтируются только с новой сессией.
  useEffect(() => {
    if (signedOut) forgetSessionData(queryClient);
  }, [signedOut, queryClient]);

  // Порядок проверок существенен: при неудачном фоновом обновлении
  // TanStack Query сохраняет прежние данные и одновременно выставляет
  // ошибку — пользователь с сессией не должен из-за этого терять экран.
  if (session.data) {
    return (
      <CurrentUserContext.Provider value={session.data}>
        <Outlet />
      </CurrentUserContext.Provider>
    );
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
