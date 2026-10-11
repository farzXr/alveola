import { describe, expect, it } from 'vitest';
import { formatDateTime, formatDuration, formatNumber, formatTime, inputNumber, parseNumber } from './format.ts';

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

describe('formatDuration', () => {
  it.each<[number, string]>([
    // maxWindowSeconds ответа 400 истории: raw — 24 ч, hour — 90 суток.
    [86_400, '24 ч'],
    [7_776_000, '90 сут'],
    [172_800, '2 сут'],
    [5400, '90 мин'],
    [45, '45 с'],
  ])('%s с → %s', (seconds, text) => {
    expect(formatDuration(seconds)).toBe(text);
  });
});

describe('parseNumber', () => {
  it.each<[string, number | undefined]>([
    ['1000', 1000],
    ['22,5', 22.5],
    ['22.5', 22.5],
    [' 1\u00a0000 ', 1000],
    ['-3,25', -3.25],
    [',5', 0.5],
    ['', undefined],
    ['   ', undefined],
    ['12a', undefined],
    ['1,2,3', undefined],
    ['--1', undefined],
  ])('%j → %s', (text, value) => {
    expect(parseNumber(text)).toBe(value);
  });

  it('inputNumber — обратное преобразование с запятой', () => {
    expect(inputNumber(22.5)).toBe('22,5');
    expect(inputNumber(1000)).toBe('1000');
    expect(parseNumber(inputNumber(-0.75))).toBe(-0.75);
  });
});
