import { flushSync } from 'preact/compat';
import { useEffect, useLayoutEffect, useRef, useState } from 'preact/hooks';
import {
  getPricing,
  quote,
  RequestError,
  track,
  type PartyItems,
  type Pricing,
  type Quote,
  type QuoteRequest,
} from './api';
import { AddressField, type PickedAddress } from './AddressField';
import {
  BookingForm,
  BookingSubmit,
  EMPTY_DRAFT,
  IDLE_SUBMIT,
} from './BookingForm';
import { DatePicker, HeldSummary, useDateSelection } from './DatePicker';
import {
  Cta,
  PriceError,
  PriceHeadline,
  PriceLines,
  PricingSkeleton,
  type QuoteStatus,
} from './PriceCard';
import { formatMoney } from './money';
import { prefersReducedMotion } from './motion';
import { dollars, FALLBACK_PRICING, planLabel } from './pricing';
import { HomeSizeHelper } from './HomeSizeHelper';
import {
  EMPTY_PARTY,
  hasPartyBasics,
  itemsCents,
  PartyPicker,
} from './PartyPicker';
import { PartyIllustration } from './PartyIllustration';
import { RentSwitch, type Rent } from './RentSwitch';
import { Stepper } from './Stepper';
import { KitIllustration } from './KitIllustration';
import { Landing } from './Landing';
import { RouteMap, type QuotedSpots } from './RouteMap';
import { SiteHeader } from './SiteHeader';

const QUOTE_DEBOUNCE_MS = 300;
const BOOKING_FORM_ID = 'booking-form';

// The on-site steps. Each one after the first is a history entry (?step=dates, ?step=details); Stripe follows.
type Step = 'quote' | 'dates' | 'details';
const STEP_ORDER: Record<Step, number> = { quote: 0, dates: 1, details: 2 };

const STEP_TITLES: Record<
  Exclude<Step, 'quote'>,
  { short: string; heading: string }
> = {
  dates: { short: 'Dates', heading: 'Pick your dates' },
  details: { short: 'Your details', heading: 'Your details' },
};

// The current URL with ?step= set for `step` (or removed for the quote), keeping every other parameter.
function stepUrl(step: Step): string {
  const u = new URL(window.location.href);
  if (step === 'quote') u.searchParams.delete('step');
  else u.searchParams.set('step', step);
  return `${u.pathname}${u.search}${u.hash}`;
}

function stepFromUrl(): Step {
  const s = new URLSearchParams(window.location.search).get('step');
  return s === 'dates' || s === 'details' ? s : 'quote';
}

function StepHeader(props: {
  step: Exclude<Step, 'quote'>;
  headingRef: { current: HTMLHeadingElement | null };
  onBack: () => void;
  party?: boolean;
  // The booking is being sent: leaving now would strand it.
  backDisabled?: boolean;
}) {
  const t = STEP_TITLES[props.step];
  return (
    <div class="step-head">
      <div class="step-nav">
        <button
          type="button"
          class="step-back"
          disabled={props.backDisabled}
          onClick={props.onBack}
        >
          <span aria-hidden="true">←</span> Back
        </button>
        <p class="step-progress">
          Step {props.step === 'dates' ? 2 : 3} of 3 · {t.short}
          {props.party ? ' · Party rental' : ''}
        </p>
      </div>
      <h1 class="step-title" tabIndex={-1} ref={props.headingRef}>
        {t.heading}
      </h1>
    </div>
  );
}

type Plan = Exclude<QuoteRequest['plan'], 'party-weekend'>;

// Arrow keys move the checked radio, wrapping at the ends (WAI-ARIA radio group).
const ARROW_STEP: Record<string, number> = {
  ArrowRight: 1,
  ArrowDown: 1,
  ArrowLeft: -1,
  ArrowUp: -1,
};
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

function Check() {
  return (
    <svg viewBox="0 0 20 20" width="18" height="18" aria-hidden="true">
      <path d="M4 10.5l4 4 8-9" />
    </svg>
  );
}

// A confirmed address, collapsed to one row. Edit opens the field again, prefilled.
function AddressRow(props: {
  label: string;
  value: string;
  onEdit: () => void;
}) {
  return (
    <div class="addr-row">
      <span class="addr-text">
        <span class="addr-label">{props.label}</span>
        <span class="addr-value">{props.value}</span>
      </span>
      <button
        type="button"
        class="addr-edit"
        aria-label={`Edit ${props.label.toLowerCase()} address`}
        onClick={props.onEdit}
      >
        Edit
      </button>
    </div>
  );
}

function ServiceSwitch(props: {
  label: string;
  checked: boolean;
  onToggle: () => void;
  sub: string;
}) {
  return (
    <button
      type="button"
      role="switch"
      aria-checked={props.checked}
      class="switch-row"
      onClick={props.onToggle}
    >
      <span class="switch-text">
        <span class="switch-label">{props.label}</span>
        <span class="switch-sub">{props.sub}</span>
      </span>
      <span class={props.checked ? 'track on' : 'track'} aria-hidden="true">
        <span class="knob" />
      </span>
    </button>
  );
}

const RENT_STORAGE_KEY = 'rb.rent';

// The product asked for: ?rent= wins, then the last choice in this browser, then moving.
function initialRent(): Rent {
  const params = new URLSearchParams(window.location.search);
  if (params.has('home')) return 'moving';
  const param = params.get('rent');
  if (param === 'party' || param === 'moving') return param;
  try {
    return window.localStorage?.getItem(RENT_STORAGE_KEY) === 'party'
      ? 'party'
      : 'moving';
  } catch {
    return 'moving';
  }
}

