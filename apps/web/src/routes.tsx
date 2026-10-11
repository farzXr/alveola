// Дерево маршрутов. Экраны следующих задач заменяют заглушки на своих
// местах, не меняя структуру: всё, что требует входа, — дети RequireAuth,
// экраны организации — ещё и RequireOrganization с макетом AppLayout.
import type { RouteObject } from 'react-router';
import { AppLayout } from './components/AppLayout.tsx';
import { RequireAuth } from './components/RequireAuth.tsx';
import { RequireOrganization } from './components/RequireOrganization.tsx';
import { DashboardPage } from './pages/DashboardPage.tsx';
import { LoginPage } from './pages/LoginPage.tsx';
import { NotFoundPage } from './pages/NotFoundPage.tsx';
import { PageLoader } from './pages/PageLoader.tsx';
import { PasswordResetPage } from './pages/PasswordResetPage.tsx';
import { PlaceholderPage } from './pages/PlaceholderPage.tsx';
import { RegisterPage } from './pages/RegisterPage.tsx';
import { PATHS } from './paths.ts';

export const routes: RouteObject[] = [
  // Без сессии: вход и восстановление доступа (R0.9.2).
  { path: PATHS.login, element: <LoginPage /> },
  { path: PATHS.passwordReset, element: <PasswordResetPage /> },
  {
    element: <RequireAuth />,
    children: [
      // С сессией, но без организации: регистрация организации (R0.9.2).
      { path: PATHS.register, element: <RegisterPage /> },
      {
        element: <RequireOrganization />,
        children: [
          {
            element: <AppLayout />,
            children: [
              { index: true, element: <DashboardPage /> },
              // Страница устройства с графиком uPlot загружается лениво:
              // библиотека графика не нужна ни на дашборде, ни на входе.
              {
                path: PATHS.device,
                lazy: async () => ({ Component: (await import('./pages/DevicePage.tsx')).DevicePage }),
                // Пока код страницы загружается при первом открытии адреса
                // (без него react-router предупреждает в консоли).
                hydrateFallbackElement: <PageLoader />,
              },
              // Устройства, правила и тревоги (R0.9.5) — тоже лениво: их
              // окна, формы и таблицы не нужны на дашборде, и библиотеки
              // только этих экранов не попадают в начальную загрузку
              // (группа vendor в vite.config.ts берёт лишь то, что нужно
              // при старте).
              {
                path: PATHS.devices,
                lazy: async () => ({ Component: (await import('./pages/DevicesPage.tsx')).DevicesPage }),
                hydrateFallbackElement: <PageLoader />,
              },
              {
                path: PATHS.bindDevice,
                lazy: async () => ({ Component: (await import('./pages/BindDevicePage.tsx')).BindDevicePage }),
                hydrateFallbackElement: <PageLoader />,
              },
              {
                path: PATHS.rules,
                lazy: async () => ({ Component: (await import('./pages/RulesPage.tsx')).RulesPage }),
                hydrateFallbackElement: <PageLoader />,
              },
              {
                path: PATHS.alerts,
                lazy: async () => ({ Component: (await import('./pages/AlertsPage.tsx')).AlertsPage }),
                hydrateFallbackElement: <PageLoader />,
              },
              {
                path: PATHS.alert,
                lazy: async () => ({ Component: (await import('./pages/AlertPage.tsx')).AlertPage }),
                hydrateFallbackElement: <PageLoader />,
              },
              // R0.9.6
              { path: PATHS.members, element: <PlaceholderPage title="Участники" /> },
              { path: PATHS.deliveryLog, element: <PlaceholderPage title="Журнал доставки" /> },
              { path: '*', element: <NotFoundPage /> },
            ],
          },
        ],
      },
    ],
  },
];
