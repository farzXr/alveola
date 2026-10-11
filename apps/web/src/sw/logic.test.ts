// @vitest-environment node
import { describe, expect, it } from 'vitest';
import {
  alertNotification,
  cacheName,
  clickTarget,
  parsePushMessage,
  routeRequest,
  staleCaches,
} from './logic.ts';

const ORIGIN = 'https://app.alveola.ru';
const PRECACHED = new Set(['/index.html', '/assets/index-abc.js', '/assets/DevicePage-def.js', '/icons/icon-192.png']);

function req(path: string, mode: RequestMode = 'cors', method = 'GET') {
  return { url: path.startsWith('http') ? path : ORIGIN + path, mode, method };
}

describe('parsePushMessage', () => {
  it('код подтверждения и тревога — по формату сервера (R0.8.6)', () => {
    expect(parsePushMessage('{"type":"channel_verification","channelId":"c1","code":"123456"}')).toEqual({
      type: 'channel_verification',
      channelId: 'c1',
      code: '123456',
    });
    expect(
      parsePushMessage('{"type":"alert","alertId":"a1","repeatIndex":2,"title":"Alveola","body":"Тревога всё ещё не подтверждена."}'),
    ).toEqual({ type: 'alert', alertId: 'a1', repeatIndex: 2, title: 'Alveola', body: 'Тревога всё ещё не подтверждена.' });
  });

  it('недостающие поля тревоги — значения по умолчанию', () => {
    expect(parsePushMessage('{"type":"alert","alertId":"a1"}')).toEqual({
      type: 'alert',
      alertId: 'a1',
      repeatIndex: 0,
      title: 'Alveola',
      body: '',
    });
  });

  it.each([undefined, '', 'не JSON', '[]', '{"type":"alert"}', '{"type":"channel_verification","channelId":"c1"}', '{"type":"other"}'])(
    'непонятное сообщение %j — undefined',
    (text) => {
      expect(parsePushMessage(text)).toBeUndefined();
    },
  );
});

describe('alertNotification', () => {
  it('тег тревоги — напоминание заменяет прежнее оповещение; щелчок — карточка тревоги', () => {
    const spec = alertNotification({ type: 'alert', alertId: 'a/1', repeatIndex: 1, title: 'Alveola', body: 'Текст' });
    expect(spec.title).toBe('Alveola');
    expect(spec.options).toMatchObject({
      body: 'Текст',
      tag: 'alert-a/1',
      renotify: true,
      icon: '/icons/icon-192.png',
      badge: '/icons/badge-72.png',
      data: { url: '/alerts/a%2F1' },
    });
  });
});

describe('clickTarget', () => {
  it('только путь своего источника', () => {
    expect(clickTarget({ url: '/alerts/a1' })).toBe('/alerts/a1');
    expect(clickTarget({ url: '//evil.example/x' })).toBe('/');
    expect(clickTarget({ url: 'https://evil.example/' })).toBe('/');
    expect(clickTarget({ url: '/\\evil.example' })).toBe('/');
    expect(clickTarget(null)).toBe('/');
  });
});

describe('routeRequest', () => {
  it('API не кэшируется никогда — ни чтение, ни переход', () => {
    expect(routeRequest(req('/api/v1/me'), ORIGIN, PRECACHED)).toBe('network');
    expect(routeRequest(req('/api/v1/auth/login?returnTo=%2F', 'navigate'), ORIGIN, PRECACHED)).toBe('network');
    expect(routeRequest(req('/api'), ORIGIN, PRECACHED)).toBe('network');
  });

  it('переход по адресу приложения — navigation (сеть, без сети — index.html)', () => {
    expect(routeRequest(req('/alerts/a1', 'navigate'), ORIGIN, PRECACHED)).toBe('navigation');
    expect(routeRequest(req('/', 'navigate'), ORIGIN, PRECACHED)).toBe('navigation');
  });

  it('файлы сборки, в том числе ленивые экраны, — из кэша; прочее — сеть', () => {
    expect(routeRequest(req('/assets/DevicePage-def.js'), ORIGIN, PRECACHED)).toBe('cache');
    expect(routeRequest(req('/icons/icon-192.png'), ORIGIN, PRECACHED)).toBe('cache');
    expect(routeRequest(req('/assets/unknown.js'), ORIGIN, PRECACHED)).toBe('network');
  });

  it('чужой источник и изменяющие методы — сеть', () => {
    expect(routeRequest(req('https://fcm.googleapis.com/x'), ORIGIN, PRECACHED)).toBe('network');
    expect(routeRequest(req('/assets/index-abc.js', 'cors', 'POST'), ORIGIN, PRECACHED)).toBe('network');
  });
});

describe('кэши версий', () => {
  it('удаляются кэши приложения прежних версий, чужие не трогаются', () => {
    const current = cacheName('v2');
    expect(staleCaches(['alveola-shell-v1', current, 'other-cache'], current)).toEqual(['alveola-shell-v1']);
  });
});
