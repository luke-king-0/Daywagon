import type { Pricing } from './api';
import { formatMoney } from './money';

// Update with the rental terms page and the API's DefaultConfig when the terms change.
export const TERMS_VERSION = '2026-11-29.draft';

// Shown while /api/pricing loads or if it fails. Keep in step with the API's DefaultConfig.
export const FALLBACK_PRICING: Pricing = {
  freeRoadMiles: 12,
  perMileCents: 200,
  reviewRoadMiles: 30,
  baseCents: 13900,
  selfReturnDiscountCents: 2000,
  selfPickupDiscountCents: 1000,
  selfPickupAvailable: false,
  depositCents: 2500,
  plans: [
    { code: '4d', name: '4-day rental', extraCents: -3000, days: 4 },
    { code: '1w', name: '1-week rental', extraCents: 0, days: 7 },
    { code: '2w', name: '2-week rental', extraCents: 4000, days: 14 },
  ],
  addOns: [
    { key: 'bigTotes', qty: 5, priceCents: 2000, max: 10 },
    { key: 'smallTotes', qty: 5, priceCents: 1500, max: 10 },
    { key: 'dollies', qty: 1, priceCents: 1000, max: 10 },
  ],
  version: '',
  termsVersion: TERMS_VERSION,
};

// "$20" for whole dollars, otherwise "$12.50".
export function dollars(cents: number): string {
  return formatMoney(cents).replace('.00', '');
}

export function planWeeks(code: string): number {
  return parseInt(code, 10) || 1;
}

export function planDays(code: string): number {
  if (code.endsWith('d')) return parseInt(code, 10) || 4;
  return planWeeks(code) * 7;
}

export function weeksText(code: string): string {
  const n = planWeeks(code);
  return `${n} ${n === 1 ? 'week' : 'weeks'}`;
}

export function planDurationText(code: string): string {
  if (code.endsWith('d')) {
    const n = parseInt(code, 10) || 4;
    return `${n} ${n === 1 ? 'day' : 'days'}`;
  }
  return weeksText(code);
}

export function planDisplayName(code: string): string {
  if (code === '4d') return '4-day rental';
  if (code === '1w') return '1-week rental';
  if (code === '2w') return '2-week rental';
  return planDurationText(code);
}

export function planLabel(p: { code: string; extraCents: number }): string {
  const dur = planDurationText(p.code);
  if (!p.extraCents) return `${dur} (included)`;
  if (p.extraCents < 0) return `${dur} (−${dollars(-p.extraCents)})`;
  return `${dur} (+${dollars(p.extraCents)})`;
}
