// One source for the words that differ between a doorstep booking (we deliver) and a self-pickup one (the customer
// collects the kit). A self-pickup booking never says "delivery".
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

// The status after the kit has gone out: "Delivered" or, for self-pickup, "Picked up".
export const handedOverWord = (selfPickup?: boolean) =>
  selfPickup ? 'Picked up' : 'Delivered';

export const balanceChargeText = (cents: number, selfPickup?: boolean) =>
  `We normally charge ${formatMoney(cents)} ${balanceTiming(selfPickup)}`;
