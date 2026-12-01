// One source for the words that differ between a doorstep booking (we deliver) and a self-pickup one (the customer
// collects the kit). A self-pickup booking never says "delivery".
import type { QuoteLine } from './api';
import { formatMoney } from './money';

export const stopName = (selfPickup?: boolean) =>
  selfPickup ? 'pick-up' : 'delivery';

// The first stop's row name.
export const firstStopLabel = (selfPickup?: boolean) =>
  selfPickup ? 'Pick-up' : 'Delivery';

// "delivery day" or "pick-up day": when the balance is charged.
export const balanceDay = (selfPickup?: boolean) =>
  `${stopName(selfPickup)} day`;

const PARTY_LINE_CODES = new Set(['chairs', 'tables6', 'coolers']);

// Whether a quote's lines are for a self-pickup trip: moving quotes include a self_pickup credit line, while party
// self-pickup quotes include party SKU lines without a party_delivery line.
export const quoteIsSelfPickup = (lines: QuoteLine[]) =>
  lines.some((l) => l.code === 'self_pickup') ||
  (lines.some((l) => PARTY_LINE_CODES.has(l.code)) &&
    !lines.some((l) => l.code === 'party_delivery'));

// The status after the kit has gone out: "Delivered" or, for self-pickup, "Picked up".
export const handedOverWord = (selfPickup?: boolean) =>
  selfPickup ? 'Picked up' : 'Delivered';

// The line that says how the balance is collected, with the amount: "$91.36 is charged to your card on pick-up day".
export const balanceChargeText = (cents: number, selfPickup?: boolean) =>
  `${formatMoney(cents)} is charged to your card on ${balanceDay(selfPickup)}`;