function rememberRent(rent: Rent): void {
  try {
    window.localStorage?.setItem(RENT_STORAGE_KEY, rent);
  } catch {
    // private mode: the choice just isn't remembered
  }
  const u = new URL(window.location.href);
  u.searchParams.set('rent', rent);
  window.history.replaceState(
    window.history.state,
    '',
    `${u.pathname}${u.search}${u.hash}`,
  );
}

// The party items that are on the order, for the request.
function partyRequestItems(items: PartyItems): PartyItems {
  return Object.fromEntries(Object.entries(items).filter(([, n]) => n > 0));
}

// A doorstep trip's fee depends on its own address only.
const spotKey = (a: PickedAddress) => `${a.lat},${a.lng}`;

const QUOTE_STORAGE_KEY = 'rb.quote.v1';
// A saved quote is dropped after this long, so a stale price or address never comes back from an old tab.
const QUOTE_SNAPSHOT_TTL_MS = 30 * 60 * 1000;

interface SavedQuote {
  dropoff: PickedAddress | null;
  pickup: PickedAddress | null;
  selfReturn: boolean;
  selfPickupOn: boolean;
  plan: Plan;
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

function readSavedQuote(): SavedQuote | null {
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
              items: {
                chairs: Number(parsed.party.items.chairs) || 0,
                tables6: Number(parsed.party.items.tables6) || 0,
                coolers: Number(parsed.party.items.coolers) || 0,
              },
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
function writeSavedQuote(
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

function quoteInputKey(input: {
  dropoff: PickedAddress | null;
  pickup: PickedAddress | null;
  selfReturn: boolean;
  selfPickup: boolean;
  plan: Plan;
  addOns: QuoteRequest['addOns'];
  party?: PartyItems | null;
}): string {
  const { dropoff, pickup, selfReturn, selfPickup, plan, addOns, party } =
    input;
  if (party) {
    return `party|${selfPickup ? '' : `${dropoff?.lat},${dropoff?.lng}`}|${selfPickup}|${party.chairs ?? 0},${party.tables6 ?? 0},${party.coolers ?? 0}`;
  }
  return `${selfPickup ? '' : `${dropoff?.lat},${dropoff?.lng}`}|${selfReturn ? '' : `${pickup?.lat},${pickup?.lng}`}|${selfReturn}|${plan}|${addOns.bigTotes},${addOns.smallTotes},${addOns.dollies}${selfPickup ? '|pickup' : ''}`;
}

export function QuotePage() {
  const [boot] = useState(() => {
    const freshHome = new URLSearchParams(window.location.search).has('home');
    const urlStep = freshHome ? 'quote' : stepFromUrl();
    const saved = urlStep !== 'quote' ? readSavedQuote() : null;
    return { urlStep, saved, freshHome };
  });
  useEffect(() => {
    if (!boot.freshHome) return;
    writeSavedQuote(null);
    window.history.replaceState(window.history.state, '', '/');
  }, [boot.freshHome]);
  const saved = boot.saved;

  const [movingDropoff, setMovingDropoff] = useState<PickedAddress | null>(
    saved?.party ? null : (saved?.dropoff ?? null),
  );
  const [partyAddress, setPartyAddress] = useState<PickedAddress | null>(
    saved?.party ? (saved?.dropoff ?? null) : null,
  );
  const [pickup, setPickup] = useState<PickedAddress | null>(
    saved?.pickup ?? null,
  );
  const [selfReturnOn, setSelfReturnOn] = useState(
    saved?.party ? false : (saved?.selfReturn ?? false),
  );
  const [selfPickupOn, setSelfPickupOn] = useState(
    saved?.party ? false : (saved?.selfPickupOn ?? false),
  );
  // What is being rented. A saved party quote restores party; the pricing check below can still turn it off.
  const [rent, setRent] = useState<Rent>(() =>
    saved ? (saved.party ? 'party' : 'moving') : initialRent(),
  );
  const [partyItems, setPartyItems] = useState<PartyItems>(
    saved?.party?.items ?? EMPTY_PARTY,
  );
  // Party: one switch, "I'll pick up and return", sets both self flags together.
  const [partySelf, setPartySelf] = useState(saved?.party?.self ?? false);
  const [plan, setPlan] = useState<Plan>(saved?.plan ?? '1w');
  const [addOns, setAddOns] = useState(
    saved?.addOns ?? {
      bigTotes: 0,
      smallTotes: 0,
      dollies: 0,
    },
  );
  const [result, setResult] = useState<Quote | null>(saved?.result ?? null);
  // The inputs the current result was priced for. Only a result that matches the current inputs is saved.
  const [resultKey, setResultKey] = useState<string | null>(
    saved
      ? quoteInputKey({
          dropoff: saved.dropoff,
          pickup: saved.pickup,
          selfReturn: saved.party
            ? saved.pricing.selfPickupAvailable === true && saved.party.self
            : saved.selfReturn,
          selfPickup:
            saved.pricing.selfPickupAvailable === true &&
            (saved.party ? saved.party.self : saved.selfPickupOn),
          plan: saved.plan,
          addOns: saved.addOns,
          party: saved.party?.items ?? null,
        })
      : null,
  );
  // When the quote on screen last landed from the API (ms since the epoch), or its saved time when restored.
  const quotedAt = useRef(saved?.savedAt ?? 0);
  // Set once the page leaves for checkout: nothing is saved after that.
  const leaving = useRef(false);
  // A quote has landed for these addresses. It survives a failed re-price, so the options stay on screen to retry.
  const [hadQuote, setHadQuote] = useState(Boolean(saved));
  // The pickup trip's fee from the latest non-self-return quote, tagged with the inputs it was quoted for.
  const [pickupSaving, setPickupSaving] = useState<{
    key: string;
    feeCents: number;
    billableMiles: number;
  } | null>(null);
  // The same for the drop-off trip, from the latest quote that delivered.
  const [dropSaving, setDropSaving] = useState<{
    key: string;
    feeCents: number;
    billableMiles: number;
  } | null>(null);
  const [spots, setSpots] = useState<QuotedSpots | null>(saved?.spots ?? null);
  const [status, setStatus] = useState<QuoteStatus>(saved ? 'ready' : 'idle');
  const [errorCode, setErrorCode] = useState<string | null>(null);
  const [errorStatus, setErrorStatus] = useState(0);
  const [pricing, setPricing] = useState<Pricing>(
    saved?.pricing ?? FALLBACK_PRICING,
  );
  const [pricingFailed, setPricingFailed] = useState(false);
  // True once /api/pricing has answered, either way. Until then a party link waits instead of flashing the tote page.
  const [pricingSettled, setPricingSettled] = useState(Boolean(saved));
  const [pricingAttempt, setPricingAttempt] = useState(0);
  const [quoteAttempt, setQuoteAttempt] = useState(0);
  const [step, setStep] = useState<Step>(saved ? 'dates' : 'quote');
  const [restartNotice, setRestartNotice] = useState(
    boot.urlStep !== 'quote' && !saved
      ? 'Your quote stays in the tab where you started. Enter your addresses or options below to pick dates here, or return to your original tab.'
      : '',
  );
  // Skip one initial /api/quote call when restoring a persisted quote unchanged.
  const restoredKey = useRef<string | null>(
    saved
      ? quoteInputKey({
          dropoff: saved.dropoff,
          pickup: saved.pickup,
          selfReturn: saved.party
            ? saved.pricing.selfPickupAvailable === true && saved.party.self
            : saved.selfReturn,
          selfPickup:
            saved.pricing.selfPickupAvailable === true &&
            (saved.party ? saved.party.self : saved.selfPickupOn),
          plan: saved.plan,
          addOns: saved.addOns,
          party: saved.party?.items ?? null,
        })
      : null,
  );
  // The address being edited from its summary row. The field replaces the row until it is confirmed again.
  const [editing, setEditing] = useState<'drop' | 'pickup' | null>(null);
  const savedEdit = useRef<PickedAddress | null>(null);
  const [submitState, setSubmitState] = useState(IDLE_SUBMIT);
  // The booking form's values, kept here so going back to the dates and returning doesn't lose them.
  const [draft, setDraft] = useState(EMPTY_DRAFT);
  // The step's heading: the page title in the empty state, "Your price" once quoted, the step title on steps 2 and 3.
  const headingRef = useRef<HTMLHeadingElement>(null);
  const quoteRef = useRef<HTMLDivElement>(null);

  // The literals in FALLBACK_PRICING stand in until this lands, and if it fails we show a notice with retry.
  useEffect(() => {
    let cancelled = false;
    setPricingFailed(false);
    getPricing().then(
      (p) => {
        if (!cancelled) {
          setPricing(p);
          setPricingFailed(false);
          setPricingSettled(true);
        }
      },
      () => {
        if (!cancelled) {
          setPricingFailed(true);
          setPricingSettled(true);
        }
      },
    );
    return () => {
      cancelled = true;
    };
  }, [pricingAttempt]);

  const { bigTotes, smallTotes, dollies } = addOns;
  // Self-pickup exists only where the API says it can be booked. Otherwise the choice stays off and hidden.
  const pickupAvailable = pricing.selfPickupAvailable === true;
  const partyCfg = pricing.party;
  // Party rentals are offered only when the price list has them (the API's flag). Until it answers, a party link waits.
  const party = rent === 'party' && (partyCfg !== undefined || !pricingSettled);
  const partyOffered = partyCfg !== undefined;
  const dropoff = party ? partyAddress : movingDropoff;
  const setDropoff = party ? setPartyAddress : setMovingDropoff;
  useEffect(() => {
    if (party && partyOffered) track('page_view', 'party');
  }, [party, partyOffered]);
  const selfPickup = pickupAvailable && (party ? partySelf : selfPickupOn);
  // A party has one address and both self flags equal; moving has two addresses.
  const selfReturn = party ? selfPickup : selfReturnOn;
  const setSelfReturn = (v: boolean) => setSelfReturnOn(v);
  // Only the doorstep trips that remain need an address.
  const needDrop = !selfPickup;
  const needPickup = party ? false : !selfReturn;
  // The party items as the API takes them, and whether they are a bookable order.
  const partyAmount = partyCfg ? itemsCents(partyItems, partyCfg) : 0;
  const partyOk =
    !party ||
    (partyCfg !== undefined &&
      hasPartyBasics(partyItems) &&
      (selfPickup || partyAmount >= partyCfg.minOrderCents));
  // While an address is being edited, the previous quote stays until the new address is confirmed.
  const editingRef = useRef(editing);
  editingRef.current = editing;
  const partyKey = JSON.stringify(partyItems);
  const inputKey = quoteInputKey({
    dropoff,
    pickup,
    selfReturn,
    selfPickup,
    plan,
    addOns: { bigTotes, smallTotes, dollies },
    party: party ? partyItems : null,
  });
  useEffect(() => {
    if ((needDrop && !dropoff) || (needPickup && !pickup) || !partyOk) {
      if (!editingRef.current) {
        setResult(null);
        setSpots(null);
        setHadQuote(false);
        writeSavedQuote(null);
      }
      setStatus('idle');
      return;
    }
    if (restoredKey.current === inputKey && quoteAttempt === 0) {
      restoredKey.current = null;
      return;
    }
    restoredKey.current = null;
    const req: QuoteRequest = party
      ? {
          product: 'party',
          items: partyRequestItems(partyItems),
          selfReturn: selfPickup,
          selfPickup,
          plan: 'party-weekend',
          addOns: { bigTotes: 0, smallTotes: 0, dollies: 0 },
        }
      : { selfReturn, plan, addOns: { bigTotes, smallTotes, dollies } };
    if (selfPickup && !party) req.selfPickup = true;
    if (!selfPickup && dropoff) {
      req.dropoff = { lat: dropoff.lat, lng: dropoff.lng };
    }
    if (!party && !selfReturn && pickup) {
      req.pickup = { lat: pickup.lat, lng: pickup.lng };
    }
    // Keep showing the previous quote while the new one loads.
    setStatus('loading');
    const ctrl = new AbortController();
    const timer = setTimeout(() => {
      quote(req, ctrl.signal).then(
        (q) => {
          // the signal check also covers a fetch that ignores abort, so only the latest response lands.
          if (ctrl.signal.aborted) return;
          quotedAt.current = Date.now();
          setResult(q);
          setResultKey(inputKey);
          if (!party && !selfReturn && pickup) {
            const t = q.trips.find((x) => x.kind === 'pickup');
            setPickupSaving(
              t
                ? {
                    key: spotKey(pickup),
                    feeCents: t.feeCents,
                    billableMiles: t.billableMiles,
                  }
                : null,
            );
          }
          if (!selfPickup && dropoff) {
            const t = q.trips.find((x) => x.kind === 'dropoff');
            setDropSaving(
              t
                ? {
                    key: spotKey(dropoff),
                    feeCents: t.feeCents,
                    billableMiles: t.billableMiles,
                  }
                : null,
            );
          }
          track('quote_shown', party ? 'party' : undefined);
          setSpots({
            dropoff:
              !selfPickup && dropoff
                ? { lat: dropoff.lat, lng: dropoff.lng }
                : null,
            pickup: party
              ? !selfPickup && dropoff
                ? { lat: dropoff.lat, lng: dropoff.lng }
                : null
              : pickup
                ? { lat: pickup.lat, lng: pickup.lng }
                : null,
            selfReturn,
            selfPickup,
          });
          setErrorCode(null);
          setHadQuote(true);
          setRestartNotice('');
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
  }, [
    dropoff,
    pickup,
    selfReturn,
    selfPickup,
    plan,
    bigTotes,
    smallTotes,
    dollies,
    party,
    partyOk,
    partyKey,
    quoteAttempt,
  ]);

  // Persist the settled quote in sessionStorage so reloading or duplicating ?step=dates keeps it. A quote still
  // loading, failed, or priced for other inputs (the plan was switched while pricing was in flight) is never saved,
  // and neither is anything once the page is off to checkout.
  useEffect(() => {
    if (!result || leaving.current) return;
    if (resultKey !== inputKey) {
      writeSavedQuote(null); // the old snapshot no longer matches what is chosen
      return;
    }
    if (status !== 'ready') return;
    writeSavedQuote(
      {
        dropoff,
        pickup,
        selfReturn: selfReturnOn,
        selfPickupOn,
        plan,
        addOns: { bigTotes, smallTotes, dollies },
        ...(party ? { party: { items: partyItems, self: partySelf } } : {}),
        result,
        spots,
        pricing,
      },
      quotedAt.current,
    );
  }, [
    result,
    dropoff,
    pickup,
    selfReturn,
    selfReturnOn,
    selfPickupOn,
    party,
    partySelf,
    partyKey,
    plan,
    bigTotes,
    smallTotes,
    dollies,
    spots,
    pricing,
    status,
    resultKey,
    inputKey,
  ]);

  // The pickup fee comes from distance, so changing the rental length does not invalidate it.
  const saving =
    pickup && pickupSaving?.key === spotKey(pickup) ? pickupSaving : null;
  const dropSavingNow =
    dropoff && dropSaving?.key === spotKey(dropoff) ? dropSaving : null;

  const planDays =
    pricing.plans.find((p) => p.code === plan)?.days ??
    FALLBACK_PRICING.plans.find((p) => p.code === plan)?.days ??
    7;

  const selection = useDateSelection({
    plan: party ? 'party-weekend' : plan,
    planDays,
    selfReturn,
    selfPickup,
    handoffLabel: pricing.handoffLabel,
    addOns,
    party: party ? partyRequestItems(partyItems) : undefined,
    active: step === 'dates',
    // Addresses, plan, self-return or self-pickup, packs, the product or the party items drop the selection and the hold.
    resetKey: `${party ? `party:${partyKey}` : ''}|${selfPickup ? '' : `${dropoff?.lat},${dropoff?.lng}`}|${selfReturn ? '' : `${pickup?.lat},${pickup?.lng}`}|${selfReturn}|${plan}|${bigTotes},${smallTotes},${dollies}${selfPickup ? '|pickup' : ''}`,
  });

  // The latest values for the popstate listener, which is registered once.
  const latest = useRef({ result, hold: selection.hold, step });
  latest.current = { result, hold: selection.hold, step };
  const pendingStep = useRef<{
    target: Step;
    transition?: ViewTransition;
  } | null>(null);
  const intendedStep = () => pendingStep.current?.target ?? latest.current.step;
  const cancelStepTransition = () => {
    const pending = pendingStep.current;
    if (!pending) return;
    pendingStep.current = null;
    pending.transition?.skipTransition();
    delete document.documentElement.dataset.bookingDirection;
  };
  useLayoutEffect(() => cancelStepTransition, []);

  // Show a step. The history entry is pushed (a new step), replaced (a correction) or left alone (the browser already
  // moved). Going back to the quote drops the selection and releases a live hold, like Change dates.
  const show = (next: Step, how: 'push' | 'replace' | 'none') => {
    const current = latest.current.step;
    const pending = pendingStep.current;
    if (how === 'push' && (pending?.target === next || current === next))
      return;
    const update = () => {
      if (how === 'push')
        window.history.pushState({ rbStep: next }, '', stepUrl(next));
      else if (how === 'replace')
        window.history.replaceState({ rbStep: next }, '', stepUrl(next));
      if (next === 'quote') {
        selection.changeDates();
        setDraft(EMPTY_DRAFT);
      }
      setSubmitState(IDLE_SUBMIT);
      setStep(next);
    };
    cancelStepTransition();
    if (
      pending ||
      current === next ||
      prefersReducedMotion() ||
      typeof document.startViewTransition !== 'function'
    ) {
      update();
      return;
    }

    const navigation: NonNullable<typeof pendingStep.current> = {
      target: next,
    };
    pendingStep.current = navigation;
    document.documentElement.dataset.bookingDirection =
      STEP_ORDER[next] > STEP_ORDER[current] ? 'forward' : 'back';
    const transition = document.startViewTransition(() => {
      if (
        pendingStep.current !== navigation ||
        (next === 'details' && !latest.current.hold)
      )
        return;
      // The browser takes its second snapshot when this callback returns.
      flushSync(update);
    });
    navigation.transition = transition;
    const clear = () => {
      if (pendingStep.current !== navigation) return;
      pendingStep.current = null;
      delete document.documentElement.dataset.bookingDirection;
    };
    void transition.ready.catch(() => {});
    void transition.updateCallbackDone.catch(() => {});
    void transition.finished.then(clear, clear);
  };
  const showRef = useRef(show);
  showRef.current = show;

  useEffect(() => {
    // Reconcile the initial ?step= URL with whatever quote state could be restored.
    const want = stepFromUrl();
    if (want !== 'quote') {
      if (!latest.current.result) {
        window.history.replaceState(null, '', stepUrl('quote'));
      } else if (want === 'details' && !latest.current.hold) {
        window.history.replaceState(null, '', stepUrl('dates'));
      }
    }
    const onPop = () => {
      const { result: r, hold, step: cur } = latest.current;
      const want = stepFromUrl();
      let next = want;
      if (next === 'details' && !hold) next = 'dates';
      if (next !== 'quote' && !r) next = 'quote';
      // An in-page #anchor click fires popstate too, with the step unchanged: nothing to do.
      if (next === cur && next === want && !pendingStep.current) return;
      showRef.current(next, next === want ? 'none' : 'replace');
    };
    window.addEventListener('popstate', onPop);
    return () => window.removeEventListener('popstate', onPop);
  }, []);

  // A hold that expired or was lost while on the details step sends the customer back to the dates, with the notice.
  useEffect(() => {
    if (step !== 'details' || selection.hold) return;
    // Details was pushed from dates, so step back over it rather than leaving a second dates entry in the history.
    if (window.history.state?.rbStep === 'details') window.history.back();
    else show('dates', 'replace');
  }, [step, selection.hold]);

  // Each step change scrolls to the top and moves focus to the step's heading, for screen readers.
  const shown = useRef(step);
  useLayoutEffect(() => {
    if (shown.current === step) return;
    shown.current = step;
    window.scrollTo?.(0, 0);
    headingRef.current?.focus({ preventScroll: true });
  }, [step]);

  const ready =
    (!needDrop || !!dropoff) && (!needPickup || !!pickup) && partyOk;
  // revealed: a quote is showing. requote: no valid price right now, after one existed.
  const view: 'empty' | 'pricing' | 'error' | 'revealed' | 'requote' =
    result && (ready || editing !== null)
      ? 'revealed'
      : !ready
        ? 'empty'
        : hadQuote
          ? 'requote'
          : status === 'error'
            ? 'error'
            : 'pricing';
  const quoted = view === 'revealed' || view === 'requote';

  // When the price appears, move focus to its heading and scroll the quote flow (keeping the address rows visible).
  // Coming back from another step is not a reveal: the step effect above handles that.
  const wasRevealed = useRef(false);
  useEffect(() => {
    if (view === 'revealed' && !wasRevealed.current && step === 'quote') {
      headingRef.current?.focus({ preventScroll: true });
      quoteRef.current?.scrollIntoView?.({
        behavior: prefersReducedMotion() ? 'auto' : 'smooth',
        block: 'start',
      });
    }
    wasRevealed.current = quoted;
  }, [view]);

  const startEdit = (which: 'drop' | 'pickup') => {
    savedEdit.current = which === 'drop' ? dropoff : pickup;
    setEditing(which);
  };
  const cancelEdit = (which: 'drop' | 'pickup') => {
    const prev = savedEdit.current;
    if (which === 'drop' && !dropoff && prev) setDropoff(prev);
    if (which === 'pickup' && !pickup && prev) setPickup(prev);
    savedEdit.current = null;
    setEditing(null);
  };
  // Edit on a collapsed address closes again when focus leaves the whole editor (the input and its Cancel button)
  // with an address still confirmed.
  const closeEdit = (which: 'drop' | 'pickup') => {
    if (editing === which && (which === 'drop' ? dropoff : pickup)) {
      savedEdit.current = null;
      setEditing(null);
    }
  };

  // The step's action needs complete addresses and a settled price, not one being edited or re-priced.
  const canPickDates =
    ready && editing === null && status !== 'loading' && !!result;
  const datesHelp =
    editing !== null || !ready
      ? 'Choose your new address to continue.'
      : 'Updating your price…';
  const openDates = () => {
    if (!canPickDates || pendingStep.current?.target === 'dates') return;
    track('dates_opened', party ? 'party' : undefined);
    show('dates', 'push');
  };
  const goBack = () => {
    // Only entries pushed here can be stepped back over; anything else is an in-page move.
    if (window.history.state?.rbStep) window.history.back();
    else show(step === 'details' ? 'dates' : 'quote', 'replace');
  };
  const holdDates = async () => {
    // If the customer left the dates step while the hold was being made, the new hold is released, not shown.
    const held = await selection.submit(() => intendedStep() !== 'dates');
    if (held) show('details', 'push');
  };

  const baseSaving = dollars(pricing.selfReturnDiscountCents);
  let savingText = `Save ${baseSaving} and skip any collection mileage fees.`;
  if (saving) {
    savingText =
      saving.feeCents > 0
        ? `Save ${dollars(pricing.selfReturnDiscountCents + saving.feeCents)} before tax. ${baseSaving} off plus ${dollars(saving.feeCents)} in collection mileage (${saving.billableMiles} mi past our free miles).`
        : `Save ${baseSaving}. No collection trip.`;
  }
  const selfReturnSwitch = (
    <ServiceSwitch
      label="I'll return it myself"
      checked={selfReturn}
      onToggle={() => setSelfReturn(!selfReturn)}
      sub={savingText}
    />
  );
  const basePickupSaving = dollars(pricing.selfPickupDiscountCents);
  const spotText = pricing.handoffLabel
    ? `at ${pricing.handoffLabel}`
    : 'at our spot';
  let pickupText = `You pick it up ${spotText}. Save ${basePickupSaving} and skip any delivery mileage fees.`;
  if (dropSavingNow) {
    pickupText =
      dropSavingNow.feeCents > 0
        ? `You pick it up ${spotText}. Save ${dollars(pricing.selfPickupDiscountCents + dropSavingNow.feeCents)} before tax. ${basePickupSaving} off plus ${dollars(dropSavingNow.feeCents)} in delivery mileage (${dropSavingNow.billableMiles} mi past our free miles).`
        : `You pick it up ${spotText}. Save ${basePickupSaving}. No delivery trip.`;
  }
  const selfPickupSwitch = pickupAvailable ? (
    <ServiceSwitch
      label="I'll pick it up myself"
      checked={selfPickup}
      onToggle={() => {
        // The delivery field is going away, so don't leave it waiting for an edit.
        if (!selfPickup && editing === 'drop') setEditing(null);
        setSelfPickupOn(!selfPickupOn);
      }}
      sub={pickupText}
    />
  ) : null;

  const changeRent = (next: Rent) => {
    if (next === rent) return;
    setEditing(null);
    savedEdit.current = null;
    setRent(next);
    rememberRent(next);
  };
  const partySelfSwitch = pickupAvailable ? (
    <ServiceSwitch
      label="I'll pick up and return"
      checked={selfPickup}
      onToggle={() => {
        if (!selfPickup && editing === 'drop') setEditing(null);
        setPartySelf(!partySelf);
      }}
      sub={`Pick up and return at ${pricing.handoffLabel ?? 'our spot'}. Save the ${dollars(partyCfg?.deliveryCents ?? 0)} delivery fee, with no minimum order.`}
    />
  ) : null;

  const onQuoteStep = step === 'quote' || !result;
  const heldId = selection.hold?.id;
  const detailsStep =
    !onQuoteStep && step === 'details' && heldId !== undefined;
  const helpId = 'hold-help';
  const holdHelp = !selection.drop
    ? selfPickup
      ? 'Pick a pick-up time to hold your dates.'
      : 'Pick a delivery day to hold your dates.'
    : `Pick a ${selfReturn ? 'return-by' : 'collection'} day to hold your dates.`;

  return (
    <>
      <SiteHeader showSections={onQuoteStep} />
      <div class="step-band">
        {onQuoteStep ? (
          <main class={result ? 'page has-bar quote-step' : 'page quote-step'}>
            <div class="quote-flow" id="quote" ref={quoteRef}>
              {partyOffered && (
                <RentSwitch
                  value={party ? 'party' : 'moving'}
                  onChange={changeRent}
                />
              )}

              {view === 'empty' && editing === null && (
                <>
                  <section class="hero">
                    {party ? (
                      <>
                        <h1 tabIndex={-1} ref={headingRef}>
                          Tables &amp; chairs for your party, delivered in
                          Amelia &amp; Batavia
                        </h1>
                        <p>
                          {partyCfg
                            ? `Chairs ${dollars(partyCfg.items.chairs?.priceCents ?? 0)}, 6 ft tables ${dollars(partyCfg.items.tables6?.priceCents ?? 0)}. One price covers your whole weekend.`
                            : 'Loading party prices…'}
                        </p>
                      </>
                    ) : (
                      <>
                        <h1 tabIndex={-1} ref={headingRef}>
                          Moving totes, delivered to your door in Amelia &amp;
                          Batavia
                        </h1>
                        <p>
                          20 big totes, 5 small and a dolly for{' '}
                          {dollars(pricing.baseCents)}, with your total in 30
                          seconds.
                        </p>
                      </>
                    )}
                  </section>
                  <div class="hero-art">
                    {party ? (
                      <PartyIllustration decorative />
                    ) : (
                      <KitIllustration decorative />
                    )}
                  </div>
                </>
              )}

              {party && partyCfg && (
                <PartyPicker
                  cfg={partyCfg}
                  items={partyItems}
                  selfService={selfPickup}
                  onChange={setPartyItems}
                />
              )}

              {restartNotice && (
                <div class="restart-notice" role="status">
                  <p>{restartNotice}</p>
                </div>
              )}

              <section
                class="addresses card-plain route-rail"
                aria-label={party ? 'Party location' : 'Addresses'}
              >
                {/* Separate hidden slots keep moving and party addresses (and typed drafts) independent across mode switches. */}
                <div
                  class="slot route-stop"
                  data-route-tone="drop"
                  hidden={party || selfPickup}
                >
                  {view !== 'empty' && movingDropoff && editing !== 'drop' ? (
                    <AddressRow
                      label="Delivery"
                      value={movingDropoff.label}
                      onEdit={() => startEdit('drop')}
                    />
                  ) : (
                    <AddressField
                      id="dropoff"
                      label="Delivery address (where you're moving from)"
                      placeholder="e.g. 125 Main St, Batavia, OH"
                      value={movingDropoff}
                      onChange={(v) => {
                        setMovingDropoff(v);
                        if (v) {
                          savedEdit.current = null;
                          setEditing(null);
                        }
                      }}
                      onLeave={
                        editing === 'drop' ? () => closeEdit('drop') : undefined
                      }
                      onCancel={
                        editing === 'drop'
                          ? () => cancelEdit('drop')
                          : undefined
                      }
                      autoFocus={!party && editing === 'drop'}
                    />
                  )}
                </div>
                <div
                  class="slot route-stop"
                  data-route-tone="pickup"
                  hidden={selfReturn || party}
                >
                  {view !== 'empty' && pickup && editing !== 'pickup' ? (
                    <AddressRow
                      label="Collection"
                      value={pickup.label}
                      onEdit={() => startEdit('pickup')}
                    />
                  ) : (
                    <AddressField
                      id="pickup"
                      label="Collection address (where you're moving to)"
                      placeholder="e.g. 418 W Main St, Mt Orab, OH"
                      value={pickup}
                      onChange={(v) => {
                        setPickup(v);
                        if (v) {
                          savedEdit.current = null;
                          setEditing(null);
                        }
                      }}
                      onLeave={
                        editing === 'pickup'
                          ? () => closeEdit('pickup')
                          : undefined
                      }
                      onCancel={
                        editing === 'pickup'
                          ? () => cancelEdit('pickup')
                          : undefined
                      }
                      autoFocus={editing === 'pickup'}
                    />
                  )}
                </div>
                <div
                  class="slot route-stop"
                  data-route-tone="drop"
                  hidden={!party || selfPickup}
                >
                  {view !== 'empty' && partyAddress && editing !== 'drop' ? (
                    <AddressRow
                      label="Party address"
                      value={partyAddress.label}
                      onEdit={() => startEdit('drop')}
                    />
                  ) : (
                    <AddressField
                      id="party-address"
                      label="Party address"
                      placeholder="e.g. 125 Main St, Batavia, OH"
                      value={partyAddress}
                      onChange={(v) => {
                        setPartyAddress(v);
                        if (v) {
                          savedEdit.current = null;
                          setEditing(null);
                        }
                      }}
                      onLeave={
                        editing === 'drop' ? () => closeEdit('drop') : undefined
                      }
                      onCancel={
                        editing === 'drop'
                          ? () => cancelEdit('drop')
                          : undefined
                      }
                      autoFocus={party && editing === 'drop'}
                    />
                  )}
                </div>
                {party && partySelfSwitch}
                {!party &&
                  (view === 'empty' || view === 'error') &&
                  selfPickupSwitch}
                {!party &&
                  (view === 'empty' || view === 'error') &&
                  selfReturnSwitch}
              </section>

              {pricingFailed && (
                <div class="pricing-error" role="alert">
                  <p>
                    We couldn&apos;t load live pricing or self-pickup options.
                    Showing standard rates.
                  </p>
                  <button
                    type="button"
                    class="dp-secondary"
                    onClick={() => setPricingAttempt((n) => n + 1)}
                  >
                    Retry
                  </button>
                </div>
              )}

              {view === 'empty' && editing === null && party && (
                <ul class="trust" aria-label="Why book with us">
                  <li>
                    <Check />
                    One price covers your whole weekend
                  </li>
                  <li>
                    <Check />
                    Free reschedule or a full deposit back if you cancel 48
                    hours ahead
                  </li>
                  <li>
                    <Check />
                    Every chair and table wiped clean between rentals
                  </li>
                </ul>
              )}

              {view === 'empty' && editing === null && !party && (
                <ul class="trust" aria-label="Why book with us">
                  <li>
                    <Check />
                    First {pricing.freeRoadMiles} road miles each way are free
                  </li>
                  <li>
                    <Check />
                    Full deposit back if you cancel 72 hours ahead
                  </li>
                  <li>
                    <Check />
                    Every tote cleaned between rentals
                  </li>
                </ul>
              )}

              {(view === 'pricing' || view === 'error') && (
                <h1 class="sr-only">Get your price</h1>
              )}
              {view === 'pricing' && <PricingSkeleton />}
              {view === 'error' && (
                <PriceError
                  errorCode={errorCode}
                  errorStatus={errorStatus}
                  onRetry={() => setQuoteAttempt((n) => n + 1)}
                />
              )}

              {quoted && (
                <>
                  <section
                    class="price-section"
                    id="price"
                    aria-labelledby="price-h"
                  >
                    <h1
                      id="price-h"
                      class="price-heading"
                      tabIndex={-1}
                      ref={headingRef}
                    >
                      Your price
                    </h1>
                    {result ? (
                      <div
                        class={
                          status === 'loading' || !ready
                            ? 'quote busy'
                            : 'quote'
                        }
                        aria-busy={status === 'loading' || !ready}
                      >
                        {(status === 'loading' || !ready) && (
                          <p class="updating" role="status">
                            {ready
                              ? 'Updating price…'
                              : 'Choose the new address to update your price.'}
                          </p>
                        )}
                        <PriceHeadline
                          quote={result}
                          reviewMiles={pricing.reviewRoadMiles}
                        />
                        {/* Only doorstep legs are drawn: with both stops self-service there is nothing to map. */}
                        {result.trips.length > 0 && (
                          <RouteMap
                            quote={result}
                            spots={spots}
                            freeMiles={pricing.freeRoadMiles}
                          />
                        )}
                        <PriceLines quote={result} pricing={pricing} />
                      </div>
                    ) : status === 'error' ? (
                      <PriceError
                        errorCode={errorCode}
                        errorStatus={errorStatus}
                        onRetry={() => setQuoteAttempt((n) => n + 1)}
                      />
                    ) : (
                      <p class="updating" role="status">
                        Updating price…
                      </p>
                    )}
                  </section>

                  {!party && (
                    <section class="options" aria-label="Options">
                      {selfPickupSwitch}
                      {selfReturnSwitch}

                      <div class="group">
                        <span class="group-label" id="plan-label">
                          Rental length
                        </span>
                        <div
                          class="segmented segmented--plans"
                          role="radiogroup"
                          aria-labelledby="plan-label"
                          onKeyDown={(e) => {
                            const codes = pricing.plans.map((p) => p.code);
                            const step = ARROW_STEP[e.key];
                            if (!step) return;
                            e.preventDefault();
                            const next =
                              codes[
                                (codes.indexOf(plan) + step + codes.length) %
                                  codes.length
                              ];
                            setPlan(next as Plan);
                            // Selection follows focus in a radio group.
                            const radios =
                              e.currentTarget.querySelectorAll('button');
                            radios[codes.indexOf(next)]?.focus();
                          }}
                        >
                          {pricing.plans.map((p) => (
                            <button
                              key={p.code}
                              type="button"
                              role="radio"
                              aria-checked={plan === p.code}
                              tabIndex={plan === p.code ? 0 : -1}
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
                            const pack = pricing.addOns.find(
                              (o) => o.key === a.key,
                            );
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

                      <HomeSizeHelper onChoose={setAddOns} />
                    </section>
                  )}
                </>
              )}
            </div>
          </main>
        ) : (
          <main class="page has-bar">
            <div class="step-panel">
              <StepHeader
                step={detailsStep ? 'details' : 'dates'}
                headingRef={headingRef}
                party={party}
                onBack={goBack}
                backDisabled={submitState.sending}
              />
              {detailsStep ? (
                <section class="dates" aria-label="Your details">
                  <HeldSummary sel={selection} />
                  <BookingForm
                    formId={BOOKING_FORM_ID}
                    draft={draft}
                    onDraft={setDraft}
                    onSubmitState={setSubmitState}
                    party={party}
                    request={{
                      holdId: heldId,
                      ...(party
                        ? {
                            product: 'party' as const,
                            items: partyRequestItems(partyItems),
                          }
                        : {}),
                      plan: party ? 'party-weekend' : plan,
                      selfReturn,
                      ...(selfPickup ? { selfPickup: true } : {}),
                      addOns: party
                        ? { bigTotes: 0, smallTotes: 0, dollies: 0 }
                        : { bigTotes, smallTotes, dollies },
                      ...(!selfPickup
                        ? { dropoff: { placeId: dropoff?.placeId ?? '' } }
                        : {}),
                      ...(!party && !selfReturn && pickup?.placeId
                        ? { pickup: { placeId: pickup.placeId } }
                        : {}),
                      dropoffDate: selection.drop?.date ?? '',
                      dropoffWindow: selection.drop?.windowId ?? '',
                      pickupDate: selection.pick?.date ?? '',
                      pickupWindow: selection.pick?.windowId ?? '',
                    }}
                    summary={selection.summary}
                    quote={result}
                    depositCents={pricing.depositCents}
                    termsVersion={pricing.termsVersion}
                    smsUpdatesAvailable={pricing.smsUpdatesAvailable}
                    onRedirect={() => {
                      // The street addresses must not outlive checkout in this tab's storage.
                      leaving.current = true;
                      writeSavedQuote(null);
                      selection.keepForCheckout();
                    }}
                    isCurrentStep={() => intendedStep() === 'details'}
                    onHoldLost={selection.holdLost}
                  />
                </section>
              ) : (
                <DatePicker sel={selection} />
              )}
            </div>
          </main>
        )}
        {result && (
          <aside class="sticky-bar" aria-label="Booking summary">
            <div class="bar-total">
              <span>Total</span>
              <strong>{formatMoney(result.totalCents)}</strong>
            </div>
            {onQuoteStep ? (
              <>
                <Cta
                  needsReview={result.needsReview}
                  bothSelf={selfPickup && selfReturn}
                  party={party}
                  onClick={openDates}
                  disabled={!canPickDates}
                  describedBy="dates-help"
                />
                {!canPickDates && (
                  <p class="bar-help" id="dates-help">
                    {datesHelp}
                  </p>
                )}
              </>
            ) : detailsStep ? (
              <BookingSubmit
                formId={BOOKING_FORM_ID}
                quote={result}
                state={submitState}
              />
            ) : selection.hold ? (
              <button
                type="button"
                class="cta"
                onClick={() => show('details', 'push')}
              >
                Continue to details
              </button>
            ) : (
              <>
                <button
                  type="button"
                  class="cta"
                  disabled={!selection.canHold}
                  aria-describedby={selection.canHold ? undefined : helpId}
                  onClick={holdDates}
                >
                  {selection.holding ? 'Holding…' : 'Hold these dates'}
                </button>
                {!selection.canHold && !selection.holding && (
                  <p class="bar-help" id={helpId}>
                    {holdHelp}
                  </p>
                )}
              </>
            )}
          </aside>
        )}
      </div>
      {onQuoteStep && <Landing pricing={pricing} party={party} />}
    </>
  );
}
