// История показаний устройства (US-902, FR-25): запрос getTelemetryHistory
// и подготовка рядов для графика.
//
// Контракт задаёт три правила, которые клиент обязан соблюдать:
//   - разрешение сервер молча не понижает: окно шире допустимого для
//     разрешения — ответ 400 с allowedResolution и maxWindowSeconds
//     (HistoryRangeProblem); клиент перезапрашивает в допустимом
//     разрешении и сообщает об этом пользователю;
//   - точка сырых показаний (RawPoint) и точка агрегата (AggregatePoint,
//     avg/max и samples) — разные схемы, выбор — по resolution ответа;
//   - окно может охватывать смену методики индекса (aqiFormulaVersions,
//     comparable = false): граница отмечается, а значения индекса разных
//     версий не сливаются в одну линию. Агрегаты группируются по версии,
//     поэтому на границе у часа (суток) две точки — по одной на версию.
import { ApiError, unwrap, type Schema } from '@alveola/api-client';
import { keepPreviousData, useQuery } from '@tanstack/react-query';
import { api } from './api.ts';

export type Resolution = Schema<'TelemetryHistory'>['resolution'];
export type TelemetryHistory = Schema<'TelemetryHistory'>;
export type RawPoint = Schema<'RawPoint'>;
export type AggregatePoint = Schema<'AggregatePoint'>;
type HistoryRangeProblem = Schema<'HistoryRangeProblem'>;

/** Показатель графика — имя поля в RawPoint и AggregatePoint. */
export type Metric = 'co2Ppm' | 'temperatureC' | 'humidityPct' | 'aqi';

export const METRICS: Record<Metric, { label: string; unit: string; digits: number }> = {
  co2Ppm: { label: 'CO₂', unit: 'ppm', digits: 0 },
  temperatureC: { label: 'Температура', unit: '°C', digits: 1 },
  humidityPct: { label: 'Влажность', unit: '%', digits: 0 },
  aqi: { label: 'Индекс', unit: '', digits: 0 },
};

export const RESOLUTIONS: Record<Resolution, string> = {
  raw: 'Показания',
  hour: 'По часам',
  day: 'По суткам',
};

/**
 * Период: последние N секунд (окно отсчитывается от момента запроса) или
 * заданные пользователем границы.
 */
export type HistoryRange = { kind: 'last'; seconds: number } | { kind: 'custom'; from: string; to: string };

/**
 * Предел точек в запросе — наибольший по контракту (по умолчанию 5000).
 * Сырые показания за 24 ч при интервале 10 с — 8640 точек: с пределом по
 * умолчанию такой запрос отвергался бы, и пользователь не увидел бы сырых
 * данных за сутки. uPlot рисует 20 000 точек без задержки (13a,
 * раздел 9.2).
 */
export const MAX_POINTS = 20_000;

export interface HistoryResult {
  history: TelemetryHistory;
  from: string;
  to: string;
  /** Запрошенное разрешение, если сервер его отверг и ряд получен в allowedResolution. */
  rejected?: { resolution: Resolution; maxWindowSeconds: number | undefined };
}

function rangeProblem(error: unknown): HistoryRangeProblem | undefined {
  if (!(error instanceof ApiError) || error.status !== 400 || error.problem === undefined) return undefined;
  // Поля HistoryRangeProblem есть только у отказа по ширине окна и числу
  // точек; у прочих 400 (неразбираемый параметр, from не раньше to) их нет.
  const problem = error.problem as HistoryRangeProblem;
  return problem.allowedResolution === undefined ? undefined : problem;
}

function resolveWindow(range: HistoryRange, now: number): { from: string; to: string } {
  if (range.kind === 'custom') return { from: range.from, to: range.to };
  return { from: new Date(now - range.seconds * 1000).toISOString(), to: new Date(now).toISOString() };
}

export async function fetchHistory(
  orgId: string,
  deviceId: string,
  range: HistoryRange,
  resolution: Resolution,
): Promise<HistoryResult> {
  const { from, to } = resolveWindow(range, Date.now());
  const get = (r: Resolution) =>
    unwrap(
      api.GET('/organizations/{orgId}/devices/{deviceId}/telemetry/history', {
        params: { path: { orgId, deviceId }, query: { from, to, resolution: r, maxPoints: MAX_POINTS } },
      }),
    );
  try {
    return { history: await get(resolution), from, to };
  } catch (error) {
    const problem = rangeProblem(error);
    if (problem?.allowedResolution === undefined || problem.allowedResolution === resolution) throw error;
    // Перезапрос в допустимом разрешении — не молчаливый: результат несёт
    // отвергнутое разрешение, и экран говорит об этом пользователю.
    const history = await get(problem.allowedResolution);
    return { history, from, to, rejected: { resolution, maxWindowSeconds: problem.maxWindowSeconds } };
  }
}

