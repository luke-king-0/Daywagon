import { PARTY_SKUS } from './items';
// One source for the words that differ between a doorstep booking (we deliver) and a self-pickup one (the customer
// collects the kit). A self-pickup booking never says "delivery".
import type { QuoteLine } from '../api';
import { formatMoney } from './money';

export const stopName = (selfPickup?: boolean) =>
  selfPickup ? 'pick-up' : 'delivery';

// The first stop's row name.
export const firstStopLabel = (selfPickup?: boolean) =>
  selfPickup ? 'Pick-up' : 'Delivery';

// Balance timing runs from the actual handoff, not the reserved date.
export const balanceTiming = (selfPickup?: boolean) =>
  selfPickup
    ? 'within one business day after you pick up your equipment'
    : 'within one business day after we deliver';

const PARTY_LINE_CODES = new Set(PARTY_SKUS);

// Whether a quote's lines are for a self-pickup trip: moving quotes include a self_pickup credit line, while party
// self-pickup quotes include party SKU lines without a party_delivery line.
export const quoteIsSelfPickup = (lines: QuoteLine[]) =>
  lines.some((l) => l.code === 'self_pickup') ||
  (lines.some((l) => PARTY_LINE_CODES.has(l.code)) &&
    !lines.some((l) => l.code === 'party_delivery'));

// The status after the kit has gone out: "Delivered" or, for self-pickup, "Picked up".
export const handedOverWord = (selfPickup?: boolean) =>
  selfPickup ? 'Picked up' : 'Delivered';

export const balanceChargeText = (cents: number, selfPickup?: boolean) =>
  `We normally charge ${formatMoney(cents)} ${balanceTiming(selfPickup)}`;
