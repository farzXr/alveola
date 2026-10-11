// Настройки TanStack Query для всего приложения.
import { ApiError, isUnauthorized } from '@alveola/api-client';
import { MutationCache, QueryCache, QueryClient } from '@tanstack/react-query';
import { dropSession } from './session.ts';

// Повтор имеет смысл только при сбое сети или сервера (5xx). Ответ 4xx
// при повторе не изменится, а 429 повтор только усугубит.
function shouldRetry(failureCount: number, error: unknown): boolean {
  if (error instanceof ApiError && error.status < 500) return false;
  return failureCount < 2;
}

export function createQueryClient(): QueryClient {
  // 401 от любого запроса означает, что сессия истекла или завершена на
  // другой вкладке: сбрасывается сессия, и защищённый маршрут уводит на
  // вход. Без этого каждый экран обрабатывал бы 401 сам.
  const onError = (error: unknown) => {
    if (isUnauthorized(error)) dropSession(queryClient);
  };
  const queryClient: QueryClient = new QueryClient({
    queryCache: new QueryCache({ onError }),
    mutationCache: new MutationCache({ onError }),
    defaultOptions: {
      queries: { retry: shouldRetry },
    },
  });
  return queryClient;
}
