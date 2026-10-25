// Ответы сервера для тестов экранов.
import { json, type Handler } from './api.ts';
import { USER } from './render.tsx';

export const DEVICE = { deviceId: 'd1', serialNumber: 'SN-0001', siteId: null, status: 'bound', bindingGeneration: 1, room: 'Переговорная' };

export const READING = {
  deviceId: 'd1',
  observedAt: '2026-10-25T10:00:00Z',
  co2Ppm: 1210.4,
  temperatureC: 23.399999618530273,
  humidityPct: 44.2,
  aqi: 112,
  aqiCategory: 'unhealthyForSensitive',
  stale: false,
  activeAlertCount: 1,
  connectivity: { deviceId: 'd1', status: 'online' },
};

export const ALERT = {
  id: 'a1',
  deviceId: 'd1',
  siteId: null,
  kind: 'thresholdBreach',
  state: 'firing',
  severity: 'critical',
  metric: 'co2Ppm',
  value: 1210.4,
  threshold: 1200,
  repeatIndex: 1,
  triggeredAt: '2026-10-25T09:58:00Z',
};

/** Сервер организации из одного устройства с одной активной тревогой. */
export const PUSH_NOTICE = 'Push-уведомления доставляются через RuStore Push, Firebase Cloud Messaging…';

export const PUSH_CONFIG = {
  providers: ['rustore', 'webpush', 'fcm'],
  organizationEnabled: true,
  webPush: null,
  crossBorderNotice: { version: '2026-10-push-2', text: PUSH_NOTICE },
};

export const EMAIL_CHANNEL = {
  id: 'ch-email',
  channel: 'email',
  pushProvider: null,
  maskedAddress: 'o***@example.ru',
  verificationStatus: 'verified',
};

export function orgRoutes(extra: Record<string, Handler> = {}): Record<string, Handler> {
  return {
    'GET /me': () => json(200, USER),
    'GET /organizations/org1/devices': () => json(200, { items: [DEVICE] }),
    'GET /organizations/org1/telemetry/latest': () => json(200, { items: [READING] }),
    'GET /organizations/org1/devices/status': () => json(200, { items: [{ deviceId: 'd1', status: 'online' }] }),
    'GET /organizations/org1/alerts': () => json(200, { items: [ALERT] }),
    'GET /organizations/org1/alerts/a1': () => json(200, ALERT),
    // Push телефона (R2.7.3): включён владельцем, RuStore и FCM подключены.
    'GET /organizations/org1/notifications/push-config': () => json(200, PUSH_CONFIG),
    'GET /organizations/org1/notifications/channels': () => json(200, { items: [EMAIL_CHANNEL], nextCursor: null }),
    ...extra,
  };
}
