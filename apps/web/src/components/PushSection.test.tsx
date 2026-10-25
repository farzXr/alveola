import type { Schema } from '@alveola/api-client';
import { act, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { json, mockApi, noContent, problem } from '../test/api.ts';
import { ORG_ID, clearCsrfCookie, member, setCsrfCookie } from '../test/fixtures.ts';
import { MASK, VAPID_KEY, fakePush, fakeSubscription, unfakePush } from '../test/push.ts';
import { renderAt } from '../test/render.tsx';

beforeEach(() => {
  setCsrfCookie();
});

afterEach(() => {
  vi.unstubAllGlobals();
  unfakePush();
  clearCsrfCookie();
});

const CHANNELS = `/organizations/${ORG_ID}/notifications/channels`;
const PUSH_CONFIG = `/organizations/${ORG_ID}/notifications/push-config`;
const NOTICE =
  'Push-уведомления доставляются через службу push браузера, расположенную за пределами Российской Федерации.';

const email: Schema<'ContactChannel'> = {
  id: '0192f0c8-0000-7000-8000-0000000000f1',
  channel: 'email',
  pushProvider: null,
  maskedAddress: 'v***@example.com',
  verificationStatus: 'verified',
};

const pending: Schema<'ContactChannel'> = {
  id: '0192f0c8-0000-7000-8000-0000000000f2',
  channel: 'push',
  pushProvider: 'webpush',
  maskedAddress: MASK,
  verificationStatus: 'pending',
  consentVersion: '2026-10-01',
  consentAt: '2026-10-04T09:00:00Z',
};
const verified: Schema<'ContactChannel'> = { ...pending, verificationStatus: 'verified', verifiedAt: '2026-10-04T09:00:05Z' };

function pushApi(channels: Schema<'ContactChannel'>[] = [email], webPush: Schema<'PushConfig'>['webPush'] = { vapidPublicKey: VAPID_KEY }) {
  return mockApi({
    'GET /me': () => json(200, member('viewer')),
    [`GET ${CHANNELS}`]: () => json(200, { items: channels, nextCursor: null }),
    [`GET ${PUSH_CONFIG}`]: () =>
      json(200, {
        providers: webPush === null ? [] : ['webpush'],
        organizationEnabled: true,
        webPush,
        crossBorderNotice: { version: '2026-10-01', text: NOTICE },
      }),
  });
}

describe('PushSection — push-уведомления в этом браузере (US-903)', () => {
  it('предупреждение о трансграничной передаче до подписки; согласие → подписка → канал с версией согласия', async () => {
    const push = fakePush();
    const api = pushApi();
    renderAt('/settings/notifications');

    await userEvent.click(await screen.findByRole('button', { name: 'Включить уведомления' }));
    const dialog = screen.getByRole('dialog', { name: 'Передача данных за пределы России' });
    expect(dialog).toHaveTextContent(NOTICE);
    expect(dialog).toHaveTextContent('Версия предупреждения: 2026-10-01');
    // До согласия — ни разрешения, ни подписки, ни канала.
    expect(push.notification.requestPermission).not.toHaveBeenCalled();
    expect(api.calls(`POST ${CHANNELS}`)).toHaveLength(0);

    api.on(`POST ${CHANNELS}`, () => json(201, pending));
    api.on(`GET ${CHANNELS}`, () => json(200, { items: [email, pending], nextCursor: null }));
    await userEvent.click(within(dialog).getByRole('button', { name: 'Принимаю, включить' }));

    expect(await screen.findByText(/Ожидаем подтверждения от службы push браузера/)).toBeInTheDocument();
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(push.pushManager.subscribe).toHaveBeenCalledOnce();
    const [sent] = api.calls(`POST ${CHANNELS}`);
    expect(sent?.body).toMatchObject({ channel: 'push', pushProvider: 'webpush', consentVersion: '2026-10-01' });
  });

  it('код из сообщения воркера — verifyContactChannel; канал подтверждён', async () => {
    const push = fakePush({ permission: 'granted', subscription: fakeSubscription() });
    const api = pushApi([email, pending]);
    api.on(`POST ${CHANNELS}/${pending.id}/verify`, () => json(200, verified));
    renderAt('/settings/notifications');

    expect(await screen.findByText(/Ожидаем подтверждения/)).toBeInTheDocument();
    api.on(`GET ${CHANNELS}`, () => json(200, { items: [email, verified], nextCursor: null }));
    act(() => {
      push.postMessage({ type: 'channel_verification', channelId: pending.id, code: '483920' });
    });

    expect(await screen.findByText('Включены')).toBeInTheDocument();
    expect(screen.getByText(`Оповещения о тревогах приходят в этот браузер (${MASK}).`)).toBeInTheDocument();
    expect(api.calls(`POST ${CHANNELS}/${pending.id}/verify`)[0]?.body).toEqual({ code: '483920' });
    expect(push.container.startMessages).toHaveBeenCalled();
  });

  it('422 при подтверждении — код неверен или просрочен; «Отправить код ещё раз» — тот же канал без новой подписки', async () => {
    const push = fakePush({ permission: 'granted', subscription: fakeSubscription() });
    const api = pushApi([email, pending]);
    api.on(`POST ${CHANNELS}/${pending.id}/verify`, () =>
      problem(422, 'validation-failed', { errors: [{ pointer: '/code', detail: 'Код неверен или просрочен.', code: 'invalid-code' }] }),
    );
    api.on(`POST ${CHANNELS}`, () => json(201, pending));
    renderAt('/settings/notifications');

    await screen.findByText(/Ожидаем подтверждения/);
    act(() => {
      push.postMessage({ type: 'channel_verification', channelId: pending.id, code: '000000' });
    });
    expect(await screen.findByText('Код подтверждения неверен или просрочен. Отправьте код ещё раз.')).toBeInTheDocument();

    await userEvent.click(screen.getByRole('button', { name: 'Отправить код ещё раз' }));
    await vi.waitFor(() => {
      expect(api.calls(`POST ${CHANNELS}`)).toHaveLength(1);
    });
    expect(api.calls(`POST ${CHANNELS}`)[0]?.body).toMatchObject({ consentVersion: '2026-10-01' });
    expect(push.pushManager.subscribe).not.toHaveBeenCalled();
  });

  it('отключение: канал удаляется, подписка снимается', async () => {
    const subscription = fakeSubscription();
    fakePush({ permission: 'granted', subscription });
    const api = pushApi([email, verified]);
    api.on(`DELETE ${CHANNELS}/${verified.id}`, () => noContent());
    renderAt('/settings/notifications');

    await screen.findByText('Включены');
    api.on(`GET ${CHANNELS}`, () => json(200, { items: [email], nextCursor: null }));
    await userEvent.click(screen.getByRole('button', { name: 'Отключить в этом браузере' }));

    expect(await screen.findByRole('button', { name: 'Включить уведомления' })).toBeInTheDocument();
    expect(api.calls(`DELETE ${CHANNELS}/${verified.id}`)).toHaveLength(1);
    expect(subscription.unsubscribe).toHaveBeenCalledOnce();
  });

  it('уведомления запрещены в браузере — объяснение после попытки', async () => {
    fakePush({ answer: 'denied' });
    const api = pushApi();
    renderAt('/settings/notifications');

    await userEvent.click(await screen.findByRole('button', { name: 'Включить уведомления' }));
    await userEvent.click(screen.getByRole('button', { name: 'Принимаю, включить' }));

    expect(await screen.findByText('Уведомления не включены')).toBeInTheDocument();
    expect(screen.getByText(/Уведомления для сайта запрещены в браузере/)).toBeInTheDocument();
    expect(api.calls(`POST ${CHANNELS}`)).toHaveLength(0);
  });

  it('push на сервере выключен (webPush null) — включать нечего', async () => {
    fakePush();
    pushApi([email], null);
    renderAt('/settings/notifications');

    expect(await screen.findByText(/Push-уведомления на сервере не настроены/)).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Включить уведомления' })).not.toBeInTheDocument();
  });

  it('push в организации не включён владельцем (EN-R2.7c) — кнопки нет, участнику без ссылки на настройку', async () => {
    fakePush();
    const api = pushApi();
    api.on(`GET ${PUSH_CONFIG}`, () =>
      json(200, {
        providers: ['webpush'],
        organizationEnabled: false,
        webPush: { vapidPublicKey: VAPID_KEY },
        crossBorderNotice: { version: '2026-10-01', text: NOTICE },
      }),
    );
    renderAt('/settings/notifications');

    expect(await screen.findByText(/Push-уведомления в организации не включены/)).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Включить уведомления' })).not.toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Включить в настройках организации' })).not.toBeInTheDocument();
  });

  it('воркер не зарегистрирован (dev-сервер) — пояснение', async () => {
    fakePush({ registered: false });
    pushApi();
    renderAt('/settings/notifications');

    expect(await screen.findByText(/Сервис-воркер приложения не зарегистрирован/)).toBeInTheDocument();
  });

  it('браузер без push — пояснение без запроса параметров', async () => {
    const api = pushApi();
    renderAt('/settings/notifications');

    expect(await screen.findByText(/Этот браузер не поддерживает push-уведомления/)).toBeInTheDocument();
    expect(api.calls(`GET ${PUSH_CONFIG}`)).toHaveLength(0);
  });

  it('щелчок по оповещению — воркер передаёт адрес, приложение переходит на карточку тревоги', async () => {
    const push = fakePush();
    pushApi();
    const { router } = renderAt('/settings/notifications');

    await screen.findByRole('button', { name: 'Включить уведомления' });
    act(() => {
      push.postMessage({ type: 'navigate', url: '/alerts/0192f0c8-0000-7000-8000-0000000000e1' });
    });

    await vi.waitFor(() => {
      expect(router.state.location.pathname).toBe('/alerts/0192f0c8-0000-7000-8000-0000000000e1');
    });
  });
});
