import { useEffect, useRef, useState } from 'preact/hooks';
import {
  getPricing,
  quote,
  RequestError,
  track,
  type Pricing,
  type Quote,
  type QuoteRequest,
} from './api';
import { AddressField, type PickedAddress } from './AddressField';
import { DatePicker } from './DatePicker';
import { Cta, PriceCard, type QuoteStatus } from './PriceCard';
import { formatMoney } from './money';
import { dollars, FALLBACK_PRICING, planLabel } from './pricing';
import { HomeSizeHelper } from './HomeSizeHelper';
import { Landing } from './Landing';
import { RouteMap, type QuotedSpots } from './RouteMap';

const QUOTE_DEBOUNCE_MS = 300;

type Plan = QuoteRequest['plan'];
type AddOnKey = keyof QuoteRequest['addOns'];

const ADD_ONS: {
  key: AddOnKey;
  label: string;
  noun: (qty: number) => string;
}[] = [
  { key: 'bigTotes', label: 'Big totes', noun: (q) => `${q} big totes` },
  {
    key: 'smallTotes',
    label: 'Small totes (books)',
    noun: (q) => `${q} small totes`,
  },
  {
    key: 'dollies',
    label: 'Dolly',
    noun: (q) => (q === 1 ? 'a dolly' : `${q} dollies`),
  },
];

function Stepper(props: {
  label: string;
  price: string;
  noun: string;
  max: number;
  count: number;
  onChange: (n: number) => void;
}) {
  const { count, noun, max, onChange } = props;
  return (
    <div class="addon">
      <span class="addon-text">
        <span class="addon-label">{props.label}</span>
        <span class="addon-price">{props.price}</span>
      </span>
      <span class="stepper">
        <button
          type="button"
          aria-label={`Remove ${noun}`}
          disabled={count <= 0}
          onClick={() => onChange(count - 1)}
        >
          −
        </button>
        <span class="count" aria-live="polite">
          {count}
        </span>
        <button
          type="button"
          aria-label={`Add ${noun}`}
          disabled={count >= max}
          onClick={() => onChange(count + 1)}
        >
          +
        </button>
      </span>
    </div>
  );
}

function Logo() {
  return (
    <div class="brand">
      <span class="logo" aria-hidden="true">
        <svg viewBox="0 0 24 24" width="16" height="16">
          <path d="M3 8h18l-2 12H5L3 8z" />
          <path d="M2 8h20" />
          <path d="M9 12h6" />
        </svg>
      </span>
      <span class="brand-name">ReadyBorrow</span>
    </div>
  );
}

const pickupKey = (dropoff: PickedAddress, pickup: PickedAddress, plan: Plan) =>
  `${dropoff.lat},${dropoff.lng}|${pickup.lat},${pickup.lng}|${plan}`;

