import { describe, expect, it } from 'vitest';
import { AQI_CATEGORIES, AQI_MAX, aqiCategoryInfo, classifyAqi, type AqiCategory } from './aqi.ts';

describe('classifyAqi', () => {
  // Границы 06-data-contracts.md, раздел 5.3: нижняя граница диапазона
  // входит в него, верхняя — уже в следующий.
  it.each<[number, AqiCategory]>([
    [0, 'good'],
    [49, 'good'],
    [49.99, 'good'],
    [50, 'acceptable'],
    [99, 'acceptable'],
    [100, 'unhealthyForSensitive'],
    [149, 'unhealthyForSensitive'],
    [150, 'unhealthy'],
    [199, 'unhealthy'],
    [200, 'veryUnhealthy'],
    [299, 'veryUnhealthy'],
    [300, 'hazardous'],
    [500, 'hazardous'],
  ])('%s → %s', (aqi, category) => {
    expect(classifyAqi(aqi).category).toBe(category);
  });

  it('подписи — из таблицы CO₂ раздела 5.3', () => {
    expect(AQI_CATEGORIES.map((c) => c.label)).toEqual([
      'Хорошее',
      'Приемлемое',
      'Вредно для чувствительных групп',
      'Вредно',
      'Очень вредно',
      'Опасно',
    ]);
  });

  it.each([-1, 500.5, Number.NaN, Number.POSITIVE_INFINITY])('отвергает значение вне шкалы: %s', (aqi) => {
    expect(() => classifyAqi(aqi)).toThrow(RangeError);
  });
});

describe('AQI_CATEGORIES', () => {
  // Та же проверка непротиворечивости, что раздел 5.3 требует от
  // серверной таблицы: начинается с нуля, строго упорядочена, не
  // выходит за шкалу, каждый код встречается один раз.
  it('непротиворечива', () => {
    expect(AQI_CATEGORIES[0]?.min).toBe(0);
    for (let i = 1; i < AQI_CATEGORIES.length; i++) {
      expect(AQI_CATEGORIES[i]!.min).toBeGreaterThan(AQI_CATEGORIES[i - 1]!.min);
    }
    expect(AQI_CATEGORIES.at(-1)!.min).toBeLessThan(AQI_MAX);
    expect(new Set(AQI_CATEGORIES.map((c) => c.category)).size).toBe(AQI_CATEGORIES.length);
  });

  it('покрывает все значения aqiCategory контракта', () => {
    // Record<AqiCategory, true> не компилируется, если в контракт добавят
    // категорию, а здесь её не будет, — и наоборот.
    const all: Record<AqiCategory, true> = {
      good: true,
      acceptable: true,
      unhealthyForSensitive: true,
      unhealthy: true,
      veryUnhealthy: true,
      hazardous: true,
    };
    expect(AQI_CATEGORIES.map((c) => c.category).sort()).toEqual(Object.keys(all).sort());
  });
});

describe('aqiCategoryInfo', () => {
  it('возвращает подпись и цвет категории сервера', () => {
    expect(aqiCategoryInfo('hazardous')).toMatchObject({ label: 'Опасно', min: 300 });
  });
});
