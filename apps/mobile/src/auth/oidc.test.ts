import { DISCOVERY, fakeBackend as backend, memoryStorage } from '../test/auth.ts';
import { ID_TOKEN_KEY, LoginCancelled, OidcClient, REDIRECT_URI, REFRESH_TOKEN_KEY, type AuthBackend } from './oidc.ts';

function client(b: AuthBackend, storage = memoryStorage(), now = () => 1_000_000) {
  return new OidcClient({ issuer: 'https://kc.test/realms/alveola', clientId: 'alveola-mobile', backend: b, storage, now });
}

describe('OidcClient.login', () => {
  it('код с PKCE S256 в системном браузере, обмен с code_verifier, токен обновления в защищённом хранилище', async () => {
    const b = backend();
    const storage = memoryStorage();
    const tokens = await client(b, storage).login();

    expect(b.authorize).toHaveBeenCalledWith(
      expect.objectContaining({
        clientId: 'alveola-mobile',
        redirectUri: REDIRECT_URI,
        usePKCE: true,
        codeChallengeMethod: 'S256',
        scopes: ['openid', 'profile', 'email'],
        extraParams: {},
      }),
      DISCOVERY,
    );
    expect(b.exchangeCode).toHaveBeenCalledWith(
      { clientId: 'alveola-mobile', code: 'code-1', redirectUri: REDIRECT_URI, extraParams: { code_verifier: 'verifier-1' } },
      DISCOVERY,
    );
    expect(tokens).toEqual({ accessToken: 'access-1', refreshToken: 'refresh-1', idToken: 'id-1', expiresAt: 1_300_000 });
    expect(storage.data.get(REFRESH_TOKEN_KEY)).toBe('refresh-1');
    expect(storage.data.get(ID_TOKEN_KEY)).toBe('id-1');
  });

  it('корпоративный вход — подсказка kc_idp_hint', async () => {
    const b = backend();
    await client(b).login('sso-org');
    expect(b.authorize).toHaveBeenCalledWith(expect.objectContaining({ extraParams: { kc_idp_hint: 'sso-org' } }), DISCOVERY);
  });

  it('пользователь закрыл браузер — LoginCancelled, обмена нет', async () => {
    const b = backend({
      authorize: jest.fn(() => Promise.resolve({ result: { type: 'dismiss' } as const, codeVerifier: 'v' })),
    });
    await expect(client(b).login()).rejects.toBeInstanceOf(LoginCancelled);
    expect(b.exchangeCode).not.toHaveBeenCalled();
  });

  it('отказ обнаружения не кэшируется: следующая попытка запрашивает документ снова', async () => {
    const b = backend({
      fetchDiscovery: jest.fn().mockRejectedValueOnce(new Error('сеть')).mockResolvedValue(DISCOVERY),
    });
    const c = client(b);
    await expect(c.login()).rejects.toThrow('сеть');
    await c.login();
    expect(b.fetchDiscovery).toHaveBeenCalledTimes(2);
  });
});

describe('OidcClient.restore и refresh', () => {
  it('нет токена обновления — сеанса нет, Keycloak не спрашивается', async () => {
    const b = backend();
    expect(await client(b).restore()).toBeUndefined();
    expect(b.refresh).not.toHaveBeenCalled();
  });

  it('токен обновления меняется на новый, новый сохраняется', async () => {
    const b = backend();
    const storage = memoryStorage({ [REFRESH_TOKEN_KEY]: 'refresh-1' });
    const tokens = await client(b, storage).restore();
    expect(b.refresh).toHaveBeenCalledWith({ clientId: 'alveola-mobile', refreshToken: 'refresh-1' }, DISCOVERY);
    expect(tokens?.accessToken).toBe('access-2');
    expect(storage.data.get(REFRESH_TOKEN_KEY)).toBe('refresh-2');
  });

  it('invalid_grant — сеанс истёк: хранилище очищено', async () => {
    const b = backend({ refresh: jest.fn(() => Promise.reject(Object.assign(new Error('expired'), { code: 'invalid_grant' }))) });
    const storage = memoryStorage({ [REFRESH_TOKEN_KEY]: 'refresh-1', [ID_TOKEN_KEY]: 'id-1' });
    expect(await client(b, storage).restore()).toBeUndefined();
    expect(storage.data.size).toBe(0);
  });

  it('сетевой отказ — исключение, токен обновления остаётся', async () => {
    const b = backend({ refresh: jest.fn(() => Promise.reject(new Error('сеть'))) });
    const storage = memoryStorage({ [REFRESH_TOKEN_KEY]: 'refresh-1' });
    await expect(client(b, storage).restore()).rejects.toThrow('сеть');
    expect(storage.data.get(REFRESH_TOKEN_KEY)).toBe('refresh-1');
  });

  it('expiring — за минуту до истечения', () => {
    const c = client(backend(), memoryStorage(), () => 1_000_000);
    const t = { accessToken: 'a', refreshToken: 'r', idToken: undefined };
    expect(c.expiring({ ...t, expiresAt: 1_060_000 })).toBe(true);
    expect(c.expiring({ ...t, expiresAt: 1_060_001 })).toBe(false);
  });
});

describe('OidcClient.logout', () => {
  it('хранилище очищено, сеанс Keycloak завершён end_session с id_token_hint', async () => {
    const b = backend();
    const storage = memoryStorage({ [REFRESH_TOKEN_KEY]: 'refresh-1', [ID_TOKEN_KEY]: 'id-1' });
    await client(b, storage).logout(undefined);
    expect(storage.data.size).toBe(0);
    const url = new URL((b.openAuthSession.mock.calls[0] as [string, string])[0]);
    expect(url.origin + url.pathname).toBe(DISCOVERY.endSessionEndpoint);
    expect(url.searchParams.get('id_token_hint')).toBe('id-1');
    expect(url.searchParams.get('client_id')).toBe('alveola-mobile');
    expect(url.searchParams.get('post_logout_redirect_uri')).toBe(REDIRECT_URI);
  });

  it('отказ браузера не мешает выходу на устройстве', async () => {
    const b = backend({ openAuthSession: jest.fn(() => Promise.reject(new Error('нет браузера'))) });
    const storage = memoryStorage({ [REFRESH_TOKEN_KEY]: 'refresh-1', [ID_TOKEN_KEY]: 'id-1' });
    await expect(client(b, storage).logout(undefined)).resolves.toBeUndefined();
    expect(storage.data.size).toBe(0);
  });
});
