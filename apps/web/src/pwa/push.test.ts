import type { Schema } from '@alveola/api-client';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { json, mockApi, noContent, problem } from '../test/api.ts';
import { CSRF_TOKEN, ORG_ID, clearCsrfCookie, setCsrfCookie } from '../test/fixtures.ts';
import { ENDPOINT, MASK, VAPID_KEY, fakePush, fakeSubscription, unfakePush } from '../test/push.ts';
import { parseClientMessage } from './messages.ts';
import {
  PushError,
  browserChannel,
  disablePush,
  enablePush,
  maskEndpoint,
  pushSupport,
  urlBase64ToUint8Array,
} from './push.ts';

beforeEach(() => {
  setCsrfCookie();
});

afterEach(() => {
  vi.unstubAllGlobals();
  unfakePush();
  clearCsrfCookie();
});

const CHANNELS = `/organizations/${ORG_ID}/notifications/channels`;

const channel: Schema<'ContactChannel'> = {
  id: '0192f0c8-0000-7000-8000-0000000000f2',
  channel: 'push',
  pushProvider: 'webpush',
  maskedAddress: MASK,
  verificationStatus: 'pending',
  consentVersion: '2026-10-01',
};

describe('urlBase64ToUint8Array', () => {
  it('ключ VAPID — 65 байт несжатой точки P-256 (первый байт 0x04)', () => {
    const key = urlBase64ToUint8Array(VAPID_KEY);
    expect(key).toHaveLength(65);
    expect(key[0]).toBe(0x04);
    expect(urlBase64ToUint8Array('-_8')).toEqual(new Uint8Array([0xfb, 0xff]));
  });
});

describe('maskEndpoint и browserChannel', () => {
  it('маска — как у сервера: узел и последние четыре символа пути', () => {
    expect(maskEndpoint(ENDPOINT)).toBe(MASK);
    expect(maskEndpoint('https://push.example/ab')).toBe('push.example/***');
    expect(maskEndpoint('не адрес')).toBe('***');
  });

  it('канал этого браузера — push webpush с той же маской', () => {
    const email: Schema<'ContactChannel'> = { ...channel, id: 'e', channel: 'email', pushProvider: null, maskedAddress: 'o***@example.com' };
    const other = { ...channel, id: 'o', maskedAddress: 'fcm.googleapis.com/…0000' };
    expect(browserChannel([email, other, channel], { endpoint: ENDPOINT })?.id).toBe(channel.id);
    expect(browserChannel([email, other], { endpoint: ENDPOINT })).toBeUndefined();
    expect(browserChannel([channel], null)).toBeUndefined();
  });
});

describe('pushSupport', () => {
  const win = (userAgent: string, extra: Record<string, unknown> = {}, maxTouchPoints = 0) =>
    ({ navigator: { userAgent, maxTouchPoints, ...extra }, ...extra }) as unknown as Window;

  it('есть сервис-воркер, PushManager и Notification — поддерживается', () => {
    const w = { navigator: { serviceWorker: {}, userAgent: 'Chrome' }, PushManager: {}, Notification: {} } as unknown as Window;
    expect(pushSupport(w)).toBe('supported');
  });

  it('iPhone и iPad в Safari без установки — нужна установка на экран «Домой»', () => {
    expect(pushSupport(win('Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X)'))).toBe('needs-install');
    expect(pushSupport(win('Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)', {}, 5))).toBe('needs-install');
    expect(pushSupport(win('Mozilla/5.0 (X11; Linux x86_64) Firefox/140.0'))).toBe('unsupported');
  });
});

