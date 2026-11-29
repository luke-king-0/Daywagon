import type { Pricing, Quote, QuoteTrip } from './api';
import { formatMoney } from './money';
import { dollars } from './pricing';

export type QuoteStatus = 'idle' | 'loading' | 'ready' | 'error';

const ROUTE_ERROR =
  "We couldn't price that route right now. Try again in a moment.";
const OTHER_ERROR =
  "We couldn't price that. Check your addresses and options, then try again.";

const NO_ROUTE_ERROR =
  "We couldn't find a driving route to that address. Check the address or try a nearby one.";

const OUT_OF_AREA_ERROR = 'That address is outside our delivery area.';

// A null or '' code (network failure, non-JSON body) or a 5xx is an outage, so the advice is to retry.
export function quoteErrorMessage(code: string | null, status = 0): string {
  if (code === 'no_route') return NO_ROUTE_ERROR;
  if (code === 'out_of_area') return OUT_OF_AREA_ERROR;
  return code === null ||
    code === '' ||
    code === 'route_unavailable' ||
    status >= 500
    ? ROUTE_ERROR
    : OTHER_ERROR;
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
  return (
    <div class="trips">
      <ul>
        {dropoff && (
          <li>
            <span class="pin pin--drop" />
            <span class="trip-text">
              <strong>Amelia → Drop-off</strong>
              <span>{tripDetail(dropoff)}</span>
            </span>
          </li>
        )}
        {pickup && (
          <li>
            <span class="pin pin--pickup" />
            <span class="trip-text">
              <strong>Amelia → Pickup</strong>
              <span>{tripDetail(pickup)}</span>
            </span>
          </li>
        )}
        {!pickup && selfReturn && (
          <li>
            <span class="pin pin--muted" />
            <span class="trip-text">
              <strong>Pickup</strong>
              <span>You return it · {formatMoney(selfReturn.amountCents)}</span>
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

// Shown only once a quote exists, so it is always enabled.
export function Cta(props: { needsReview: boolean; onClick: () => void }) {
  return (
    <button type="button" class="cta" onClick={props.onClick}>
      {props.needsReview ? "Pick dates (we'll confirm)" : 'Pick delivery dates'}
    </button>
  );
}

interface Props {
  quote: Quote | null;
  status: QuoteStatus;
  errorCode: string | null;
  errorStatus: number;
  pricing: Pricing;
  onPickDates: () => void;
}

export function PriceCard({
  quote,
  status,
  errorCode,
  errorStatus,
  pricing,
  onPickDates,
}: Props) {
  return (
    <section class="price-card" id="price" aria-label="Your price">
      {status === 'error' && (
        <p class="error-box" role="alert">
          {quoteErrorMessage(errorCode, errorStatus)}
        </p>
      )}
      {!quote && status === 'idle' && (
        <p class="empty">Enter your addresses to see your total</p>
      )}
      {!quote && status === 'loading' && (
        <p class="empty" role="status">
          Pricing your route…
        </p>
      )}
      {quote && (
        <div class={status === 'loading' ? 'quote busy' : 'quote'}>
          <TripStrip quote={quote} pricing={pricing} />
          <div class="rule" />
          {quote.lines.map((l) => (
            <div class="line" key={l.code}>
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
          <div class="rule" />
          <div class="total">
            <span>Total</span>
            <span class="total-amount" aria-live="polite">
              {formatMoney(quote.totalCents)}
            </span>
          </div>
          {quote.needsReview && (
            <p class="review">
              Over {pricing.reviewRoadMiles} road miles: we&apos;ll confirm
              within a day. Your card is saved, not charged, until we do.
            </p>
          )}
          <Cta needsReview={quote.needsReview} onClick={onPickDates} />
          <p class="due">
            {quote.needsReview
              ? 'Nothing is charged until we confirm.'
              : `${formatMoney(quote.depositCents)} today · ${formatMoney(quote.dueLaterCents)} charged on drop-off day`}
          </p>
        </div>
      )}
    </section>
  );
}
