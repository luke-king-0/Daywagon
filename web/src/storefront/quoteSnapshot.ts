import { PARTY_SKUS } from '../shared/items';
import type { PartyItems, Pricing, Quote, QuoteRequest } from '../api';
import type { PickedAddress } from './AddressField';
import type { QuotedSpots } from './RouteMap';
import { FALLBACK_PRICING } from './pricing';

const QUOTE_STORAGE_KEY = 'rb.quote.v1';
// A saved quote is dropped after this long, so a stale price or address never comes back from an old tab.
const QUOTE_SNAPSHOT_TTL_MS = 30 * 60 * 1000;

interface SavedQuote {
  dropoff: PickedAddress | null;
  pickup: PickedAddress | null;
  selfReturn: boolean;
  selfPickupOn: boolean;
  plan: Exclude<QuoteRequest['plan'], 'party-weekend'>;
  addOns: QuoteRequest['addOns'];
  // Party rentals only: the items and the one pick-up-and-return choice. Absent for moving totes.
  party?: { items: PartyItems; self: boolean };
  result: Quote;
  spots: QuotedSpots | null;
  pricing: Pricing;
  // When it was saved (ms since the epoch).
  savedAt: number;
}

// True while a snapshot taken at savedAt is still young enough to restore.
function snapshotFresh(savedAt: number): boolean {
  const now = Date.now();
  return now - savedAt <= QUOTE_SNAPSHOT_TTL_MS && savedAt <= now + 60_000;
}

export function readSavedQuote(): SavedQuote | null {
  try {
    const raw = window.sessionStorage?.getItem(QUOTE_STORAGE_KEY);
    if (!raw) return null;
    const parsed = JSON.parse(raw) as Partial<SavedQuote>;
    if (
      !parsed ||
      typeof parsed.savedAt !== 'number' ||
      !snapshotFresh(parsed.savedAt) ||
      !parsed.result ||
      typeof parsed.result.totalCents !== 'number' ||
      !Array.isArray(parsed.result.lines) ||
      (parsed.plan !== '4d' && parsed.plan !== '1w' && parsed.plan !== '2w') ||
      !parsed.addOns
    ) {
      // An expired or unusable snapshot is deleted, not just ignored.
      window.sessionStorage?.removeItem(QUOTE_STORAGE_KEY);
      return null;
    }
    return {
      dropoff: parsed.dropoff ?? null,
      pickup: parsed.pickup ?? null,
      selfReturn: Boolean(parsed.selfReturn),
      selfPickupOn: Boolean(parsed.selfPickupOn),
      plan: parsed.plan,
      party:
        parsed.party && parsed.party.items
          ? {
              items: Object.fromEntries(
                PARTY_SKUS.map((key) => [
                  key,
                  Number(parsed.party?.items[key]) || 0,
                ]),
              ),
              self: Boolean(parsed.party.self),
            }
          : undefined,
      addOns: {
        bigTotes: Number(parsed.addOns.bigTotes) || 0,
        smallTotes: Number(parsed.addOns.smallTotes) || 0,
        dollies: Number(parsed.addOns.dollies) || 0,
      },
      result: parsed.result,
      spots: parsed.spots ?? null,
      pricing: parsed.pricing ?? FALLBACK_PRICING,
      savedAt: parsed.savedAt,
    };
  } catch {
    return null;
  }
}

// Saves the snapshot with the time its quote last landed (quotedAt), never the time of this write: a restored quote
// keeps its original age, so reopening the page can't keep a price alive for ever. An expired quote is deleted.
export function writeSavedQuote(
  saved: Omit<SavedQuote, 'savedAt'> | null,
  quotedAt = 0,
): void {
  try {
    if (!saved || !snapshotFresh(quotedAt))
      window.sessionStorage?.removeItem(QUOTE_STORAGE_KEY);
    else
      window.sessionStorage?.setItem(
        QUOTE_STORAGE_KEY,
        JSON.stringify({ ...saved, savedAt: quotedAt }),
      );
  } catch {
    // private mode or quota errors must not break quoting
  }
}
