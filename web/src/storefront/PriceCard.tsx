import { useLayoutEffect, useRef, useState } from 'preact/hooks';
import type { Pricing, Quote } from '../api';
import { formatMoney } from '../shared/money';
import { prefersReducedMotion } from '../shared/motion';
import { dollars } from './pricing';
import { balanceTiming, quoteIsSelfPickup } from '../shared/wording';

export type QuoteStatus = 'idle' | 'loading' | 'ready' | 'error';

const ROUTE_ERROR =
  "We couldn't price that route right now. Try again in a moment.";
const OTHER_ERROR =
  "We couldn't price that. Check your addresses and options, then try again.";

const NO_ROUTE_ERROR =
  "We couldn't find a driving route to that address. Check the address or try a nearby one.";

const OUT_OF_AREA_ERROR = 'That address is outside our delivery area.';

const INVALID_LOCATION_ERROR =
  'Check your addresses and pick each one from the list.';

const SELF_PICKUP_UNAVAILABLE_ERROR =
  "Self-pickup isn't available right now. Turn it off or enter a delivery address.";

const RATE_LIMITED_ERROR =
  'Too many quote requests right now. Wait a moment and try again.';

// A null or '' code (network failure, non-JSON body) or a 5xx is an outage, so the advice is to retry.
export function quoteErrorMessage(code: string | null, status = 0): string {
  if (code === 'no_route') return NO_ROUTE_ERROR;
  if (code === 'out_of_area') return OUT_OF_AREA_ERROR;
  if (code === 'invalid_location') return INVALID_LOCATION_ERROR;
  if (code === 'self_pickup_unavailable') return SELF_PICKUP_UNAVAILABLE_ERROR;
  if (status === 429 || code === 'too_many_requests') return RATE_LIMITED_ERROR;
  return code === null ||
    code === '' ||
    code === 'route_unavailable' ||
    status >= 500
    ? ROUTE_ERROR
    : OTHER_ERROR;
}

export function isRetryableQuoteError(code: string | null): boolean {
  return (
    code !== 'out_of_area' &&
    code !== 'no_route' &&
    code !== 'invalid_location' &&
    code !== 'self_pickup_unavailable'
  );
}

// The quote-stage action. It is enabled only for a settled price for the current inputs.
export function Cta(props: {
  addressAction?: string;
  equipment?: string;
  needsReview: boolean;
  // Both stops are self-service, so nothing is delivered.
  bothSelf?: boolean;
  // A party rental: the next step is the party date.
  party?: boolean;
  onClick: () => void;
  disabled?: boolean;
  // The id of the text that says why the button is disabled.
  describedBy?: string;
}) {
  return (
    <button
      type="button"
      class="cta"
      disabled={props.disabled}
      aria-describedby={props.disabled ? props.describedBy : undefined}
      onClick={props.onClick}
    >
      {props.addressAction ??
        (props.needsReview
          ? "Pick dates (we'll confirm)"
          : props.party
            ? props.equipment
              ? 'Check dates for ' + props.equipment
              : 'Pick your party date'
            : props.bothSelf
              ? 'Pick your dates'
              : 'Pick delivery dates')}
    </button>
  );
}

