import { describe, expect, it } from 'vitest';
import {
  addDays,
  formatClock,
  formatCountdown,
  chipParts,
  formatDay,
  formatLongDay,
  todayInNewYork,
  weekStart,
} from './dates';

declare const process: { env: Record<string, string | undefined> };

describe('dates', () => {
  it('formats a plain date as the same calendar day in any browser zone', () => {
    const saved = process.env.TZ;
    try {
      for (const tz of [
        'UTC',
        'America/New_York',
        'Pacific/Kiritimati',
        'Pacific/Pago_Pago',
      ]) {
        process.env.TZ = tz;
        expect(formatDay('2026-12-05')).toBe('Sat Dec 5');
        expect(formatDay('2026-03-08')).toBe('Sun Mar 8');
        expect(formatDay('2026-11-01')).toBe('Sun Nov 1');
        expect(formatDay('2027-01-01')).toBe('Fri Jan 1');
      }
    } finally {
      if (saved === undefined) delete process.env.TZ;
      else process.env.TZ = saved;
    }
  });

  it('does day arithmetic on calendar dates across DST and month ends', () => {
    expect(addDays('2026-03-07', 2)).toBe('2026-03-09');
    expect(addDays('2026-11-01', -1)).toBe('2026-10-31');
    expect(addDays('2026-12-30', 3)).toBe('2027-01-02');
    expect(weekStart('2026-12-05')).toBe('2026-11-30');
    expect(weekStart('2026-12-06')).toBe('2026-11-30');
    expect(weekStart('2026-12-07')).toBe('2026-12-07');
  });

  it('formats clock times in New York', () => {
    expect(formatClock('2026-12-01T15:42:00Z')).toBe('10:42 AM');
    expect(formatClock('2026-07-01T15:42:00Z')).toBe('11:42 AM');
  });

  it('gives New York today near midnight UTC', () => {
    expect(todayInNewYork(new Date('2026-12-06T02:00:00Z'))).toBe('2026-12-05');
  });

  it('formats a countdown as mm:ss', () => {
    expect(formatCountdown(30 * 60_000)).toBe('30:00');
    expect(formatCountdown(65_400)).toBe('01:06');
    expect(formatCountdown(-5)).toBe('00:00');
  });
});

describe('day labels', () => {
  it('formats a single-digit day without padding', () => {
    expect(chipParts('2026-12-05')).toEqual({
      weekday: 'Sat',
      day: '5',
      month: 'Dec',
    });
    expect(formatLongDay('2026-12-05')).toBe('Saturday, December 5');
  });

  it('formats a month boundary', () => {
    expect(chipParts('2026-12-31')).toEqual({
      weekday: 'Thu',
      day: '31',
      month: 'Dec',
    });
    expect(chipParts('2027-01-01')).toEqual({
      weekday: 'Fri',
      day: '1',
      month: 'Jan',
    });
    expect(formatLongDay('2026-12-31')).toBe('Thursday, December 31');
    expect(formatLongDay('2027-01-01')).toBe('Friday, January 1');
  });
});
