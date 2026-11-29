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

export function weeksText(code: string): string {
  const n = planWeeks(code);
  return `${n} ${n === 1 ? 'week' : 'weeks'}`;
}

export function planLabel(p: { code: string; extraCents: number }): string {
  return `${weeksText(p.code)} (${p.extraCents ? `+${dollars(p.extraCents)}` : 'included'})`;
}
