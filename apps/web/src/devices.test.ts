import { describe, expect, it } from 'vitest';
import { parseClaimCode } from './devices.ts';

describe('parseClaimCode', () => {
  it.each<[string, string]>([
    ['ABCDE-FGHJK', 'ABCDEFGHJK'],
    // Регистр, пробелы и дефисы не важны: код переписывают с наклейки.
    ['abcde fghjk', 'ABCDEFGHJK'],
    ['  0123-4567-89  ', '0123456789'],
    // Правило Crockford: O читается как 0, I и L — как 1.
    ['O1234-5678I', '0123456781'],
    ['lLiI0-oOoOo', '1111000000'],
  ])('%j → %s', (input, code) => {
    expect(parseClaimCode(input)).toBe(code);
  });

  it.each([
    ['', 'пусто'],
    ['ABCDE-FGHJ', '9 символов'],
    ['ABCDE-FGHJKM', '11 символов'],
    ['ABCDE-FGHJU', 'U нет в алфавите'],
    ['ABCDE_FGHJK', 'подчёркивание'],
    ['АВСDE-FGHJK', 'кириллица, похожая на латиницу'],
  ])('%j — не код (%s)', (input) => {
    expect(parseClaimCode(input)).toBeUndefined();
  });
});
