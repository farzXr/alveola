// Отрисовка приложения в тесте: настоящие маршруты, провайдеры и клиент
// запросов, память вместо адресной строки браузера.
import { render } from '@testing-library/react';
import { createMemoryRouter, RouterProvider } from 'react-router';
import { AppProviders } from '../providers.tsx';
import { createQueryClient } from '../queryClient.ts';
import { routes } from '../routes.tsx';

export function renderAt(path: string) {
  const queryClient = createQueryClient();
  const router = createMemoryRouter(routes, { initialEntries: [path] });
  const result = render(
    <AppProviders queryClient={queryClient} env="test">
      <RouterProvider router={router} />
    </AppProviders>,
  );
  return { ...result, router, queryClient };
}