describe('enablePush', () => {
  it('разрешение → подписка с ключом VAPID → канал push с подпиской и версией согласия', async () => {
    const push = fakePush();
    const api = mockApi({ [`POST ${CHANNELS}`]: () => json(201, channel) });

    const created = await enablePush(ORG_ID, { vapidPublicKey: VAPID_KEY, consentVersion: '2026-10-01' });

    expect(created.id).toBe(channel.id);
    expect(push.notification.requestPermission).toHaveBeenCalledOnce();
    const [opts] = push.pushManager.subscribe.mock.calls[0]!;
    expect(opts.userVisibleOnly).toBe(true);
    expect(opts.applicationServerKey).toEqual(urlBase64ToUint8Array(VAPID_KEY));
    const [sent] = api.calls(`POST ${CHANNELS}`);
    expect(sent?.body).toEqual({
      channel: 'push',
      pushProvider: 'webpush',
      address: JSON.stringify({ endpoint: ENDPOINT, expirationTime: null, keys: { p256dh: 'p256dh-key', auth: 'auth-secret' } }),
      consentVersion: '2026-10-01',
    });
    expect(sent?.headers.get('X-CSRF-Token')).toBe(CSRF_TOKEN);
  });

  it('подписка с тем же ключом уже есть — новая не оформляется («Отправить код ещё раз»)', async () => {
    const push = fakePush({ permission: 'granted', subscription: fakeSubscription() });
    const api = mockApi({ [`POST ${CHANNELS}`]: () => json(201, channel) });

    await enablePush(ORG_ID, { vapidPublicKey: VAPID_KEY, consentVersion: '2026-10-01' });

    expect(push.pushManager.subscribe).not.toHaveBeenCalled();
    expect(api.calls(`POST ${CHANNELS}`)).toHaveLength(1);
  });

  it('подписка с другим ключом сервера — снимается и оформляется заново', async () => {
    const stale = fakeSubscription('BAAA');
    const push = fakePush({ permission: 'granted', subscription: stale });
    mockApi({ [`POST ${CHANNELS}`]: () => json(201, channel) });

    await enablePush(ORG_ID, { vapidPublicKey: VAPID_KEY, consentVersion: '2026-10-01' });

    expect(stale.unsubscribe).toHaveBeenCalledOnce();
    expect(push.pushManager.subscribe).toHaveBeenCalledOnce();
  });

  it.each<[NotificationPermission, PushError['reason']]>([
    ['denied', 'denied'],
    ['default', 'dismissed'],
  ])('ответ на запрос разрешения %s — PushError %s, подписки и запроса нет', async (answer, reason) => {
    const push = fakePush({ answer });
    const api = mockApi();

    await expect(enablePush(ORG_ID, { vapidPublicKey: VAPID_KEY, consentVersion: 'v' })).rejects.toMatchObject({ reason });
    expect(push.pushManager.subscribe).not.toHaveBeenCalled();
    expect(api.requests).toHaveLength(0);
  });

  it('воркер не зарегистрирован — PushError no-worker', async () => {
    fakePush({ registered: false });
    await expect(enablePush(ORG_ID, { vapidPublicKey: VAPID_KEY, consentVersion: 'v' })).rejects.toBeInstanceOf(PushError);
  });

  it('сервер отверг канал — подписка этого вызова снимается', async () => {
    const push = fakePush();
    mockApi({
      [`POST ${CHANNELS}`]: () =>
        problem(422, 'validation-failed', { errors: [{ pointer: '/consentVersion', detail: 'обязательна', code: 'required' }] }),
    });

    await expect(enablePush(ORG_ID, { vapidPublicKey: VAPID_KEY, consentVersion: '' })).rejects.toMatchObject({ status: 422 });
    expect(push.current()?.unsubscribe).toHaveBeenCalledOnce();
  });
});

describe('disablePush', () => {
  it('сначала удаляет канал на сервере, затем снимает подписку браузера', async () => {
    const subscription = fakeSubscription();
    const order: string[] = [];
    subscription.unsubscribe.mockImplementation(() => {
      order.push('unsubscribe');
      return Promise.resolve(true);
    });
    mockApi({
      [`DELETE ${CHANNELS}/${channel.id}`]: () => {
        order.push('DELETE');
        return noContent();
      },
    });

    await disablePush(
      ORG_ID,
      { registration: undefined, subscription: subscription as unknown as PushSubscription, permission: 'granted' },
      channel,
    );
    expect(order).toEqual(['DELETE', 'unsubscribe']);
  });

  it('канала уже нет (404) — подписка всё равно снимается; иной отказ — нет', async () => {
    const subscription = fakeSubscription();
    const state = { registration: undefined, subscription: subscription as unknown as PushSubscription, permission: 'granted' as const };
    const api = mockApi({ [`DELETE ${CHANNELS}/${channel.id}`]: () => problem(404, 'not-found') });
    await disablePush(ORG_ID, state, channel);
    expect(subscription.unsubscribe).toHaveBeenCalledOnce();

    api.on(`DELETE ${CHANNELS}/${channel.id}`, () => problem(503, 'unavailable'));
    await expect(disablePush(ORG_ID, state, channel)).rejects.toMatchObject({ status: 503 });
    expect(subscription.unsubscribe).toHaveBeenCalledOnce();
  });
});

describe('parseClientMessage', () => {
  it('код подтверждения и переход по пути своего источника', () => {
    expect(parseClientMessage({ type: 'channel_verification', channelId: 'c1', code: '1' })).toEqual({
      type: 'channel_verification',
      channelId: 'c1',
      code: '1',
    });
    expect(parseClientMessage({ type: 'navigate', url: '/alerts/a1' })).toEqual({ type: 'navigate', url: '/alerts/a1' });
  });

  it.each([null, 'строка', { type: 'navigate', url: 'https://evil.example/' }, { type: 'navigate', url: '//evil' }, { type: 'x' }])(
    'чужое сообщение %j — undefined',
    (data) => {
      expect(parseClientMessage(data)).toBeUndefined();
    },
  );
});
