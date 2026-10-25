import type { Alert } from './data.ts';
import { describeAlert } from './alerts.ts';

const base: Alert = {
  id: 'a1',
  deviceId: 'd1',
  siteId: null,
  kind: 'thresholdBreach',
  state: 'firing',
  severity: 'critical',
  metric: 'co2Ppm',
  value: 1523.6,
  threshold: 1500,
  repeatIndex: 0,
  triggeredAt: '2026-10-25T10:00:00Z',
};

describe('describeAlert', () => {
  it('показатель, значение и порог с единицей', () => {
    // Разделитель разрядов русской локали — неразрывный пробел.
    expect(describeAlert(base)).toBe('CO₂ 1\u00a0524 ppm, порог 1\u00a0500 ppm');
  });

  it('потеря связи и невозврат после обслуживания', () => {
    expect(describeAlert({ ...base, kind: 'deviceOffline', metric: null })).toBe('Нет связи с устройством');
    expect(describeAlert({ ...base, kind: 'deviceOffline', offlineReason: 'notReturnedAfterMaintenance' })).toBe(
      'Устройство не вернулось после перезагрузки или обновления',
    );
  });
});
