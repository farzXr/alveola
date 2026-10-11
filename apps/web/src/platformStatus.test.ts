import { describe, expect, it } from 'vitest';
import { formatAvailability } from './platformStatus.ts';

describe('formatAvailability', () => {
  it('доля — в проценты с тремя знаками: 43 и 4 минуты простоя за 30 суток различимы', () => {
    expect(formatAvailability(1)).toBe('100 %');
    expect(formatAvailability(1 - 43.2 / 43_200)).toBe('99,9 %');
    expect(formatAvailability(1 - 4 / 43_200)).toBe('99,991 %');
    expect(formatAvailability(0.99954)).toBe('99,954 %');
  });
});
