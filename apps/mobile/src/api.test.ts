import { unwrap } from '@alveola/api-client';
import { createMobileApi } from './api.ts';
import { TEST_BASE_URL, json, mockFetch, problem } from './test/api.ts';

/** Сеанс с токеном token; null — сеанса нет. */
function auth(token: string | null = 'access-1') {
  return { accessToken: jest.fn(() => Promise.resolve(token ?? undefined)), expire: jest.fn() };
}

describe('createMobileApi', () => {
  it('Bearer-токен сеанса в каждом запросе, без CSRF', async () => {
    const m = mockFetch({ 'GET /me': () => json(200, { userId: 'u', email: 'a@b.c' }) });
    const api = createMobileApi({ baseUrl: TEST_BASE_URL, auth: auth(), fetch: m.fetch });
    await unwrap(api.GET('/me'));
    const [req] = m.calls('GET /me');
    expect(req!.headers.get('Authorization')).toBe('Bearer access-1');
    expect(req!.headers.has('X-CSRF-Token')).toBe(false);
  });

  it('изменяющий запрос получает Idempotency-Key', async () => {
    const m = mockFetch({ 'POST /organizations/o/alerts/a/ack': () => json(200, {}) });
    const api = createMobileApi({ baseUrl: TEST_BASE_URL, auth: auth(), fetch: m.fetch, newIdempotencyKey: () => 'key-1' });
    await api.POST('/organizations/{orgId}/alerts/{alertId}/ack', { params: { path: { orgId: 'o', alertId: 'a' } } });
    expect(m.requests[0]!.headers.get('Idempotency-Key')).toBe('key-1');
  });

  it('401 завершает сеанс', async () => {
    const a = auth();
    const m = mockFetch({ 'GET /me': () => problem(401, 'unauthorized') });
    await createMobileApi({ baseUrl: TEST_BASE_URL, auth: a, fetch: m.fetch }).GET('/me');
    expect(a.expire).toHaveBeenCalledTimes(1);
  });

  it('401 с требованием второго фактора (RFC 9470) сеанс не завершает', async () => {
    const a = auth();
    const m = mockFetch({
      'GET /me': () =>
        problem(401, 'unauthorized', {}, { 'WWW-Authenticate': 'Bearer error="insufficient_user_authentication", acr_values="mfa"' }),
    });
    await createMobileApi({ baseUrl: TEST_BASE_URL, auth: a, fetch: m.fetch }).GET('/me');
    expect(a.expire).not.toHaveBeenCalled();
  });

  it('без сеанса заголовка нет', async () => {
    const m = mockFetch({ 'GET /me': () => problem(401, 'unauthorized') });
    await createMobileApi({ baseUrl: TEST_BASE_URL, auth: auth(null), fetch: m.fetch }).GET('/me');
    expect(m.requests[0]!.headers.has('Authorization')).toBe(false);
  });
});
