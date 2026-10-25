// Показатели качества воздуха для подписи значений: название, единица и
// точность. Общие для веб- и мобильного клиента (13a, раздел 9.1): одно и
// то же показание выглядит одинаково на дашборде сайта, на графике и в
// приложении. Перенесено из apps/web/src/history.ts в R2.7.2.

/** Показатель — имя поля в LatestReading, RawPoint и AggregatePoint контракта. */
export type Metric = 'co2Ppm' | 'temperatureC' | 'humidityPct' | 'aqi';

export interface MetricInfo {
  readonly label: string;
  /** Единица; пусто — безразмерный индекс. */
  readonly unit: string;
  /** Знаков после запятой: сервер передаёт значения как float32 (R0.6.6). */
  readonly digits: number;
}

export const METRICS: Record<Metric, MetricInfo> = {
  co2Ppm: { label: 'CO₂', unit: 'ppm', digits: 0 },
  temperatureC: { label: 'Температура', unit: '°C', digits: 1 },
  humidityPct: { label: 'Влажность', unit: '%', digits: 0 },
  aqi: { label: 'Индекс', unit: '', digits: 0 },
};

const formats = new Map<number, Intl.NumberFormat>();

/**
 * Значение показателя с единицей в русской локали: 22.399999618530273 °C
 * → «22,4 °C», 812 ppm → «812 ppm»; хвост двоичного представления float32
 * отбрасывается точностью показателя.
 */
export function formatMetric(metric: Metric, value: number): string {
  const { unit, digits } = METRICS[metric];
  let format = formats.get(digits);
  if (format === undefined) {
    format = new Intl.NumberFormat('ru-RU', { maximumFractionDigits: digits });
    formats.set(digits, format);
  }
  const text = format.format(value);
  return unit === '' ? text : `${text} ${unit}`;
}
