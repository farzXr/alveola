// Отрисовка приложения в тестах экранов: настоящие AuthManager,
// OidcClient и клиент API, но вход — подделка AuthBackend (без браузера),
// хранилище — в памяти, сервер — таблица mockFetch.
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render } from '@testing-library/react-native';
import { SafeAreaProvider } from 'react-native-safe-area-context';
import { createMobileApi } from '../api.ts';
import { Root } from '../App.tsx';
import { AuthManager } from '../auth/manager.ts';
import { OidcClient, REFRESH_TOKEN_KEY, type AuthBackend } from '../auth/oidc.ts';
import { ServicesProvider, type PushService } from '../services.tsx';
import { TEST_BASE_URL, mockFetch, type Handler } from './api.ts';
import { fakeBackend, memoryStorage } from './auth.ts';
import { fakePushService } from './push.ts';

export const USER = {
  userId: 'u1',
  email: 'operator@example.ru',
  displayName: 'Ольга Оператор',
  organizationId: 'org1',
  organizationName: 'ООО «Воздух»',
  orgRole: 'operator',
};

const clients: QueryClient[] = [];
afterEach(() => {
  for (const c of clients.splice(0)) c.clear();
});

export interface RenderOptions {
  /** Сохранённый сеанс: приложение входит без экрана входа. */
  signedIn?: boolean;
  backend?: AuthBackend;
  /** Push телефона (R2.7.3); по умолчанию — RuStore и FCM доступны. */
  push?: PushService;
}

export async function renderApp(routes: Record<string, Handler>, o: RenderOptions = {}) {
  const backend = o.backend ?? fakeBackend();
  const storage = memoryStorage(o.signedIn === true ? { [REFRESH_TOKEN_KEY]: 'refresh-0' } : {});
  // Часы теста — момент выдачи токена подделки (issuedAt 1000 с): токен свеж.
  const oidc = new OidcClient({ issuer: 'https://kc.test/realms/alveola', clientId: 'alveola-mobile', backend, storage, now: () => 1_000_000 });
  const auth = new AuthManager(oidc);
  const server = mockFetch(routes);
  const push = o.push ?? fakePushService();
  const api = createMobileApi({ baseUrl: TEST_BASE_URL, auth, fetch: server.fetch, newIdempotencyKey: () => 'idem-1' });
  // gcTime: Infinity — без таймеров сборки кэша, которые держали бы jest
  // после теста; кэш очищается после каждого теста (clients ниже).
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: Infinity }, mutations: { retry: false, gcTime: Infinity } },
  });
  clients.push(queryClient);
  const view = await render(
    <SafeAreaProvider initialMetrics={{ frame: { x: 0, y: 0, width: 390, height: 844 }, insets: { top: 0, left: 0, right: 0, bottom: 0 } }}>
      <QueryClientProvider client={queryClient}>
        <ServicesProvider services={{ api, auth, push }}>
          <Root />
        </ServicesProvider>
      </QueryClientProvider>
    </SafeAreaProvider>,
  );
  return { ...view, server, backend, storage, auth, push };
}