// The headline of the revealed state: the big total and what is charged when.
export function PriceHeadline({
  quote,
  reviewMiles,
  lastPrice = false,
}: {
  quote: Quote;
  reviewMiles: number;
  lastPrice?: boolean;
}) {
  const total = quote.totalCents;
  const previousTotal = useRef(total);
  const [settle, setSettle] = useState<{ from: number; to: number } | null>(
    null,
  );
  useLayoutEffect(() => {
    const from = previousTotal.current;
    previousTotal.current = total;
    if (from !== total) {
      setSettle(prefersReducedMotion() ? null : { from, to: total });
    }
  }, [total]);
  const active = settle?.to === total ? settle : null;

  return (
    <div class="price-hero">
      <p class="price-label">
        {lastPrice ? 'Last quoted total' : 'Your total, all in'}
      </p>
      <div class="price-total">
        {active && (
          <span key={active.to} class="price-total-outgoing" aria-hidden="true">
            {formatMoney(active.from)}
          </span>
        )}
        <p aria-live="polite" aria-atomic="true">
          <span
            key={total}
            class={active ? 'price-total-incoming' : undefined}
            onAnimationEnd={() =>
              setSettle((current) => (current === active ? null : current))
            }
          >
            {formatMoney(total)}
          </span>
        </p>
      </div>
      {quote.needsReview ? (
        <p class="review">
          Over {reviewMiles} road miles. We&apos;ll confirm within a day.
          Nothing is charged until we confirm.
        </p>
      ) : (
        <div class="price-payment">
          <p class="price-deposit due">
            <strong>{dollars(quote.depositCents)} deposit today</strong>
          </p>
          <p class="due">
            <strong>{dollars(quote.dueLaterCents)}</strong> normally charged{' '}
            {balanceTiming(quoteIsSelfPickup(quote.lines))}
          </p>
        </div>
      )}
    </div>
  );
}

function quoteLines(quote: Quote, pricing: Pricing): Quote['lines'] {
  const partyDelivery = quote.lines.some(
    (line) => line.code === 'party_delivery',
  );
  const distanceLines = partyDelivery
    ? quote.lines.filter(
        (line) =>
          line.code === 'dropoff_distance' || line.code === 'pickup_distance',
      )
    : [];
  const distanceCents = distanceLines.reduce(
    (sum, line) => sum + line.amountCents,
    0,
  );
  return distanceLines.length > 0
    ? [
        ...quote.lines.filter((line) => !distanceLines.includes(line)),
        {
          code: 'party_distance',
          label: 'Distance fee',
          amountCents: distanceCents,
          why: `For road miles beyond ${pricing.freeRoadMiles} on each trip.`,
        },
      ]
    : quote.lines;
}

// The itemised lines under the headline. The total and the due-later line are above, so they are not repeated.
export function PriceLines({
  quote,
  pricing,
}: {
  quote: Quote;
  pricing: Pricing;
}) {
  const visibleLines = quoteLines(quote, pricing);
  const previousQuote = useRef(quote);
  const [changed, setChanged] = useState<ReadonlySet<string>>(() => new Set());
  useLayoutEffect(() => {
    const previous = previousQuote.current;
    if (previous === quote) return;
    previousQuote.current = quote;
    const previousAmounts = new Map(
      quoteLines(previous, pricing).map((line) => [
        line.code,
        line.amountCents,
      ]),
    );
    setChanged(
      new Set(
        visibleLines
          .filter((line) => previousAmounts.get(line.code) !== line.amountCents)
          .map((line) => line.code),
      ),
    );
  }, [quote]);

  return (
    <div class="price-card">
      {visibleLines.map((l) => (
        <div
          class={changed.has(l.code) ? 'line line-changed' : 'line'}
          key={`${l.code}:${l.amountCents}`}
        >
          <span class="line-text">
            <span class="line-label">{l.label}</span>
            <span class="line-why">
              {l.code === 'party_delivery' ? 'Flat fee for both trips' : l.why}
            </span>
          </span>
          <span class="line-amount">{formatMoney(l.amountCents)}</span>
        </div>
      ))}
      <div class="tax">
        <span>Tax</span>
        <span>{formatMoney(quote.taxCents)}</span>
      </div>
    </div>
  );
}

export function PriceError(props: {
  errorCode: string | null;
  errorStatus: number;
  onRetry?: () => void;
}) {
  const showRetry =
    Boolean(props.onRetry) && isRetryableQuoteError(props.errorCode);
  return (
    <div class="error-stack">
      <p class="error-box" role="alert">
        {quoteErrorMessage(props.errorCode, props.errorStatus)}
      </p>
      {showRetry && (
        <button type="button" class="dp-secondary" onClick={props.onRetry}>
          Try again
        </button>
      )}
    </div>
  );
}
