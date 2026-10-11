// @vitest-environment node
//
// Сервис-воркер в поддельном окружении: self с регистрацией
// обработчиков, Cache Storage в памяти, окна приложения и оповещения —
// подменённые функции. Модуль загружается один раз (как воркер в
// браузере) и регистрирует обработчики событий; тесты вызывают их с
// поддельными событиями.
import { beforeAll, beforeEach, describe, expect, it, vi } from 'vitest';

const ORIGIN = 'https://app.alveola.ru';
const PRECACHE = ['/assets/DevicePage-def.js', '/assets/index-abc.js', '/index.html', '/manifest.webmanifest'];

type Handler = (event: unknown) => void;
const handlers = new Map<string, Handler>();

// Cache Storage в памяти: имя кэша → путь → ответ.
const storage = new Map<string, Map<string, Response>>();
const pathOf = (request: Request | string) => new URL(typeof request === 'string' ? request : request.url, ORIGIN).pathname;
const fakeCaches = {
  open: (name: string) => {
    const cache = storage.get(name) ?? new Map<string, Response>();
    storage.set(name, cache);
    return Promise.resolve({
      addAll: (urls: string[]) => {
        for (const url of urls) cache.set(url, new Response(`файл ${url}`));
        return Promise.resolve();
      },
      // Ответы статики приходят с Vary: Origin (vite preview): запрос с
      // Origin находит файл, только если Vary не учитывается.
      put: (request: Request | string, response: Response) => {
        cache.set(pathOf(request), response);
        return Promise.resolve();
      },
      match: (request: Request | string, options?: CacheQueryOptions) => {
        const origin = typeof request === 'string' ? null : request.headers.get('Origin');
        if (origin !== null && options?.ignoreVary !== true) return Promise.resolve(undefined);
        return Promise.resolve(cache.get(pathOf(request))?.clone());
      },
    });
  },
  keys: () => Promise.resolve([...storage.keys()]),
  delete: (name: string) => Promise.resolve(storage.delete(name)),
};

interface FakeClient {
  url: string;
  visibilityState: 'visible' | 'hidden';
  postMessage: ReturnType<typeof vi.fn>;
  focus: ReturnType<typeof vi.fn>;
}

let windows: FakeClient[] = [];
const fakeSelf = {
  location: { origin: ORIGIN },
  addEventListener: (type: string, handler: Handler) => {
    handlers.set(type, handler);
  },
  clients: {
    matchAll: vi.fn(() => Promise.resolve(windows)),
    claim: vi.fn(() => Promise.resolve()),
    openWindow: vi.fn(() => Promise.resolve(null)),
  },
  registration: {
    showNotification: vi.fn(() => Promise.resolve()),
    pushManager: { subscribe: vi.fn(() => Promise.resolve({ endpoint: 'https://push.example/new' })) },
  },
};
const fetchMock = vi.fn<(request: unknown) => Promise<Response>>();

function client(visibilityState: 'visible' | 'hidden' = 'visible'): FakeClient {
  return { url: `${ORIGIN}/devices`, visibilityState, postMessage: vi.fn(), focus: vi.fn(() => Promise.resolve()) };
}

/** Событие с waitUntil/respondWith: возвращает обещания, которые воркер отдал. */
function dispatch(type: string, fields: Record<string, unknown>) {
  const waits: Promise<unknown>[] = [];
  let response: Promise<Response> | undefined;
  handlers.get(type)?.({
    ...fields,
    waitUntil: (p: Promise<unknown>) => waits.push(p),
    respondWith: (p: Promise<Response>) => {
      response = p;
    },
  });
  return { done: Promise.all(waits), response };
}

function pushEvent(payload: unknown) {
  const text = typeof payload === 'string' ? payload : JSON.stringify(payload);
  return dispatch('push', { data: { text: () => text } });
}

beforeAll(async () => {
  vi.stubGlobal('self', fakeSelf);
  vi.stubGlobal('caches', fakeCaches);
  vi.stubGlobal('fetch', fetchMock);
  // Значения, которые при сборке подставляет плагин pwa.ts (define).
  vi.stubGlobal('__ALVEOLA_PRECACHE__', PRECACHE);
  vi.stubGlobal('__ALVEOLA_VERSION__', 'v2');
  await import('./sw.ts');
});

beforeEach(() => {
  windows = [];
  vi.clearAllMocks();
});

describe('установка и активация', () => {
  it('install кладёт в кэш версии все файлы сборки, в том числе ленивые экраны', async () => {
    storage.clear();
    await dispatch('install', {}).done;
    expect([...(storage.get('alveola-shell-v2')?.keys() ?? [])].sort()).toEqual(PRECACHE);
  });

  it('activate удаляет кэши прежних версий и берёт открытые окна', async () => {
    storage.set('alveola-shell-v1', new Map());
    storage.set('other-cache', new Map());
    await dispatch('activate', {}).done;
    expect([...storage.keys()].sort()).toEqual(['alveola-shell-v2', 'other-cache']);
    expect(fakeSelf.clients.claim).toHaveBeenCalledOnce();
  });
});

