// Подделки push для тестов (R2.7.3): транспорт с управляемой
// доступностью и токеном и с генерацией событий провайдера (сообщение,
// новый токен, нажатие на уведомление), служба push над ними.
import type { PushService } from '../services.tsx';
import type { NativeProvider, PushData, PushTransport } from '../push/transport.ts';
import { memoryStorage } from './auth.ts';

export interface FakeTransport extends PushTransport {
  emitMessage(data: PushData): void;
  emitToken(token: string): void;
  emitOpen(data: PushData): void;
  launch: PushData | undefined;
}

export function fakeTransport(provider: NativeProvider, o: { available?: boolean; token?: string } = {}): FakeTransport {
  const listeners = { message: new Set<(d: PushData) => void>(), token: new Set<(t: string) => void>(), open: new Set<(d: PushData) => void>() };
  const sub = <T>(set: Set<T>, l: T) => {
    set.add(l);
    return () => {
      set.delete(l);
    };
  };
  const t: FakeTransport = {
    provider,
    launch: undefined,
    available: () => Promise.resolve(o.available ?? true),
    token: () => Promise.resolve(o.token ?? `${provider}-token-0001`),
    onMessage: (l) => sub(listeners.message, l),
    onToken: (l) => sub(listeners.token, l),
    onOpen: (l) => sub(listeners.open, l),
    launchData: () => {
      const d = t.launch;
      t.launch = undefined;
      return Promise.resolve(d);
    },
    emitMessage: (d) => {
      for (const l of listeners.message) l(d);
    },
    emitToken: (tok) => {
      for (const l of listeners.token) l(tok);
    },
    emitOpen: (d) => {
      for (const l of listeners.open) l(d);
    },
  };
  return t;
}

export function fakePushService(
  transports: PushTransport[] = [fakeTransport('rustore'), fakeTransport('fcm')],
  o: { permission?: boolean } = {},
): PushService & { storage: ReturnType<typeof memoryStorage>; requestPermission: jest.Mock; prepare: jest.Mock } {
  return {
    transports,
    storage: memoryStorage(),
    requestPermission: jest.fn(() => Promise.resolve(o.permission ?? true)),
    prepare: jest.fn(() => Promise.resolve()),
  };
}
