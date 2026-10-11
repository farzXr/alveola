import { describe, expect, it } from 'vitest';
import { buildChart, type AggregatePoint, type RawPoint, type TelemetryHistory } from './history.ts';

const T0 = Date.UTC(2026, 9, 3, 0, 0, 0);

function raw(i: number, version = 2, stepSec = 10): RawPoint {
  return {
    timestamp: new Date(T0 + i * stepSec * 1000).toISOString(),
    co2Ppm: 600 + (i % 100),
    temperatureC: 21.5,
    humidityPct: 40,
    aqi: 30 + (i % 10),
    aqiFormulaVersion: version,
  };
}

function agg(hour: number, version: number, samples: number, co2: [number, number], aqi: [number, number]): AggregatePoint {
  return {
    timestamp: new Date(T0 + hour * 3_600_000).toISOString(),
    samples,
    co2Ppm: { avg: co2[0], max: co2[1] },
    temperatureC: { avg: 21, max: 22 },
    humidityPct: { avg: 40, max: 41 },
    aqi: { avg: aqi[0], max: aqi[1] },
    aqiFormulaVersion: version,
  };
}

function history(resolution: TelemetryHistory['resolution'], points: (RawPoint | AggregatePoint)[]): TelemetryHistory {
  const versions = [...new Set(points.map((p) => p.aqiFormulaVersion))].sort();
  return {
    deviceId: 'd',
    resolution,
    aqiFormulaVersions: versions,
    comparable: versions.length <= 1,
    points,
  };
}

describe('buildChart', () => {
  it('сырые показания — один ряд значений показателя', () => {
    const chart = buildChart(history('raw', [raw(1), raw(0), raw(2)]), 'co2Ppm');

    // Точки упорядочены по времени, ось X — секунды Unix.
    expect(chart.xs).toEqual([T0 / 1000, T0 / 1000 + 10, T0 / 1000 + 20]);
    expect(chart.series).toEqual([{ label: 'CO₂', kind: 'raw', version: undefined, values: [600, 601, 602] }]);
    expect(chart.boundaries).toEqual([]);
  });

  it('агрегаты — среднее, максимум и число показаний в интервале', () => {
    const chart = buildChart(
      history('hour', [agg(0, 2, 120, [610, 700], [35, 40]), agg(1, 2, 3, [650, 900], [38, 60])]),
      'co2Ppm',
    );

    expect(chart.series.map((s) => [s.label, s.kind, s.values])).toEqual([
      ['CO₂, среднее', 'avg', [610, 650]],
      ['CO₂, максимум', 'max', [700, 900]],
      ['Показаний в интервале', 'samples', [120, 3]],
    ]);
  });

  it('метрики нет в агрегате — разрыв ряда, а не ноль', () => {
    const withoutCo2 = agg(1, 2, 5, [0, 0], [30, 31]);
    delete withoutCo2.co2Ppm;
    const chart = buildChart(history('hour', [agg(0, 2, 10, [610, 700], [35, 40]), withoutCo2]), 'co2Ppm');

    expect(chart.series[0]?.values).toEqual([610, null]);
    expect(chart.series[1]?.values).toEqual([700, null]);
  });

  describe('смена методики индекса', () => {
    // Час 1 — граница: агрегаты сгруппированы по версии, у часа две точки.
    const points = [
      agg(0, 1, 100, [600, 650], [40, 45]),
      agg(1, 1, 60, [700, 800], [50, 55]),
      agg(1, 2, 20, [900, 1000], [70, 80]),
      agg(2, 2, 120, [800, 850], [60, 66]),
    ];

    it('индекс — отдельные ряды на версию, граница отмечена', () => {
      const chart = buildChart(history('hour', points), 'aqi');

      expect(chart.xs).toHaveLength(3);
      expect(chart.series.map((s) => [s.label, s.values])).toEqual([
        ['Индекс, методика 1, среднее', [40, 50, null]],
        ['Индекс, методика 1, максимум', [45, 55, null]],
        ['Индекс, методика 2, среднее', [null, 70, 60]],
        ['Индекс, методика 2, максимум', [null, 80, 66]],
        ['Показаний в интервале', [100, 80, 120]],
      ]);
      expect(chart.boundaries).toEqual([{ x: T0 / 1000 + 3600, from: 1, to: 2 }]);
    });

    it('прочие показатели — одна линия: среднее часа взвешено по числу показаний', () => {
      const chart = buildChart(history('hour', points), 'co2Ppm');

      // (700·60 + 900·20) / 80 = 750; максимум — наибольший из двух.
      expect(chart.series.map((s) => [s.label, s.values])).toEqual([
        ['CO₂, среднее', [600, 750, 800]],
        ['CO₂, максимум', [650, 1000, 850]],
        ['Показаний в интервале', [100, 80, 120]],
      ]);
      // Граница вычислена, но экран показывает её только для индекса.
      expect(chart.boundaries).toHaveLength(1);
    });

    it('сырые показания разных версий — ряды индекса по версиям', () => {
      const chart = buildChart(history('raw', [raw(0, 1), raw(1, 1), raw(2, 2)]), 'aqi');

      expect(chart.series.map((s) => [s.label, s.values])).toEqual([
        ['Индекс, методика 1', [30, 31, null]],
        ['Индекс, методика 2', [null, null, 32]],
      ]);
      expect(chart.boundaries).toEqual([{ x: T0 / 1000 + 20, from: 1, to: 2 }]);
    });
  });

  it('пустое окно — пустые ряды', () => {
    const chart = buildChart(history('day', []), 'aqi');
    expect(chart.xs).toEqual([]);
    expect(chart.series.map((s) => s.values)).toEqual([[], [], []]);
  });

  // 13a, раздел 9.2: история за месяц — десятки тысяч точек на серию.
  // Предел запроса — 20 000 точек (MAX_POINTS); подготовка рядов не должна
  // быть заметна на фоне сетевого запроса.
  it('готовит 20 000 сырых точек быстрее 200 мс', () => {
    const points = Array.from({ length: 20_000 }, (_, i) => raw(20_000 - i, 2, 4));
    const started = performance.now();
    const chart = buildChart(history('raw', points), 'co2Ppm');
    const elapsed = performance.now() - started;

    expect(chart.xs).toHaveLength(20_000);
    expect(chart.series[0]?.values).toHaveLength(20_000);
    expect(elapsed).toBeLessThan(200);
  });
});
