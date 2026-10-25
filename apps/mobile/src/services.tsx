// Службы приложения — клиент API и сеанс — одним контекстом: экраны
// берут их через useServices(), тесты подставляют свои (src/test/render.tsx).
import type { ApiClient } from '@alveola/api-client';
import { createContext, useContext, useSyncExternalStore, type ReactNode } from 'react';
import type { AuthManager, SessionState } from './auth/manager.ts';
import type { SecureStorage } from './auth/oidc.ts';
import type { PushTransport } from './push/transport.ts';

/**
 * Push телефона (R2.7.3): транспорты в порядке резидентности (RuStore
 * Push, FCM), хранилище записи «канал этого телефона», разрешение на
 * уведомления и подготовка канала уведомлений Android.
 */
export interface PushService {
  transports: readonly PushTransport[];
  storage: SecureStorage;
  requestPermission: () => Promise<boolean>;
  prepare: () => Promise<void>;
}

export interface Services {
  api: ApiClient;
  auth: AuthManager;
  push: PushService;
}

const ServicesContext = createContext<Services | undefined>(undefined);

export function ServicesProvider({ services, children }: { services: Services; children: ReactNode }) {
  return <ServicesContext.Provider value={services}>{children}</ServicesContext.Provider>;
}

export function useServices(): Services {
  const s = useContext(ServicesContext);
  if (s === undefined) throw new Error('useServices вне ServicesProvider');
  return s;
}

/** Состояние сеанса; экран перерисовывается при входе и выходе. */
export function useSession(): SessionState {
  const { auth } = useServices();
  return useSyncExternalStore(auth.subscribe, auth.getState);
}
