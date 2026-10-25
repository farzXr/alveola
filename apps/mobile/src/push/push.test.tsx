import { fireEvent, screen } from '@testing-library/react-native';
import { act } from 'react';
import { createMobileApi } from '../api.ts';
import { json, mockFetch, noContent, TEST_BASE_URL } from '../test/api.ts';
import { memoryStorage } from '../test/auth.ts';
import { EMAIL_CHANNEL, PUSH_CONFIG, PUSH_NOTICE, orgRoutes } from '../test/fixtures.ts';
import { fakePushService, fakeTransport } from '../test/push.ts';
import { USER, renderApp } from '../test/render.tsx';
import { PUSH_DEVICE_KEY, alertFromData, chooseTransport, rotateToken, saveDevice, verifyFromMessage } from './registration.ts';

const CHANNELS = '/organizations/org1/notifications/channels';

const pendingRuStore = {
  id: 'ch-rs',
  channel: 'push',
  pushProvider: 'rustore',
  maskedAddress: 'RuStore …0001',
  verificationStatus: 'pending',
  consentVersion: '2026-10-push-2',
};
const verifiedRuStore = { ...pendingRuStore, verificationStatus: 'verified', verifiedAt: '2026-10-25T09:00:05Z' };

function api(routes: Parameters<typeof mockFetch>[0]) {
  const server = mockFetch(routes);
  const client = createMobileApi({
    baseUrl: TEST_BASE_URL,
    auth: { accessToken: () => Promise.resolve('access-1'), expire: () => undefined },
    fetch: server.fetch,
    newIdempotencyKey: () => 'idem-1',
  });
  return { server, client };
}

async function openProfile() {
  await screen.findByText('Переговорная');
  await fireEvent.press(screen.getByText('Профиль'));
  await screen.findByText(USER.displayName);
}

describe('выбор провайдера (TC-FR27a-01, 10d/05)', () => {
  it('RuStore раньше FCM; недоступный или не подключённый на сервере пропускается', async () => {
    const rustore = fakeTransport('rustore');
    const fcm = fakeTransport('fcm');
    expect((await chooseTransport(['rustore', 'fcm'], [rustore, fcm]))?.provider).toBe('rustore');
    expect((await chooseTransport(['fcm'], [rustore, fcm]))?.provider).toBe('fcm');
    const noRuStore = fakeTransport('rustore', { available: false });
    expect((await chooseTransport(['rustore', 'fcm'], [noRuStore, fcm]))?.provider).toBe('fcm');
    expect(await chooseTransport(['webpush'], [rustore, fcm])).toBeUndefined();
  });
});

describe('регистрация токена', () => {
  it('код из сообщения — verifyContactChannel; иное сообщение не трогает сервер', async () => {
    const { server, client } = api({ [`POST ${CHANNELS}/ch-rs/verify`]: () => json(200, verifiedRuStore) });
    const c = await verifyFromMessage(client, 'org1', { type: 'channel_verification', channelId: 'ch-rs', code: '123456' });
    expect(c?.verificationStatus).toBe('verified');
    expect(await verifyFromMessage(client, 'org1', { type: 'alert', alertId: 'a1' })).toBeUndefined();
    expect(server.requests).toHaveLength(1);
  });

  it('смена токена провайдером: канал с новым токеном и той же версией согласия, прежний удаляется', async () => {
    const bodies: unknown[] = [];
    const { server, client } = api({
      [`POST ${CHANNELS}`]: async (r) => {
        bodies.push(await r.json());
        return json(201, { ...pendingRuStore, id: 'ch-rs-2', maskedAddress: 'RuStore …0002' });
      },
      [`DELETE ${CHANNELS}/ch-rs`]: () => noContent(),
    });
    const storage = memoryStorage();
    await saveDevice(storage, { orgId: 'org1', channelId: 'ch-rs', provider: 'rustore', token: 'tok-1', consentVersion: 'v-1' });

    expect(await rotateToken(client, storage, 'org1', 'fcm', 'other')).toBe(false);
    expect(await rotateToken(client, storage, 'org1', 'rustore', 'tok-1')).toBe(false);
    expect(server.requests).toHaveLength(0);

    expect(await rotateToken(client, storage, 'org1', 'rustore', 'tok-2')).toBe(true);
    expect(bodies).toEqual([{ channel: 'push', pushProvider: 'rustore', address: 'tok-2', consentVersion: 'v-1' }]);
    expect(server.calls(`DELETE ${CHANNELS}/ch-rs`)).toHaveLength(1);
    expect(JSON.parse(storage.data.get(PUSH_DEVICE_KEY) ?? '{}')).toMatchObject({ channelId: 'ch-rs-2', token: 'tok-2' });
  });

  it('тревога уведомления — идентификатор для перехода', () => {
    expect(alertFromData({ type: 'alert', alertId: 'a1', repeatIndex: '0' })).toBe('a1');
    expect(alertFromData({ type: 'channel_verification', channelId: 'c' })).toBeUndefined();
    expect(alertFromData(undefined)).toBeUndefined();
  });
});

