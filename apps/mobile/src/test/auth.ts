// Подделки входа для тестов: документ обнаружения, защищённое хранилище
// в памяти и AuthBackend на jest.fn.
import type * as AuthSessionTypes from 'expo-auth-session';
import type { AuthBackend, SecureStorage } from '../auth/oidc.ts';

export const DISCOVERY = {
  authorizationEndpoint: 'https://kc.test/realms/alveola/protocol/openid-connect/auth',
  tokenEndpoint: 'https://kc.test/realms/alveola/protocol/openid-connect/token',
  endSessionEndpoint: 'https://kc.test/realms/alveola/protocol/openid-connect/logout',
} as AuthSessionTypes.DiscoveryDocument;

/** Защищённое хранилище в памяти. */
export function memoryStorage(initial: Record<string, string> = {}): SecureStorage & { data: Map<string, string> } {
  const data = new Map(Object.entries(initial));
  return {
    data,
    getItemAsync: (k) => Promise.resolve(data.get(k) ?? null),
    setItemAsync: (k, v) => {
      data.set(k, v);
      return Promise.resolve();
    },
    deleteItemAsync: (k) => {
      data.delete(k);
      return Promise.resolve();
    },
  };
}

export function token(o: Partial<AuthSessionTypes.TokenResponse> = {}): AuthSessionTypes.TokenResponse {
  return { accessToken: 'access-1', refreshToken: 'refresh-1', idToken: 'id-1', expiresIn: 300, issuedAt: 1_000, ...o } as AuthSessionTypes.TokenResponse;
}

export function fakeBackend(o: Partial<AuthBackend> = {}): AuthBackend & { [K in keyof AuthBackend]: jest.Mock } {
  return {
    fetchDiscovery: jest.fn(() => Promise.resolve(DISCOVERY)),
    authorize: jest.fn(() =>
      Promise.resolve({ result: { type: 'success', params: { code: 'code-1' } } as unknown as AuthSessionTypes.AuthSessionResult, codeVerifier: 'verifier-1' }),
    ),
    exchangeCode: jest.fn(() => Promise.resolve(token())),
    refresh: jest.fn(() => Promise.resolve(token({ accessToken: 'access-2', refreshToken: 'refresh-2' }))),
    openAuthSession: jest.fn(() => Promise.resolve()),
    ...o,
  } as AuthBackend & { [K in keyof AuthBackend]: jest.Mock };
}

