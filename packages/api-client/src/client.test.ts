import { describe, expect, it } from 'vitest';
import { ApiError, createApiClient, isProblem, readCookie, unwrap, type Problem } from './index.ts';

const ORG = '0192f0c8-0000-7000-8000-000000000001';
const ALERT = '0192f0c8-0000-7000-8000-000000000002';

// Тестовый fetch: запоминает запросы и отвечает заданным ответом. Тест
// идёт без браузера, поэтому базовый адрес абсолютный: Request в Node.js
// не принимает относительный URL.
function recordingFetch(respond: (request: Request) => Response) {
  const requests: Request[] = [];
  const fetch = (request: Request) => {
    requests.push(request);
    return Promise.resolve(respond(request));
  };
  return { requests, fetch };
}

function json(status: number, body: unknown, contentType = 'application/json'): Response {
  return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': contentType } });
}

const notFound: Problem = {
  type: 'https://api.alveola.ru/problems/not-found',
  title: 'Ресурс не найден',
  status: 404,
};

describe('createApiClient', () => {
  it('обращается к /api/v1 и отправляет куки', async () => {
    const { requests, fetch } = recordingFetch(() =>
      json(200, { userId: ORG, email: 'a@example.com', organizationId: ORG, orgRole: 'owner' }),
    );
    const api = createApiClient({ baseUrl: 'http://localhost/api/v1', fetch });

    const me = await unwrap(api.GET('/me'));

    expect(me.orgRole).toBe('owner');
    expect(requests).toHaveLength(1);
    expect(requests[0]?.url).toBe('http://localhost/api/v1/me');
    expect(requests[0]?.credentials).toBe('include');
    expect(requests[0]?.headers.has('Idempotency-Key')).toBe(false);
  });

  it('подставляет Idempotency-Key и X-CSRF-Token в изменяющий запрос', async () => {
    const { requests, fetch } = recordingFetch(() => json(200, {}));
    const api = createApiClient({
      baseUrl: 'http://localhost/api/v1',
      fetch,
      newIdempotencyKey: () => 'key-1',
      readCookies: () => 'theme=dark; __Host-csrf=csrf%2Btoken',
    });

    // Idempotency-Key обязателен по контракту, но не передаётся: его
    // подставляет клиент (ClientPaths). Ошибка типов здесь означала бы,
    // что ослабление типа сломалось.
    await api.POST('/organizations/{orgId}/alerts/{alertId}/ack', {
      params: { path: { orgId: ORG, alertId: ALERT } },
    });

    expect(requests[0]?.method).toBe('POST');
    expect(requests[0]?.headers.get('Idempotency-Key')).toBe('key-1');
    expect(requests[0]?.headers.get('X-CSRF-Token')).toBe('csrf+token');
  });

  it('не заменяет явно переданный ключ идемпотентности', async () => {
    const { requests, fetch } = recordingFetch(() => json(200, {}));
    const api = createApiClient({ baseUrl: 'http://localhost/api/v1', fetch, newIdempotencyKey: () => 'generated' });

    await api.POST('/organizations/{orgId}/alerts/{alertId}/ack', {
      params: { path: { orgId: ORG, alertId: ALERT }, header: { 'Idempotency-Key': 'explicit' } },
    });

    expect(requests[0]?.headers.get('Idempotency-Key')).toBe('explicit');
    // Куки __Host-csrf нет — заголовок не отправляется, сервер ответит 403.
    expect(requests[0]?.headers.has('X-CSRF-Token')).toBe(false);
  });

  it('по умолчанию порождает UUID в качестве ключа', async () => {
    const { requests, fetch } = recordingFetch(() => json(200, {}));
    const api = createApiClient({ baseUrl: 'http://localhost/api/v1', fetch });

    await api.POST('/organizations/{orgId}/alerts/{alertId}/ack', {
      params: { path: { orgId: ORG, alertId: ALERT } },
    });

    expect(requests[0]?.headers.get('Idempotency-Key')).toMatch(
      /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/,
    );
  });

  it('оставляет обязательными остальные заголовки контракта', () => {
    const api = createApiClient({ baseUrl: 'http://localhost/api/v1', fetch: () => Promise.resolve(json(200, {})) });
    // Проверка выполняется tsc (make web-lint), а не во время теста:
    // If-Match обязателен для изменения правила, и без него вызов не
    // компилируется.
    const call = () =>
      // @ts-expect-error -- нет обязательного заголовка If-Match
      api.PUT('/organizations/{orgId}/rules/{ruleId}', {
        params: { path: { orgId: ORG, ruleId: ALERT }, header: {} },
        body: { scope: 'device', deviceId: ALERT, metric: 'co2Ppm', operator: 'gt', value: 1000 },
      });
    expect(call).toBeTypeOf('function');
  });
});

describe('unwrap', () => {
  it('превращает application/problem+json в ApiError с телом Problem', async () => {
    const { fetch } = recordingFetch(() => json(404, notFound, 'application/problem+json'));
    const api = createApiClient({ baseUrl: 'http://localhost/api/v1', fetch });

    const error = await unwrap(api.GET('/me')).catch((e: unknown) => e);

    expect(error).toBeInstanceOf(ApiError);
    const apiError = error as ApiError;
    expect(apiError.status).toBe(404);
    expect(apiError.problem).toEqual(notFound);
    expect(apiError.is('https://api.alveola.ru/problems/not-found')).toBe(true);
    expect(apiError.message).toBe('404 Ресурс не найден');
  });

  it('сохраняет статус, если тело не Problem', async () => {
    const { fetch } = recordingFetch(
      () => new Response('<html>Bad Gateway</html>', { status: 502, headers: { 'Content-Type': 'text/html' } }),
    );
    const api = createApiClient({ baseUrl: 'http://localhost/api/v1', fetch });

    const error = (await unwrap(api.GET('/me')).catch((e: unknown) => e)) as ApiError;

    expect(error.status).toBe(502);
    expect(error.problem).toBeUndefined();
    expect(error.message).toBe('HTTP 502');
  });
});

describe('isProblem', () => {
  it('требует type, title и status', () => {
    expect(isProblem(notFound)).toBe(true);
    expect(isProblem({ type: notFound.type, title: 'x' })).toBe(false);
    expect(isProblem('Bad Gateway')).toBe(false);
    expect(isProblem(null)).toBe(false);
  });
});

describe('readCookie', () => {
  it('находит куку по точному имени', () => {
    expect(readCookie('a=1; __Host-csrf=abc; b=2', '__Host-csrf')).toBe('abc');
    expect(readCookie('x__Host-csrf=abc', '__Host-csrf')).toBeUndefined();
    expect(readCookie('', '__Host-csrf')).toBeUndefined();
  });
});
