import { describe, expect, it, vi } from 'vitest';
import type { ContactChannel } from '../channels.ts';
import { parseClientMessage } from './messages.ts';
import { resubscribeIfChanged, type ResubscribeDeps } from './resubscribe.ts';

const VAPID = 'BIYSftUzj-gIs4oh75VMgXczX-HqmBqa01CSDeN8_2bU3HV02hC1QNhxSQWmH42nNTcmqeYB1cGDmoQl_dqsk-8';
const NEW_ENDPOINT = 'https://fcm.googleapis.com/fcm/send/abcd9f3a';

function channel(endpointMask: string, overrides: Partial<ContactChannel> = {}): ContactChannel {
  return {
    id: 'c-' + endpointMask,
    channel: 'push',
    pushProvider: 'webpush',
    maskedAddress: endpointMask,
    verificationStatus: 'verified',
    consentVersion: '2026-10-01',
    consentAt: '2026-10-01T09:00:00Z',
    verifiedAt: '2026-10-01T09:01:00Z',
    ...overrides,
  };
}

/** Окружение: отметка воркера, согласие, подписка браузера, каналы сервера. */
function deps(over: Partial<ResubscribeDeps> & { subscription?: PushSubscription | null } = {}) {
  const subscription = over.subscription === undefined ? ({ endpoint: NEW_ENDPOINT } as PushSubscription) : over.subscription;
  const pushManager = {
    getSubscription: vi.fn(() => Promise.resolve(subscription)),
    subscribe: vi.fn(() => Promise.resolve({ endpoint: NEW_ENDPOINT } as PushSubscription)),
  };
  const d: ResubscribeDeps = {
    hasPendingChange: vi.fn(() => Promise.resolve(true)),
    clearPendingChange: vi.fn(() => Promise.resolve()),
    consent: vi.fn(() => '2026-10-01'),
    rememberConsent: vi.fn(),
    forgetConsent: vi.fn(),
    permission: vi.fn((): NotificationPermission => 'granted'),
    registration: vi.fn(() => Promise.resolve({ pushManager } as unknown as ServiceWorkerRegistration)),
    pushConfig: vi.fn(() => Promise.resolve({ vapidPublicKey: VAPID, version: '2026-10-01' })),
    channels: vi.fn(() => Promise.resolve([channel('fcm.googleapis.com/…OLD1')])),
    createChannel: vi.fn(() => Promise.resolve({})),
    ...over,
  };
  return { d, pushManager };
}

describe('resubscribeIfChanged (R1.6.6)', () => {
  it('отметка воркера и подписка без канала — регистрация с прежней версией согласия, отметка снята', async () => {
    const { d } = deps();
    expect(await resubscribeIfChanged('org', d)).toBe('registered');
    expect(d.createChannel).toHaveBeenCalledWith('org', { endpoint: NEW_ENDPOINT }, '2026-10-01');
    expect(d.clearPendingChange).toHaveBeenCalledOnce();
  });

  it('подписки нет (воркер не смог оформить) — оформляется с ключом сервера', async () => {
    const { d, pushManager } = deps({ subscription: null });
    expect(await resubscribeIfChanged('org', d)).toBe('registered');
    expect(pushManager.subscribe).toHaveBeenCalledWith(expect.objectContaining({ userVisibleOnly: true }));
  });

  it('канал новой подписки уже есть — без повторной регистрации', async () => {
    const { d } = deps({ channels: vi.fn(() => Promise.resolve([channel('fcm.googleapis.com/…9f3a')])) });
    expect(await resubscribeIfChanged('org', d)).toBe('already-registered');
    expect(d.createChannel).not.toHaveBeenCalled();
    expect(d.clearPendingChange).toHaveBeenCalledOnce();
  });

  it('версия предупреждения сменилась либо push здесь не включали — согласие заново, без регистрации', async () => {
    const changed = deps({ pushConfig: vi.fn(() => Promise.resolve({ vapidPublicKey: VAPID, version: '2026-12-01' })) });
    expect(await resubscribeIfChanged('org', changed.d)).toBe('consent-required');
    expect(changed.d.createChannel).not.toHaveBeenCalled();
    expect(changed.d.forgetConsent).toHaveBeenCalledOnce();
    const never = deps({ consent: vi.fn(() => null) });
    expect(await resubscribeIfChanged('org', never.d)).toBe('consent-required');
    expect(never.d.createChannel).not.toHaveBeenCalled();
  });

  it('уведомления больше не разрешены — отметка снята, без подписки', async () => {
    const { d, pushManager } = deps({ permission: vi.fn((): NotificationPermission => 'denied') });
    expect(await resubscribeIfChanged('org', d)).toBe('not-permitted');
    expect(pushManager.subscribe).not.toHaveBeenCalled();
    expect(d.createChannel).not.toHaveBeenCalled();
  });

  it('без отметки — ничего не регистрирует (канал удалён пользователем); согласие браузера до R1.6.6 запоминается', async () => {
    const { d } = deps({
      hasPendingChange: vi.fn(() => Promise.resolve(false)),
      consent: vi.fn(() => null),
      channels: vi.fn(() => Promise.resolve([channel('fcm.googleapis.com/…9f3a', { consentVersion: '2026-09-15' })])),
    });
    expect(await resubscribeIfChanged('org', d)).toBe('no-change');
    expect(d.createChannel).not.toHaveBeenCalled();
    expect(d.rememberConsent).toHaveBeenCalledWith('2026-09-15');
  });

  it('отказ API — исключение, отметка остаётся для следующего открытия', async () => {
    const { d } = deps({ createChannel: vi.fn(() => Promise.reject(new Error('503'))) });
    await expect(resubscribeIfChanged('org', d)).rejects.toThrow('503');
    expect(d.clearPendingChange).not.toHaveBeenCalled();
  });

  it('сообщение воркера о смене подписки разбирается', () => {
    expect(parseClientMessage({ type: 'push_subscription_changed' })).toEqual({ type: 'push_subscription_changed' });
  });
});
