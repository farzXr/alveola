// Настройки uPlot для графика истории (R0.9.4): ряды buildChart →
// серии, оси и отметки смены методики. Отдельно от компонента
// HistoryChart, чтобы файл компонента экспортировал только компонент
// (правило react-refresh/only-export-components), а настройки
// проверялись тестом без отрисовки.
import uPlot from 'uplot';
import { formatDateTime, formatNumber } from './format.ts';
import { METRICS, type ChartData, type ChartSeries, type Metric } from './history.ts';

export const CHART_HEIGHT = 360;

/** Ширина до первого измерения: jsdom и скрытый контейнер дают 0. */
export const FALLBACK_WIDTH = 640;

// Цвета рядов: каждая версия методики индекса — свой цвет; среднее —
// сплошная линия, максимум — пунктир того же цвета (в легенде uPlot
// пунктирная рамка значка).
const VERSION_COLORS = ['#1c7ed6', '#e8590c', '#0ca678'];
const BOUNDARY_COLOR = '#c92a2a';

function versionColor(chart: ChartData, s: ChartSeries): string {
  if (s.version === undefined) return VERSION_COLORS[0] ?? '#1c7ed6';
  const versions = [...new Set(chart.series.flatMap((x) => (x.version === undefined ? [] : [x.version])))];
  return VERSION_COLORS[versions.indexOf(s.version) % VERSION_COLORS.length] ?? '#1c7ed6';
}

const dayFormat = new Intl.DateTimeFormat('ru-RU', { day: '2-digit', month: '2-digit' });
const hourFormat = new Intl.DateTimeFormat('ru-RU', { hour: '2-digit', minute: '2-digit' });

/**
 * Подписи оси времени по-русски и в 24-часовом формате (по умолчанию
 * uPlot пишет «10/4» и «2pm»): шаг делений от суток — дата; меньше —
 * время, а деление на полночь — дата, чтобы на многодневной оси было
 * видно, где какие сутки.
 */
function timeTicks(_u: uPlot, splits: number[], _axis: number, _space: number, increment: number): string[] {
  return splits.map((s) => {
    const at = new Date(s * 1000);
    if (increment >= 86_400) return dayFormat.format(at);
    const time = hourFormat.format(at);
    return time === '00:00' ? dayFormat.format(at) : time;
  });
}

function seriesOptions(chart: ChartData, s: ChartSeries, metric: Metric): uPlot.Series {
  const { unit, digits } = METRICS[metric];
  const value = (_u: uPlot, v: number | null) => (v === null ? '—' : `${formatNumber(v, digits)}${unit ? ` ${unit}` : ''}`);
  switch (s.kind) {
    case 'max':
      return { label: s.label, stroke: versionColor(chart, s), width: 1, dash: [4, 4], value, spanGaps: false };
    case 'samples':
      // Ряд только для подписи под графиком: линия не рисуется, своя шкала
      // не искажает шкалу показателя.
      return {
        label: s.label,
        scale: 'samples',
        stroke: '#868e96',
        paths: () => null,
        points: { show: false },
        value: (_u, v: number | null) => (v === null ? '—' : formatNumber(v, 0)),
      };
    default:
      return { label: s.label, stroke: versionColor(chart, s), width: 1.5, value, spanGaps: false };
  }
}

/**
 * Вертикальные отметки смены методики индекса (comparable = false):
 * рисуются поверх рядов после каждой перерисовки.
 */
function boundaryPlugin(chart: ChartData): uPlot.Plugin {
  return {
    hooks: {
      draw: (u) => {
        const { ctx } = u;
        const { top, height } = u.bbox;
        ctx.save();
        ctx.strokeStyle = BOUNDARY_COLOR;
        ctx.fillStyle = BOUNDARY_COLOR;
        ctx.lineWidth = uPlot.pxRatio;
        ctx.setLineDash([6 * uPlot.pxRatio, 4 * uPlot.pxRatio]);
        ctx.font = `${12 * uPlot.pxRatio}px sans-serif`;
        for (const b of chart.boundaries) {
          const x = Math.round(u.valToPos(b.x, 'x', true));
          ctx.beginPath();
          ctx.moveTo(x, top);
          ctx.lineTo(x, top + height);
          ctx.stroke();
          ctx.fillText(`методика ${b.to}`, x + 4 * uPlot.pxRatio, top + 14 * uPlot.pxRatio);
        }
        ctx.restore();
      },
    },
  };
}

export function chartOptions(chart: ChartData, metric: Metric, width: number): uPlot.Options {
  const { unit, digits } = METRICS[metric];
  return {
    width,
    height: CHART_HEIGHT,
    scales: { x: { time: true }, samples: { auto: true } },
    series: [
      { label: 'Время', value: (_u, ts: number | null) => (ts === null ? '—' : formatDateTime(ts * 1000)) },
      ...chart.series.map((s) => seriesOptions(chart, s, metric)),
    ],
    axes: [
      { values: timeTicks },
      {
        label: unit ? `${METRICS[metric].label}, ${unit}` : METRICS[metric].label,
        values: (_u, splits) => splits.map((v) => formatNumber(v, digits)),
        size: 60,
      },
    ],
    plugins: [boundaryPlugin(chart)],
  };
}

export function alignedData(chart: ChartData): uPlot.AlignedData {
  return [chart.xs, ...chart.series.map((s) => s.values)];
}
