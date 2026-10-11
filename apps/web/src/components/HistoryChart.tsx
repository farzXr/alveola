// График истории показаний на uPlot (13a-technology-stack.md, раздел
// 9.2): canvas, а не SVG — десятки тысяч точек на серию без деградации.
// Компонент только создаёт и уничтожает экземпляр uPlot; ряды готовит
// buildChart (history.ts), настройки — chartOptions.ts.
import 'uplot/dist/uPlot.min.css';

import { useEffect, useRef } from 'react';
import uPlot from 'uplot';
import { CHART_HEIGHT, FALLBACK_WIDTH, alignedData, chartOptions } from '../chartOptions.ts';
import type { ChartData, Metric } from '../history.ts';

export function HistoryChart({ chart, metric }: { chart: ChartData; metric: Metric }) {
  const container = useRef<HTMLDivElement>(null);

  useEffect(() => {
    const el = container.current;
    if (el === null) return undefined;
    const width = () => el.clientWidth || FALLBACK_WIDTH;
    // График пересоздаётся при новых данных: смена периода, разрешения и
    // показателя меняет набор рядов, а не только значения.
    const plot = new uPlot(chartOptions(chart, metric, width()), alignedData(chart), el);
    const resize = new ResizeObserver(() => {
      plot.setSize({ width: width(), height: CHART_HEIGHT });
    });
    resize.observe(el);
    return () => {
      resize.disconnect();
      plot.destroy();
    };
  }, [chart, metric]);

  return <div ref={container} data-testid="history-chart" />;
}
