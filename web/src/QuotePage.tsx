import { useEffect, useState } from 'preact/hooks';
import { quote, QuoteError, type Quote, type QuoteRequest } from './api';
import { AddressField, type PickedAddress } from './AddressField';
import { Cta, PriceCard, type QuoteStatus } from './PriceCard';
import { formatMoney } from './money';
import { HomeSizeHelper } from './HomeSizeHelper';
import { Landing } from './Landing';
import { RouteMap, type QuotedSpots } from './RouteMap';

const QUOTE_DEBOUNCE_MS = 300;
const MAX_PACKS = 10;

type Plan = QuoteRequest['plan'];
type AddOnKey = keyof QuoteRequest['addOns'];

const ADD_ONS: {
  key: AddOnKey;
  label: string;
  price: string;
  noun: string;
}[] = [
  {
    key: 'bigTotes',
    label: 'Big totes',
    price: '+5 for $20',
    noun: '5 big totes',
  },
  {
    key: 'smallTotes',
    label: 'Small totes (books)',
    price: '+5 for $15',
    noun: '5 small totes',
  },
  { key: 'dollies', label: 'Dolly', price: '+1 for $10', noun: 'a dolly' },
];

function Stepper(props: {
  label: string;
  price: string;
  noun: string;
  count: number;
  onChange: (n: number) => void;
}) {
  const { count, noun, onChange } = props;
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
          disabled={count >= MAX_PACKS}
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
  const [spots, setSpots] = useState<QuotedSpots | null>(null);
  const [status, setStatus] = useState<QuoteStatus>('idle');
  const [errorCode, setErrorCode] = useState<string | null>(null);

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
          setErrorCode(err instanceof QuoteError ? err.code : null);
          setStatus('error');
        },
      );
    }, QUOTE_DEBOUNCE_MS);
    return () => {
      clearTimeout(timer);
      ctrl.abort();
    };
  }, [dropoff, pickup, selfReturn, plan, bigTotes, smallTotes, dollies]);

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
            Skip the cardboard. 20 big totes, 5 small, and a dolly for $139. See
            your total in 30 seconds.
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
            <RouteMap quote={result} spots={spots} />
            <HomeSizeHelper onChoose={setAddOns} />
            <PriceCard quote={result} status={status} errorCode={errorCode} />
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
                {(
                  [
                    ['1w', '1 week (included)'],
                    ['2w', '2 weeks (+$40)'],
                  ] as const
                ).map(([code, text]) => (
                  <button
                    key={code}
                    type="button"
                    role="radio"
                    aria-checked={plan === code}
                    class={plan === code ? 'on' : ''}
                    onClick={() => setPlan(code)}
                  >
                    {text}
                  </button>
                ))}
              </div>
            </div>

            <div class="group">
              <span class="group-label">Need more?</span>
              <div class="addons">
                {ADD_ONS.map((a) => (
                  <Stepper
                    key={a.key}
                    label={a.label}
                    price={a.price}
                    noun={a.noun}
                    count={addOns[a.key]}
                    onChange={(n) =>
                      setAddOns((cur) => ({
                        ...cur,
                        [a.key]: Math.max(0, Math.min(MAX_PACKS, n)),
                      }))
                    }
                  />
                ))}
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
                <span class="switch-sub">Save $20. No pickup trip.</span>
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
      <Landing />
      {result && (
        <div class="sticky-bar">
          <div class="bar-total">
            <span>Total</span>
            <strong>{formatMoney(result.totalCents)}</strong>
          </div>
          <Cta />
        </div>
      )}
    </>
  );
}