export function useHistory(orgId: string, deviceId: string, range: HistoryRange, resolution: Resolution) {
  return useQuery({
    queryKey: ['history', orgId, deviceId, range, resolution],
    queryFn: () => fetchHistory(orgId, deviceId, range, resolution),
    // Прежний график остаётся на экране, пока грузится новый период: без
    // этого каждая смена периода мигала бы пустым местом.
    placeholderData: keepPreviousData,
  });
}

// --- Ряды графика ----------------------------------------------------------

export type SeriesKind = 'raw' | 'avg' | 'max' | 'samples';

export interface ChartSeries {
  label: string;
  kind: SeriesKind;
  /** Версия методики индекса — у рядов индекса, разделённых по версиям. */
  version?: number;
  values: (number | null)[];
}

export interface VersionBoundary {
  /** Время первой точки новой версии, секунды Unix (ось X uPlot). */
  x: number;
  from: number;
  to: number;
}

export interface ChartData {
  resolution: Resolution;
  /** Ось X: секунды Unix по возрастанию, без повторов. */
  xs: number[];
  series: ChartSeries[];
  boundaries: VersionBoundary[];
}

type Point = RawPoint | AggregatePoint;

/** Среднее по точкам одного интервала, взвешенное числом показаний. */
function combinedAvg(values: { avg: number; samples: number }[]): number {
  const samples = values.reduce((sum, v) => sum + v.samples, 0);
  if (samples === 0) return values.reduce((sum, v) => sum + v.avg, 0) / values.length;
  return values.reduce((sum, v) => sum + v.avg * v.samples, 0) / samples;
}

/**
 * Ряды для графика показателя metric. Сырые показания — один ряд;
 * агрегаты — среднее, максимум и число показаний в интервале (полнота:
 * час с одним показанием не должен выглядеть как час со ста двадцатью).
 * Индекс при нескольких версиях методики — отдельные ряды на версию, и
 * линия обрывается на границе. Точки с одинаковым временем (агрегаты на
 * границе версий) сводятся в одно значение X: для прочих показателей —
 * среднее, взвешенное по samples, и наибольший максимум.
 */
export function buildChart(history: TelemetryHistory, metric: Metric): ChartData {
  // Время разбирается один раз на точку, а не в каждом сравнении
  // сортировки: на 20 000 точках это сотни тысяч лишних Date.parse.
  const timed = history.points.map((p): [number, Point] => [Math.floor(Date.parse(p.timestamp) / 1000), p]);
  timed.sort((a, b) => a[0] - b[0]);
  const versions = [...new Set(timed.map(([, p]) => p.aqiFormulaVersion))].sort((a, b) => a - b);
  const byVersion = metric === 'aqi' && versions.length > 1;

  const xs: number[] = [];
  const groups: Point[][] = [];
  const boundaries: VersionBoundary[] = [];
  let prevVersion: number | undefined;
  for (const [x, p] of timed) {
    if (xs.at(-1) === x) groups.at(-1)?.push(p);
    else {
      xs.push(x);
      groups.push([p]);
    }
    if (prevVersion !== undefined && p.aqiFormulaVersion !== prevVersion) {
      boundaries.push({ x, from: prevVersion, to: p.aqiFormulaVersion });
    }
    prevVersion = p.aqiFormulaVersion;
  }

  const label = METRICS[metric].label;
  const series: ChartSeries[] = [];
  // Ряды по версиям (индекс при смене методики) или один общий ряд (version undefined).
  const slices: (number | undefined)[] = byVersion ? versions : [undefined];

  if (history.resolution === 'raw') {
    // Схема точки выбирается по resolution ответа (описание points в контракте).
    const raw = groups as RawPoint[][];
    for (const version of slices) {
      series.push({
        label: version === undefined ? label : `${label}, методика ${version}`,
        kind: 'raw',
        version,
        values: raw.map((g) => g.find((p) => version === undefined || p.aqiFormulaVersion === version)?.[metric] ?? null),
      });
    }
  } else {
    const agg = groups as AggregatePoint[][];
    for (const version of slices) {
      const inSlice = (g: AggregatePoint[]) => g.filter((p) => version === undefined || p.aqiFormulaVersion === version);
      const suffix = version === undefined ? '' : `, методика ${version}`;
      series.push({
        label: `${label}${suffix}, среднее`,
        kind: 'avg',
        version,
        values: agg.map((g) => {
          const values = inSlice(g).flatMap((p) => {
            const v = p[metric];
            return v === undefined ? [] : [{ avg: v.avg, samples: p.samples }];
          });
          return values.length === 0 ? null : combinedAvg(values);
        }),
      });
      series.push({
        label: `${label}${suffix}, максимум`,
        kind: 'max',
        version,
        values: agg.map((g) => {
          const values = inSlice(g).flatMap((p) => (p[metric] === undefined ? [] : [p[metric].max]));
          return values.length === 0 ? null : Math.max(...values);
        }),
      });
    }
    series.push({
      label: 'Показаний в интервале',
      kind: 'samples',
      values: agg.map((g) => g.reduce((sum, p) => sum + p.samples, 0)),
    });
  }

  return { resolution: history.resolution, xs, series, boundaries };
}
