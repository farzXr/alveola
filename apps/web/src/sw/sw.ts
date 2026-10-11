// Сервис-воркер веб-клиента (R0.9.7; US-903, FR-27a): установка на
// домашний экран и автономный запуск, Web Push.
//
// Собирается отдельно от приложения в dist/sw.js (плагин pwa.ts, формат
// iife): воркер — классический скрипт без импортов, и общий код с
// приложением не делит. Список предзагрузки и версию плагин подставляет
// на место __ALVEOLA_PRECACHE__ и __ALVEOLA_VERSION__.
//
// Что делает:
//   - install: кладёт в кэш версии все файлы сборки — вход, ленивые
//     экраны (DevicePage-*, uplot-*, …), стили, манифест и иконки: после
//     выпуска новой версии открытая страница прежней версии догружает
//     свои ленивые экраны из кэша, хотя на сервере их уже нет;
//   - activate: удаляет кэши прежних версий; новая версия вступает в силу,
//     когда закрыты все окна приложения (skipWaiting не вызывается —
//     иначе открытая страница прежней версии потеряла бы свои файлы);
//   - fetch: API (/api/**) не трогает никогда; переход по адресу — сеть,
//     без сети — index.html из кэша; файлы сборки — из кэша;
//   - push: тревога — оповещение; код подтверждения подписки — окнам
//     приложения (страница вызывает verifyContactChannel);
//   - pushsubscriptionchange: браузер сменил подписку — новая подписка с
//     тем же ключом сервера и отметка для страницы (R1.6.6);
//   - notificationclick: окно приложения на карточке тревоги.
import {
  PUSH_CHANGE_PATH,
  PUSH_STATE_CACHE,
  alertNotification,
  cacheName,
  clickTarget,
  fallbackNotification,
  parsePushMessage,
  routeRequest,
  staleCaches,
  verificationNotification,
  type ClientMessage,
  type NotificationSpec,
} from './logic.ts';

declare const self: ServiceWorkerGlobalScope;
declare const __ALVEOLA_PRECACHE__: string[];
declare const __ALVEOLA_VERSION__: string;

const CACHE = cacheName(__ALVEOLA_VERSION__);
const PRECACHE = new Set(__ALVEOLA_PRECACHE__);
const INDEX = '/index.html';

self.addEventListener('install', (event) => {
  event.waitUntil(caches.open(CACHE).then((cache) => cache.addAll([...PRECACHE])));
});

self.addEventListener('activate', (event) => {
  event.waitUntil(
    (async () => {
      const stale = staleCaches(await caches.keys(), CACHE);
      await Promise.all(stale.map((name) => caches.delete(name)));
      // Первая установка: страница, открытая до неё, получает воркер
      // сразу (сообщения push и щелчки по оповещениям) без перезагрузки.
      await self.clients.claim();
    })(),
  );
});

// ignoreVary: сервер статики может отвечать с Vary: Origin (так делает
// vite preview), а модульные скрипты запрашиваются в режиме cors с
// заголовком Origin; в кэш же файлы клала установка без него. С учётом
// Vary ни один такой файл не нашёлся бы, и без сети приложение не
// запустилось бы. Файлы сборки от Origin не зависят.
async function fromCache(request: Request | string): Promise<Response | undefined> {
  const cache = await caches.open(CACHE);
  return cache.match(request, { ignoreVary: true });
}

self.addEventListener('fetch', (event) => {
  const route = routeRequest(event.request, self.location.origin, PRECACHE);
  if (route === 'network') return;
  if (route === 'navigation') {
    event.respondWith(
      fetch(event.request).catch(async () => (await fromCache(INDEX)) ?? Response.error()),
    );
    return;
  }
  event.respondWith(fromCache(event.request).then((cached) => cached ?? fetch(event.request)));
});

/** Окна приложения, в том числе ещё не управляемые воркером (до claim). */
function windows(): Promise<readonly WindowClient[]> {
  return self.clients.matchAll({ type: 'window', includeUncontrolled: true });
}

function show(spec: NotificationSpec): Promise<void> {
  return self.registration.showNotification(spec.title, spec.options);
}

async function handlePush(text: string | undefined): Promise<void> {
  const message = parsePushMessage(text);
  if (message === undefined) {
    await show(fallbackNotification());
    return;
  }
  if (message.type === 'alert') {
    await show(alertNotification(message));
    return;
  }
  // Код подтверждения — странице: verifyContactChannel требует сессии и
  // CSRF, которых у воркера нет. Видимое окно — оповещение не нужно; иначе
  // браузер всё равно требует оповещения (userVisibleOnly).
  const clients = await windows();
  const out: ClientMessage = message;
  for (const client of clients) client.postMessage(out);
  if (!clients.some((client) => client.visibilityState === 'visible')) await show(verificationNotification());
}

self.addEventListener('push', (event) => {
  event.waitUntil(handlePush(event.data?.text()));
});

async function openTarget(url: string): Promise<void> {
  const clients = await windows();
  const client = clients.find((c) => new URL(c.url).origin === self.location.origin);
  if (client === undefined) {
    await self.clients.openWindow(url);
    return;
  }
  // Переход внутри приложения делает его маршрутизатор (без перезагрузки
  // страницы): воркер только передаёт адрес и выводит окно вперёд.
  const out: ClientMessage = { type: 'navigate', url };
  client.postMessage(out);
  await client.focus();
}

self.addEventListener('notificationclick', (event) => {
  event.notification.close();
  event.waitUntil(openTarget(clickTarget(event.notification.data)));
});

/**
 * Смена подписки браузером (R1.6.6; US-903, FR-27a): прежняя подписка
 * больше не доставляется. Новая — из события (Firefox) или оформляется
 * заново с ключом сервера прежней (Chromium присылает только прежнюю).
 * Канал на сервере воркер перерегистрировать не может — у него нет сессии
 * и CSRF-токена (createContactChannel их требует); поэтому он оставляет
 * отметку в Cache Storage и сообщает открытым окнам: страница
 * перерегистрирует канал своей сессией сейчас или при следующем открытии
 * (pwa/resubscribe.ts). Оформить подписку не удалось (ключа нет,
 * разрешение снято) — отметка всё равно остаётся: страница оформит её
 * сама с ключом из getPushConfig.
 */
async function handleSubscriptionChange(event: PushSubscriptionChangeEvent): Promise<void> {
  let subscription = event.newSubscription;
  const key = event.oldSubscription?.options.applicationServerKey ?? null;
  if (subscription === null && key !== null) {
    try {
      subscription = await self.registration.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: key });
    } catch {
      subscription = null;
    }
  }
  const cache = await caches.open(PUSH_STATE_CACHE);
  await cache.put(
    PUSH_CHANGE_PATH,
    new Response(JSON.stringify({ changedAt: Date.now(), resubscribed: subscription !== null }), {
      headers: { 'Content-Type': 'application/json' },
    }),
  );
  const out: ClientMessage = { type: 'push_subscription_changed' };
  for (const client of await windows()) client.postMessage(out);
}

self.addEventListener('pushsubscriptionchange', (event) => {
  event.waitUntil(handleSubscriptionChange(event));
});