describe('раздел профиля «Push-уведомления на этом телефоне» (US-606)', () => {
  it('предупреждение до подписки; согласие → разрешение → токен RuStore → канал; код из сообщения подтверждает', async () => {
    const rustore = fakeTransport('rustore', { token: 'rustore-token-0001' });
    const push = fakePushService([rustore, fakeTransport('fcm')]);
    const bodies: unknown[] = [];
    let channels: unknown[] = [EMAIL_CHANNEL];
    const { server } = await renderApp(
      orgRoutes({
        [`GET ${CHANNELS}`]: () => json(200, { items: channels, nextCursor: null }),
        [`POST ${CHANNELS}`]: async (r) => {
          bodies.push(await r.json());
          channels = [EMAIL_CHANNEL, pendingRuStore];
          return json(201, pendingRuStore);
        },
        [`POST ${CHANNELS}/ch-rs/verify`]: () => {
          channels = [EMAIL_CHANNEL, verifiedRuStore];
          return json(200, verifiedRuStore);
        },
      }),
      { signedIn: true, push },
    );
    await openProfile();

    expect(await screen.findByText(/через RuStore, даже когда приложение закрыто/)).toBeOnTheScreen();
    await fireEvent.press(screen.getByText('Включить уведомления'));
    expect(screen.getByText(PUSH_NOTICE)).toBeOnTheScreen();
    expect(screen.getByText(/Версия предупреждения: 2026-10-push-2/)).toBeOnTheScreen();
    expect(push.requestPermission).not.toHaveBeenCalled();
    await fireEvent.press(screen.getByText('Принимаю, включить'));

    expect(await screen.findByText(/Ожидаем подтверждения от RuStore/)).toBeOnTheScreen();
    expect(push.requestPermission).toHaveBeenCalledTimes(1);
    expect(bodies).toEqual([
      { channel: 'push', pushProvider: 'rustore', address: 'rustore-token-0001', consentVersion: '2026-10-push-2' },
    ]);

    act(() => {
      rustore.emitMessage({ type: 'channel_verification', channelId: 'ch-rs', code: '123456' });
    });
    expect(await screen.findByText(/приходят на этот телефон \(RuStore …0001\)/)).toBeOnTheScreen();
    expect(server.calls(`POST ${CHANNELS}/ch-rs/verify`)).toHaveLength(1);
  });

  it('push не включён владельцем (EN-R2.7c) — кнопки нет', async () => {
    await renderApp(
      orgRoutes({
        'GET /organizations/org1/notifications/push-config': () => json(200, { ...PUSH_CONFIG, organizationEnabled: false }),
      }),
      { signedIn: true },
    );
    await openProfile();
    expect(await screen.findByText(/Push-уведомления в организации не включены/)).toBeOnTheScreen();
    expect(screen.queryByText('Включить уведомления')).toBeNull();
  });

  it('без RuStore и сервисов Google — пояснение', async () => {
    const push = fakePushService([fakeTransport('rustore', { available: false }), fakeTransport('fcm', { available: false })]);
    await renderApp(orgRoutes(), { signedIn: true, push });
    await openProfile();
    expect(await screen.findByText(/нет службы push, подключённой к Alveola/)).toBeOnTheScreen();
  });

  it('уведомления запрещены в Android — канал не заводится, объяснение', async () => {
    const push = fakePushService(undefined, { permission: false });
    const { server } = await renderApp(orgRoutes(), { signedIn: true, push });
    await openProfile();
    await fireEvent.press(await screen.findByText('Включить уведомления'));
    await fireEvent.press(screen.getByText('Принимаю, включить'));
    expect(await screen.findByText(/Уведомления для Alveola запрещены/)).toBeOnTheScreen();
    expect(server.calls(`POST ${CHANNELS}`)).toHaveLength(0);
  });

  it('отключение и выход удаляют канал телефона', async () => {
    const push = fakePushService();
    await saveDevice(push.storage, { orgId: 'org1', channelId: 'ch-rs', provider: 'rustore', token: 't', consentVersion: 'v' });
    let channels: unknown[] = [EMAIL_CHANNEL, verifiedRuStore];
    const { server } = await renderApp(
      orgRoutes({
        [`GET ${CHANNELS}`]: () => json(200, { items: channels, nextCursor: null }),
        [`DELETE ${CHANNELS}/ch-rs`]: () => {
          channels = [EMAIL_CHANNEL];
          return noContent();
        },
      }),
      { signedIn: true, push },
    );
    await openProfile();
    await fireEvent.press(await screen.findByText('Отключить на этом телефоне'));
    expect(await screen.findByText('Включить уведомления')).toBeOnTheScreen();
    expect(server.calls(`DELETE ${CHANNELS}/ch-rs`)).toHaveLength(1);
    expect(push.storage.data.has(PUSH_DEVICE_KEY)).toBe(false);
  });
});

describe('нажатие на уведомление о тревоге', () => {
  it('открывает карточку тревоги — и в запущенном приложении, и при запуске уведомлением', async () => {
    const fcm = fakeTransport('fcm');
    fcm.launch = { type: 'alert', alertId: 'a1', repeatIndex: '0' };
    await renderApp(orgRoutes(), { signedIn: true, push: fakePushService([fakeTransport('rustore'), fcm]) });
    expect(await screen.findByText(/Сработала:/)).toBeOnTheScreen();
    await fireEvent.press(screen.getByText('‹ Назад'));
    expect(await screen.findByText('Переговорная')).toBeOnTheScreen();
    act(() => {
      fcm.emitOpen({ type: 'alert', alertId: 'a1', repeatIndex: '1' });
    });
    expect(await screen.findByText(/Сработала:/)).toBeOnTheScreen();
  });
});
