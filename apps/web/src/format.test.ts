import { describe, expect, it } from 'vitest';
import { formatDateTime, formatNumber, formatTime } from './format.ts';

describe('formatNumber', () => {
  it.each<[number, number, string]>([
    // float32 сервера: хвост двоичного представления не показывается.
    [22.399999618530273, 1, '22,4'],
    [980.4, 0, '980'],
    [12345.6, 0, '12 346'],
    [45.5, 0, '46'],
    [-3.25, 1, '-3,3'],
  ])('%s (%s знак.) → %s', (value, digits, text) => {
    // Разделитель разрядов русской локали — неразрывный пробел.
    expect(formatNumber(value, digits).replace(/\s/g, ' ')).toBe(text);
  });
});

describe('formatDateTime', () => {
  it('показывает дату и время в поясе браузера (в тестах — UTC)', () => {
    expect(formatDateTime('2026-10-04T11:03:15Z')).toBe('04.10.2026, 11:03:15');
    expect(formatTime(Date.UTC(2026, 9, 4, 23, 59, 1))).toBe('23:59:01');
  });
});
