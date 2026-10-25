import { describe, expect, it } from 'vitest';
import { METRICS, formatMetric } from './metrics.ts';

describe('formatMetric', () => {
  it('точность показателя и единица, русская локаль', () => {
    // float32 с сервера: хвост двоичного представления отбрасывается.
    expect(formatMetric('temperatureC', 22.399999618530273)).toBe('22,4 °C');
    expect(formatMetric('co2Ppm', 812.4)).toBe('812 ppm');
    expect(formatMetric('humidityPct', 41.6)).toBe('42 %');
  });

  it('индекс — без единицы', () => {
    expect(formatMetric('aqi', 57)).toBe('57');
  });

  it('у каждого показателя есть подпись', () => {
    for (const info of Object.values(METRICS)) expect(info.label).not.toBe('');
  });
});
