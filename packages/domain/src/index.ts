// Доменная логика, общая для веб- и мобильного клиента (13a, раздел 9.1).
export { AQI_CATEGORIES, AQI_MAX, aqiCategoryInfo, classifyAqi, type AqiCategory, type AqiCategoryInfo } from './aqi.ts';
export {
  mergeDashboard,
  type DashboardRow,
  type Device,
  type DeviceStatus,
  type LatestReading,
} from './dashboard.ts';
export { METRICS, formatMetric, type Metric, type MetricInfo } from './metrics.ts';
