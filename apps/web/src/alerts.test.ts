import { describe, expect, it } from 'vitest';
import { DEFAULT_ALERT_FILTERS, alertQuery, describeAlert, type Alert } from './alerts.ts';

const base: Alert = {
  id: '0192f0c8-0000-7000-8000-0000000000e1',
  deviceId: '0192f0c8-0000-7000-8000-0000000000a1',
  siteId: null,
  kind: 'thresholdBreach',
  state: 'firing',
  severity: 'warning',
  triggeredAt: '2026-10-04T10:00:00Z',
  repeatIndex: 0,
};

describe('describeAlert', () => {
  it('нарушение порога: показатель, значение (float32 округлено) и порог-снимок', () => {
    const alert: Alert = { ...base, ruleId: 'r', metric: 'temperatureC', value: 27.399999618530273, threshold: 26 };
    expect(describeAlert(alert)).toBe('Температура 27,4 °C, порог 26 °C');
    const co2: Alert = { ...base, ruleId: 'r', metric: 'co2Ppm', value: 1240, threshold: 1000 };
    expect(describeAlert(co2).replace(/\s/g, ' ')).toBe('CO₂ 1 240 ppm, порог 1 000 ppm');
  });

  it('потеря связи — без метрики, значения и порога', () => {
    expect(describeAlert({ ...base, kind: 'deviceOffline', ruleId: null, metric: null, value: null })).toBe(
      'Нет связи с устройством',
    );
  });

  it('не вернулось после обслуживания — своя строка (R1.2.5)', () => {
    expect(
      describeAlert({
        ...base,
        kind: 'deviceOffline',
        ruleId: null,
        metric: null,
        value: null,
        offlineReason: 'notReturnedAfterMaintenance',
      }),
    ).toBe('Устройство не вернулось после перезагрузки или обновления');
  });
});

describe('alertQuery', () => {
  it('по умолчанию — открытые тревоги, без устройства, площадки и границ', () => {
    expect(alertQuery(DEFAULT_ALERT_FILTERS, undefined)).toEqual({
      state: ['firing', 'acknowledged'],
      deviceId: undefined,
      siteIds: undefined,
      from: undefined,
      to: undefined,
      limit: 50,
      cursor: undefined,
    });
  });

  it('пустой набор состояний — параметр state не передаётся (все состояния)', () => {
    const q = alertQuery({ states: [], deviceId: 'd', siteId: '', from: '2026-10-01T00:00:00.000Z' }, 'c2');
    expect(q).toMatchObject({ state: undefined, deviceId: 'd', from: '2026-10-01T00:00:00.000Z', cursor: 'c2' });
  });

  it('площадка — siteIds из одного элемента (FR-57)', () => {
    expect(alertQuery({ ...DEFAULT_ALERT_FILTERS, siteId: 's1' }, undefined).siteIds).toEqual(['s1']);
  });
});
