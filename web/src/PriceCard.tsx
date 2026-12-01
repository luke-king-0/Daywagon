import { useLayoutEffect, useRef, useState } from 'preact/hooks';
import type { Pricing, Quote, QuoteTrip } from './api';
import { formatMoney } from './money';
import { prefersReducedMotion } from './motion';
import { dollars } from './pricing';
import { balanceTiming, quoteIsSelfPickup } from './wording';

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

function tripDetail(t: QuoteTrip): string {
  const base = `${t.billedMiles} road mi · `;
  if (t.billableMiles === 0) return `${base}Free`;
  const free = t.billedMiles - t.billableMiles;
  const rate = formatMoney(t.feeCents / t.billableMiles).replace('.00', '');
  return `${base}first ${free} free + ${t.billableMiles} × ${rate} · +${formatMoney(t.feeCents)}`;
}

function TripStrip({ quote, pricing }: { quote: Quote; pricing: Pricing }) {
  const dropoff = quote.trips.find((t) => t.kind === 'dropoff');
  const pickup = quote.trips.find((t) => t.kind === 'pickup');
  const selfReturn = quote.lines.find((l) => l.code === 'self_return');
  const selfPickup = quote.lines.find((l) => l.code === 'self_pickup');
  return (
    <div class="trips">
      <ul class="route-rail">
        {dropoff && (
          <li class="route-stop" data-route-tone="drop">
            <span class="trip-text">
              <strong>Amelia → Delivery</strong>
              <span>{tripDetail(dropoff)}</span>
            </span>
          </li>
        )}
        {!dropoff && selfPickup && (
          <li class="route-stop">
            <span class="trip-text">
              <strong>Delivery</strong>
              <span>
                You pick it up at our spot ·{' '}
                {formatMoney(selfPickup.amountCents)}
              </span>
            </span>
          </li>
        )}
        {pickup && (
          <li class="route-stop" data-route-tone="pickup">
            <span class="trip-text">
              <strong>Amelia → Collection</strong>
              <span>{tripDetail(pickup)}</span>
            </span>
          </li>
        )}
        {!pickup && selfReturn && (
          <li class="route-stop">
            <span class="trip-text">
              <strong>Collection</strong>
              <span>
                You return it to our spot ·{' '}
                {formatMoney(selfReturn.amountCents)}
              </span>
            </span>
          </li>
        )}
      </ul>
      <p class="note">
        Driving miles from Amelia by the quickest road route. The first{' '}
        {pricing.freeRoadMiles} miles of each trip are free, then{' '}
        {dollars(pricing.perMileCents)} a mile.
      </p>
    </div>
  );
}

// The step 1 action in the sticky bar. Shown only once a quote exists, so it is always enabled.
export function Cta(props: {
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
      {props.needsReview
        ? "Pick dates (we'll confirm)"
        : props.party
          ? 'Pick your party date'
          : props.bothSelf
            ? 'Pick your dates'
            : 'Pick delivery dates'}
    </button>
  );
}

// The headline of the revealed state: the big total and what is charged when.
export function PriceHeadline({
  quote,
  reviewMiles,
}: {
  quote: Quote;
  reviewMiles: number;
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
      <p class="price-label">Your total, all in</p>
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
        <>
          <p class="review">
            Over {reviewMiles} road miles: we&apos;ll confirm within a day. Your
            card is saved, not charged, until we do.
          </p>
          <p class="due">Nothing is charged until we confirm.</p>
        </>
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

// The itemised lines under the headline. The total and the due-later line are above, so they are not repeated.
export function PriceLines({
  quote,
  pricing,
}: {
  quote: Quote;
  pricing: Pricing;
}) {
  const previousQuote = useRef(quote);
  const [changed, setChanged] = useState<ReadonlySet<string>>(() => new Set());
  useLayoutEffect(() => {
    const previous = previousQuote.current;
    if (previous === quote) return;
    previousQuote.current = quote;
    const previousAmounts = new Map(
      previous.lines.map((line) => [line.code, line.amountCents]),
    );
    setChanged(
      new Set(
        quote.lines
          .filter((line) => previousAmounts.get(line.code) !== line.amountCents)
          .map((line) => line.code),
      ),
    );
  }, [quote]);

  return (
    <div class="price-card">
      <TripStrip quote={quote} pricing={pricing} />
      <div class="rule" />
      {quote.lines.map((l) => (
        <div
          class={changed.has(l.code) ? 'line line-changed' : 'line'}
          key={`${l.code}:${l.amountCents}`}
        >
          <span class="line-text">
            <span class="line-label">{l.label}</span>
            <span class="line-why">{l.why}</span>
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

// Shown while the first quote loads, in place of the price.
export function PricingSkeleton() {
  return (
    <section class="price-skeleton" aria-busy="true">
      <p class="price-label" role="status">
        Pricing your route…
      </p>
      <span class="skel skel-total" aria-hidden="true" />
      <span class="skel skel-line" aria-hidden="true" />
      <span class="skel skel-map" aria-hidden="true" />
    </section>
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
