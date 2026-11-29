import type { Quote, QuoteTrip } from './api';
import { formatMoney } from './money';

export type QuoteStatus = 'idle' | 'loading' | 'ready' | 'error';

const ROUTE_ERROR =
  "We couldn't price that route right now. Try again in a moment.";
const OTHER_ERROR =
  "We couldn't price that. Check your addresses and options, then try again.";

export function quoteErrorMessage(code: string | null): string {
  return code === null || code === 'route_unavailable'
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

function TripStrip({ quote }: { quote: Quote }) {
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
        Driving miles from Amelia by the quickest road route. The first 12 miles
        of each trip are free, then $2 a mile.
      </p>
    </div>
  );
}

export function Cta() {
  return (
    <button type="button" class="cta" disabled>
      Pick delivery dates
    </button>
  );
}

interface Props {
  quote: Quote | null;
  status: QuoteStatus;
  errorCode: string | null;
}

export function PriceCard({ quote, status, errorCode }: Props) {
  return (
    <section class="price-card" id="price" aria-label="Your price">
      {status === 'error' && (
        <p class="error-box" role="alert">
          {quoteErrorMessage(errorCode)}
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
          <TripStrip quote={quote} />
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
              Over 30 road miles: we&apos;ll confirm within a day. Your card is
              saved, not charged, until we do.
            </p>
          )}
          <Cta />
          <p class="soon">Booking opens soon</p>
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
