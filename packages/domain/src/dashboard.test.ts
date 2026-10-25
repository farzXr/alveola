import { describe, expect, it } from 'vitest';
import { mergeDashboard, type Device, type DeviceStatus, type LatestReading } from './dashboard.ts';

const device = (id: string, serialNumber: string, room?: string): Device => ({
  deviceId: id,
  serialNumber,
  status: 'bound',
  siteId: null,
  bindingGeneration: 1,
  ...(room === undefined ? {} : { room }),
});

const reading = (id: string, status: DeviceStatus['status']): LatestReading => ({
  deviceId: id,
  observedAt: '2026-10-04T11:00:00Z',
  aqi: 40,
  connectivity: { deviceId: id, status },
});

describe('mergeDashboard', () => {
  it('строка на каждое устройство, по подписи; подпись — помещение или серийный номер', () => {
    const rows = mergeDashboard(
      [device('a', 'SN-10'), device('b', 'SN-2', 'Офис'), device('c', 'SN-3', 'Зал 10'), device('d', 'SN-4', 'Зал 9')],
      [],
      [],
    );
    // Числа в подписи сравниваются как числа: «Зал 9» раньше «Зал 10»;
    // по правилам русской локали кириллица идёт раньше латиницы.
    expect(rows.map((r) => r.name)).toEqual(['Зал 9', 'Зал 10', 'Офис', 'SN-10']);
  });

  it('состояние — из пакетного запроса, иначе из показания, иначе «нет сведений»', () => {
    const rows = mergeDashboard(
      [device('a', 'A'), device('b', 'B'), device('c', 'C')],
      [reading('a', 'online'), reading('b', 'offline')],
      [{ deviceId: 'a', status: 'offline' }],
    );
    expect(rows.map((r) => [r.name, r.connectivity.status])).toEqual([
      ['A', 'offline'],
      ['B', 'offline'],
      ['C', 'unknown'],
    ]);
    expect(rows[2]!.reading).toBeUndefined();
  });

  it('показание устройства не из перечня не порождает строку', () => {
    expect(mergeDashboard([device('a', 'A')], [reading('x', 'online')], [])).toHaveLength(1);
  });
});