export function QuotePage() {
  const [dropoff, setDropoff] = useState<PickedAddress | null>(null);
  const [pickup, setPickup] = useState<PickedAddress | null>(null);
  const [selfReturn, setSelfReturn] = useState(false);
  const [plan, setPlan] = useState<Plan>('1w');
  const [addOns, setAddOns] = useState({
    bigTotes: 0,
    smallTotes: 0,
    dollies: 0,
  });
  const [result, setResult] = useState<Quote | null>(null);
  // The pickup trip's fee from the latest non-self-return quote, tagged with the inputs it was quoted for.
  const [pickupSaving, setPickupSaving] = useState<{
    key: string;
    feeCents: number;
    billableMiles: number;
  } | null>(null);
  const [spots, setSpots] = useState<QuotedSpots | null>(null);
  const [status, setStatus] = useState<QuoteStatus>('idle');
  const [errorCode, setErrorCode] = useState<string | null>(null);
  const [errorStatus, setErrorStatus] = useState(0);
  const [pricing, setPricing] = useState<Pricing>(FALLBACK_PRICING);
  const [datesOpen, setDatesOpen] = useState(false);
  const datesRef = useRef<HTMLDivElement>(null);

  // The literals in FALLBACK_PRICING stand in until this lands, and if it fails.
  useEffect(() => {
    let cancelled = false;
    getPricing().then(
      (p) => {
        if (!cancelled) setPricing(p);
      },
      () => {},
    );
    return () => {
      cancelled = true;
    };
  }, []);

  // Bring the picker into view when it opens (and when the button is pressed again), mainly for phones.
  const [scrollTick, setScrollTick] = useState(0);
  useEffect(() => {
    if (scrollTick === 0) return;
    const calm = window.matchMedia?.(
      '(prefers-reduced-motion: reduce)',
    ).matches;
    datesRef.current?.scrollIntoView?.({
      behavior: calm ? 'auto' : 'smooth',
      block: 'start',
    });
  }, [scrollTick]);
  const openDates = () => {
    track('dates_opened');
    setDatesOpen(true);
    setScrollTick((t) => t + 1);
  };

  const { bigTotes, smallTotes, dollies } = addOns;
  useEffect(() => {
    if (!dropoff || (!selfReturn && !pickup)) {
      setResult(null);
      setSpots(null);
      setStatus('idle');
      return;
    }
    const req: QuoteRequest = {
      dropoff: { lat: dropoff.lat, lng: dropoff.lng },
      selfReturn,
      plan,
      addOns: { bigTotes, smallTotes, dollies },
    };
    if (!selfReturn && pickup) {
      req.pickup = { lat: pickup.lat, lng: pickup.lng };
    }
    // Keep showing the previous quote (dimmed) while the new one loads.
    setStatus('loading');
    const ctrl = new AbortController();
    const timer = setTimeout(() => {
      quote(req, ctrl.signal).then(
        (q) => {
          // the signal check also covers a fetch that ignores abort, so only the latest response lands.
          if (ctrl.signal.aborted) return;
          setResult(q);
          if (!selfReturn && pickup) {
            const t = q.trips.find((x) => x.kind === 'pickup');
            setPickupSaving(
              t
                ? {
                    key: pickupKey(dropoff, pickup, plan),
                    feeCents: t.feeCents,
                    billableMiles: t.billableMiles,
                  }
                : null,
            );
          }
          track('quote_shown');
          setSpots({
            dropoff: { lat: dropoff.lat, lng: dropoff.lng },
            pickup: pickup ? { lat: pickup.lat, lng: pickup.lng } : null,
            selfReturn,
          });
          setErrorCode(null);
          setStatus('ready');
        },
        (err) => {
          if (ctrl.signal.aborted) return;
          setResult(null);
          setSpots(null);
          setErrorCode(err instanceof RequestError ? err.code : null);
          setErrorStatus(err instanceof RequestError ? err.status : 0);
          setStatus('error');
        },
      );
    }, QUOTE_DEBOUNCE_MS);
    return () => {
      clearTimeout(timer);
      ctrl.abort();
    };
  }, [dropoff, pickup, selfReturn, plan, bigTotes, smallTotes, dollies]);

  // Only trust the remembered fee while it matches the current pickup, drop-off and plan.
  const saving =
    pickup &&
    dropoff &&
    pickupSaving?.key === pickupKey(dropoff, pickup, plan) &&
    pickupSaving.feeCents > 0
      ? pickupSaving
      : null;

  const planDays =
    pricing.plans.find((p) => p.code === plan)?.days ??
    FALLBACK_PRICING.plans.find((p) => p.code === plan)?.days ??
    7;

  return (
    <>
      <header class="site-header">
        <div class="header-inner">
          <Logo />
          <nav class="header-nav" aria-label="Page sections">
            <a class="nav-extra" href="#how-it-works">
              How it works
            </a>
            <a class="nav-extra" href="#faq">
              FAQ
            </a>
            <a class="nav-quote" href="#quote">
              Get a quote
            </a>
          </nav>
        </div>
      </header>
      <main class={result ? 'page has-bar' : 'page'}>
        <section class="hero">
          <h1>Moving totes, delivered to your door in Amelia &amp; Batavia</h1>
          <p>
            Skip the cardboard. 20 big totes, 5 small, and a dolly for{' '}
            {dollars(pricing.baseCents)}. See your total in 30 seconds.
          </p>
        </section>

        <div class="layout" id="quote">
          <section class="addresses card-plain" aria-label="Addresses">
            <AddressField
              id="dropoff"
              label="Drop-off address (where you're moving from)"
              tone="drop"
              value={dropoff}
              onChange={setDropoff}
            />
            {/* Hidden, not unmounted, so a picked pickup survives toggling self-return. */}
            <div hidden={selfReturn}>
              <AddressField
                id="pickup"
                label="Pickup address (where you're moving to)"
                tone="pickup"
                value={pickup}
                onChange={setPickup}
              />
            </div>
          </section>

          <div class="side">
            <RouteMap
              quote={result}
              spots={spots}
              freeMiles={pricing.freeRoadMiles}
            />
            <HomeSizeHelper onChoose={setAddOns} />
            <PriceCard
              quote={result}
              status={status}
              errorCode={errorCode}
              errorStatus={errorStatus}
              pricing={pricing}
              onPickDates={openDates}
            />
            {result && datesOpen && (
              <div class="dates-wrap" ref={datesRef}>
                {/* A new key remounts the picker, which clears its selection and hold and refetches availability. */}
                <DatePicker
                  key={`${dropoff?.lat},${dropoff?.lng}|${selfReturn ? '' : `${pickup?.lat},${pickup?.lng}`}|${selfReturn}|${plan}|${bigTotes},${smallTotes},${dollies}`}
                  plan={plan}
                  planDays={planDays}
                  selfReturn={selfReturn}
                  addOns={addOns}
                  dropoffPlaceId={dropoff?.placeId ?? ''}
                  pickupPlaceId={pickup?.placeId}
                  quote={result}
                  depositCents={pricing.depositCents}
                  termsVersion={pricing.termsVersion}
                />
              </div>
            )}
          </div>

          <section class="options" aria-label="Options">
            <div class="group">
              <span class="group-label" id="plan-label">
                Rental length
              </span>
              <div
                class="segmented"
                role="radiogroup"
                aria-labelledby="plan-label"
              >
                {pricing.plans.map((p) => (
                  <button
                    key={p.code}
                    type="button"
                    role="radio"
                    aria-checked={plan === p.code}
                    class={plan === p.code ? 'on' : ''}
                    onClick={() => setPlan(p.code as Plan)}
                  >
                    {planLabel(p)}
                  </button>
                ))}
              </div>
            </div>

            <div class="group">
              <span class="group-label">Need more?</span>
              <div class="addons">
                {ADD_ONS.map((a) => {
                  const pack = pricing.addOns.find((o) => o.key === a.key);
                  if (!pack) return null;
                  return (
                    <Stepper
                      key={a.key}
                      label={a.label}
                      price={`+${pack.qty} for ${dollars(pack.priceCents)}`}
                      noun={a.noun(pack.qty)}
                      max={pack.max}
                      count={addOns[a.key]}
                      onChange={(n) =>
                        setAddOns((cur) => ({
                          ...cur,
                          [a.key]: Math.max(0, Math.min(pack.max, n)),
                        }))
                      }
                    />
                  );
                })}
              </div>
            </div>

            <button
              type="button"
              role="switch"
              aria-checked={selfReturn}
              class="switch-row"
              onClick={() => setSelfReturn(!selfReturn)}
            >
              <span class="switch-text">
                <span class="switch-label">I&apos;ll return it myself</span>
                <span class="switch-sub">
                  {saving
                    ? `Save ${dollars(pricing.selfReturnDiscountCents + saving.feeCents)}. No pickup trip, and no mileage for the ${Number(saving.billableMiles.toFixed(1))} mi past our free miles.`
                    : `Save ${dollars(pricing.selfReturnDiscountCents)}. No pickup trip.`}
                </span>
              </span>
              <span
                class={selfReturn ? 'track on' : 'track'}
                aria-hidden="true"
              >
                <span class="knob" />
              </span>
            </button>
          </section>
        </div>
      </main>
      <Landing pricing={pricing} />
      {result && (
        <div class="sticky-bar">
          <div class="bar-total">
            <span>Total</span>
            <strong>{formatMoney(result.totalCents)}</strong>
          </div>
          <Cta needsReview={result.needsReview} onClick={openDates} />
        </div>
      )}
    </>
  );
}
