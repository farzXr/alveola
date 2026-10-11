// Категории сводного индекса качества воздуха (AQI) для подписи и цвета
// в интерфейсе.
//
// Сам индекс считает сервер (06-data-contracts.md, раздел 5.2) и
// возвращает целым числом 0–500. Категорию для текущего показания сервер
// тоже возвращает (LatestReading.aqiCategory), но у точек истории и
// агрегатов её нет — там есть только число (RawPoint.aqi, средний и
// максимальный AQI агрегата), и график истории (R0.9.4) раскрашивает их
// по этой таблице. Поэтому граница категорий записана здесь один раз, а
// не в каждом экране.
//
// Источник — 06-data-contracts.md, раздел 5.3: категории заданы на общей
// шкале индекса диапазонами 0–50, 50–100, 100–150, 150–200, 200–300,
// 300–500. По правилу раздела 5.2 диапазоны полуоткрытые [low, high):
// значение 50 относится к «Приемлемому», а не к «Хорошему». Это
// согласовано с таблицей CO₂: показание ровно 800 ppm (начало диапазона
// «Приемлемое») даёт индекс ровно 50. Последний диапазон замкнут справа
// значением 500 — верхней границей шкалы.
import type { components } from '@alveola/api-client';

/** Код категории — в точности значения перечисления aqiCategory контракта. */
export type AqiCategory = NonNullable<components['schemas']['LatestReading']['aqiCategory']>;

export interface AqiCategoryInfo {
  readonly category: AqiCategory;
  /** Подпись категории (06-data-contracts.md, раздел 5.3). */
  readonly label: string;
  /** Нижняя граница индекса, включительно. */
  readonly min: number;
  /**
   * Цвет категории — палитра US EPA: методика индекса взята по аналогии
   * с EPA (раздел 5.5), и шкала цветов, знакомая по уличным индексам,
   * читается без легенды.
   */
  readonly color: string;
}

/** Верхняя граница шкалы индекса (раздел 5.2: clamp(…, 0, 500)). */
export const AQI_MAX = 500;

/** Категории в порядке возрастания индекса. */
export const AQI_CATEGORIES: readonly AqiCategoryInfo[] = [
  { category: 'good', label: 'Хорошее', min: 0, color: '#00e400' },
  { category: 'acceptable', label: 'Приемлемое', min: 50, color: '#ffff00' },
  { category: 'unhealthyForSensitive', label: 'Вредно для чувствительных групп', min: 100, color: '#ff7e00' },
  { category: 'unhealthy', label: 'Вредно', min: 150, color: '#ff0000' },
  { category: 'veryUnhealthy', label: 'Очень вредно', min: 200, color: '#8f3f97' },
  { category: 'hazardous', label: 'Опасно', min: 300, color: '#7e0023' },
];

/**
 * Категория по значению индекса. Принимает и дробное значение (средний
 * AQI агрегата). Значение вне [0, 500] или не число — нарушение контракта
 * (aqi: minimum 0, maximum 500) и даёт RangeError, а не молча ближайшую
 * категорию.
 */
export function classifyAqi(aqi: number): AqiCategoryInfo {
  if (!Number.isFinite(aqi) || aqi < 0 || aqi > AQI_MAX) {
    throw new RangeError(`AQI вне шкалы 0–${AQI_MAX}: ${aqi}`);
  }
  // Последняя категория, нижняя граница которой не больше значения.
  // Первая начинается с 0, поэтому при aqi ≥ 0 категория находится
  // всегда; проверка на undefined нужна только компилятору.
  const info = AQI_CATEGORIES.findLast((c) => aqi >= c.min);
  if (info === undefined) throw new RangeError(`AQI вне шкалы 0–${AQI_MAX}: ${aqi}`);
  return info;
}

/** Подпись и цвет для категории, которую вернул сервер (LatestReading.aqiCategory). */
export function aqiCategoryInfo(category: AqiCategory): AqiCategoryInfo {
  const info = AQI_CATEGORIES.find((c) => c.category === category);
  if (info === undefined) throw new Error(`неизвестная категория AQI: ${category}`);
  return info;
}