describe('fetch', () => {
  beforeAll(async () => {
    storage.clear();
    await dispatch('install', {}).done;
  });

  it('API — не трогает: ответ только с сервера', () => {
    const { response } = dispatch('fetch', { request: { url: `${ORIGIN}/api/v1/me`, method: 'GET', mode: 'cors' } });
    expect(response).toBeUndefined();
    const nav = dispatch('fetch', { request: { url: `${ORIGIN}/api/v1/auth/login`, method: 'GET', mode: 'navigate' } });
    expect(nav.response).toBeUndefined();
  });

  it('ленивый экран — из кэша без сети, хотя модуль запрошен с Origin (cors)', async () => {
    const request = {
      url: `${ORIGIN}/assets/DevicePage-def.js`,
      method: 'GET',
      mode: 'cors',
      headers: new Headers({ Origin: ORIGIN }),
    };
    const { response } = dispatch('fetch', { request });
    expect(await (await response)?.text()).toBe('файл /assets/DevicePage-def.js');
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it('переход — сеть; без сети — index.html из кэша', async () => {
    const request = { url: `${ORIGIN}/alerts/a1`, method: 'GET', mode: 'navigate', headers: new Headers() };
    fetchMock.mockResolvedValueOnce(new Response('свежий index'));
    expect(await (await dispatch('fetch', { request }).response)?.text()).toBe('свежий index');

    fetchMock.mockRejectedValueOnce(new TypeError('Failed to fetch'));
    expect(await (await dispatch('fetch', { request }).response)?.text()).toBe('файл /index.html');
  });
});

describe('push', () => {
  it('тревога — оповещение с тегом тревоги и переходом на карточку', async () => {
    await pushEvent({ type: 'alert', alertId: 'a1', repeatIndex: 0, title: 'Alveola', body: 'Сработала тревога.' }).done;
    expect(fakeSelf.registration.showNotification).toHaveBeenCalledWith(
      'Alveola',
      expect.objectContaining({ body: 'Сработала тревога.', tag: 'alert-a1', data: { url: '/alerts/a1' } }),
    );
  });

  it('код подтверждения — окнам приложения; видимое окно есть — без оповещения', async () => {
    const shown = client('visible');
    const background = client('hidden');
    windows = [shown, background];
    await pushEvent({ type: 'channel_verification', channelId: 'c1', code: '123456' }).done;
    const message = { type: 'channel_verification', channelId: 'c1', code: '123456' };
    expect(shown.postMessage).toHaveBeenCalledWith(message);
    expect(background.postMessage).toHaveBeenCalledWith(message);
    expect(fakeSelf.clients.matchAll).toHaveBeenCalledWith({ type: 'window', includeUncontrolled: true });
    expect(fakeSelf.registration.showNotification).not.toHaveBeenCalled();
  });

  it('код подтверждения без видимого окна — оповещение «откройте Alveola»', async () => {
    windows = [client('hidden')];
    await pushEvent({ type: 'channel_verification', channelId: 'c1', code: '123456' }).done;
    expect(fakeSelf.registration.showNotification).toHaveBeenCalledWith(
      'Alveola',
      expect.objectContaining({ data: { url: '/settings/notifications' } }),
    );
  });

  it('непонятное сообщение — общее оповещение (браузер требует оповещения на каждое)', async () => {
    await pushEvent('мусор').done;
    expect(fakeSelf.registration.showNotification).toHaveBeenCalledWith(
      'Alveola',
      expect.objectContaining({ body: 'Новое уведомление. Откройте Alveola.' }),
    );
  });
});

describe('notificationclick', () => {
  it('окно приложения открыто — переход его маршрутизатором и окно вперёд', async () => {
    const win = client('hidden');
    windows = [win];
    const close = vi.fn();
    await dispatch('notificationclick', { notification: { data: { url: '/alerts/a1' }, close } }).done;
    expect(close).toHaveBeenCalledOnce();
    expect(win.postMessage).toHaveBeenCalledWith({ type: 'navigate', url: '/alerts/a1' });
    expect(win.focus).toHaveBeenCalledOnce();
    expect(fakeSelf.clients.openWindow).not.toHaveBeenCalled();
  });

  it('окон нет — новое окно на карточке тревоги', async () => {
    await dispatch('notificationclick', { notification: { data: { url: '/alerts/a1' }, close: vi.fn() } }).done;
    expect(fakeSelf.clients.openWindow).toHaveBeenCalledWith('/alerts/a1');
  });
});

describe('pushsubscriptionchange (R1.6.6)', () => {
  it('прежняя подписка без новой — новая с тем же ключом, отметка для страницы, сообщение окнам', async () => {
    storage.delete('alveola-push-state');
    const win = client('hidden');
    windows = [win];
    const key = new Uint8Array([4, 1, 2, 3]).buffer;
    await dispatch('pushsubscriptionchange', { oldSubscription: { options: { applicationServerKey: key } }, newSubscription: null })
      .done;
    expect(fakeSelf.registration.pushManager.subscribe).toHaveBeenCalledWith({ userVisibleOnly: true, applicationServerKey: key });
    const mark = storage.get('alveola-push-state')?.get('/__alveola/push-subscription-change');
    expect(await mark?.clone().json()).toMatchObject({ resubscribed: true });
    expect(win.postMessage).toHaveBeenCalledWith({ type: 'push_subscription_changed' });
  });

  it('новая подписка в событии — без повторного оформления; отметка остаётся и после смены версии', async () => {
    storage.delete('alveola-push-state');
    await dispatch('pushsubscriptionchange', { oldSubscription: null, newSubscription: { endpoint: 'https://push.example/ff' } })
      .done;
    expect(fakeSelf.registration.pushManager.subscribe).not.toHaveBeenCalled();
    storage.set('alveola-shell-v1', new Map());
    await dispatch('activate', {}).done;
    expect(storage.has('alveola-push-state')).toBe(true);
  });

  it('оформить не удалось (ключа нет) — отметка всё равно: страница оформит подписку сама', async () => {
    storage.delete('alveola-push-state');
    await dispatch('pushsubscriptionchange', { oldSubscription: null, newSubscription: null }).done;
    const mark = storage.get('alveola-push-state')?.get('/__alveola/push-subscription-change');
    expect(await mark?.clone().json()).toMatchObject({ resubscribed: false });
  });
});
