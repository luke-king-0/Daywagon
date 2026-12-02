import { describe, expect, it } from 'vitest';
import { formatMoney } from './money';

describe('formatMoney', () => {
  it('formats cents as dollars', () => {
    expect(formatMoney(0)).toBe('$0.00');
    expect(formatMoney(5)).toBe('$0.05');
    expect(formatMoney(1800)).toBe('$18.00');
    expect(formatMoney(13900)).toBe('$139.00');
    expect(formatMoney(123456789)).toBe('$1,234,567.89');
  });

  it('uses a minus sign for negatives', () => {
    expect(formatMoney(-2000)).toBe('−$20.00');
    expect(formatMoney(-5)).toBe('−$0.05');
  });
});
