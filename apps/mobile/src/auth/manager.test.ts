import { fakeBackend, memoryStorage, token } from '../test/auth.ts';
import { AuthManager, LOGIN_FAILED, SESSION_EXPIRED } from './manager.ts';
import { OidcClient, REFRESH_TOKEN_KEY, type AuthBackend } from './oidc.ts';

function manager(b: AuthBackend, now: () => number, storage = memoryStorage()) {
  return new AuthManager(new OidcClient({ issuer: 'https://kc.test/realms/alveola', clientId: 'alveola-mobile', backend: b, storage, now }));
}

describe('AuthManager', () => {
  it('запуск без сохранённого сеанса — экран входа без сообщения', async () => {
    const m = manager(fakeBackend(), () => 0);
    expect(m.getState().status).toBe('restoring');
    await m.restore();
    expect(m.getState()).toEqual({ status: 'signedOut' });
  });

  it('сетевой отказ при восстановлении — экран входа с сообщением', async () => {
    const b = fakeBackend({ refresh: jest.fn(() => Promise.reject(new Error('сеть'))) });
    const m = manager(b, () => 0, memoryStorage({ [REFRESH_TOKEN_KEY]: 'r' }));
    await m.restore();
    expect(m.getState()).toEqual({ status: 'signedOut', message: LOGIN_FAILED });
  });

  it('свежий токен выдаётся без обновления; истекающий обновляется один раз на одновременные запросы', async () => {
    let now = 1_000_000; // issuedAt токена — 1000 с, срок 300 с
    const b = fakeBackend({
      refresh: jest.fn(() => Promise.resolve(token({ accessToken: 'access-2', issuedAt: 2_000 }))),
    });
    const m = manager(b, () => now);
    await m.login();
    expect(await m.accessToken()).toBe('access-1');
    now = 1_250_000; // до истечения 50 с — меньше запаса
    const tokens = await Promise.all([m.accessToken(), m.accessToken(), m.accessToken()]);
    expect(tokens).toEqual(['access-2', 'access-2', 'access-2']);
    expect(b.refresh).toHaveBeenCalledTimes(1);
  });

  it('обновление отвергнуто — сеанс завершён с сообщением', async () => {
    let now = 1_000_000;
    const b = fakeBackend({ refresh: jest.fn(() => Promise.reject(Object.assign(new Error('x'), { code: 'invalid_grant' }))) });
    const m = manager(b, () => now);
    await m.login();
    now = 2_000_000;
    expect(await m.accessToken()).toBeUndefined();
    expect(m.getState()).toEqual({ status: 'signedOut', message: SESSION_EXPIRED });
  });

  it('подписчики узнают о входе и выходе', async () => {
    const m = manager(fakeBackend(), () => 0);
    const seen: string[] = [];
    m.subscribe(() => seen.push(m.getState().status));
    await m.login();
    await m.logout();
    expect(seen).toEqual(['signedIn', 'signedOut']);
  });

  it('отмена входа — без сообщения об ошибке', async () => {
    const b = fakeBackend({ authorize: jest.fn(() => Promise.resolve({ result: { type: 'cancel' } as never, codeVerifier: 'v' })) });
    const m = manager(b, () => 0);
    await m.login();
    expect(m.getState()).toEqual({ status: 'signedOut' });
  });
});
