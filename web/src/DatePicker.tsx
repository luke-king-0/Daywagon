import { useEffect, useMemo, useRef, useState } from 'preact/hooks';
import {
  createHold,
  getAvailability,
  releaseHold,
  RequestError,
  track,
  type AvailabilityDay,
  type QuoteRequest,
} from './api';
import {
  addDays,
  formatClock,
  formatCountdown,
  formatDay,
  formatMonthDay,
  shortLabel,
  todayInNewYork,
  weekStart,
} from './dates';

// The span of days to ask availability for, from today. It is the widest the API accepts (its range limit is 62 days
// inclusive), and the API clamps it to its own lead time and horizon, so the two never need to agree.
const SPAN_DAYS = 61;
const TICK_MS = 1000;

const TAKEN = 'Those dates just got taken. Pick another day.';
const EXPIRED = 'Your hold expired. Pick your dates again.';
const HOLD_FAILED =
  "We couldn't hold those dates right now. Try again in a moment.";
const NO_PICKUPS =
  'No pickup days fit this plan. Try the 2-week plan or another drop-off day.';
const LOAD_FAILED =
  "We couldn't load open dates right now. Try again in a moment.";

export interface Choice {
  date: string;
  windowId: string;
  label: string;
}

interface DayOption {
  day: AvailabilityDay;
  enabled: boolean;
}

// The days with windows that a booking dropped off on `drop` could be picked up on. A pickup P is feasible when
// the need fits on every day drop..P-1 and pickupFits holds on P (it covers P and the cleaning buffer).
export function pickupOptions(
  days: AvailabilityDay[],
  drop: string,
  planDays: number,
): DayOption[] {
  const byDate = new Map(days.map((d) => [d.date, d]));
  const out: DayOption[] = [];
  let fitsSoFar = true;
  for (let k = 1; k <= planDays; k++) {
    fitsSoFar = fitsSoFar && byDate.get(addDays(drop, k - 1))?.fits === true;
    const day = byDate.get(addDays(drop, k));
    if (!day || day.windows.length === 0) continue;
    out.push({ day, enabled: fitsSoFar && day.pickupFits });
  }
  return out;
}

function DayList(props: {
  id: string;
  options: DayOption[];
  chosen: Choice | null;
  // Self-return needs only the day, so each day is one button instead of one per window.
  dayOnly?: boolean;
  // Starts each button's accessible name, since both lists show the same dates.
  verb: string;
  onChoose: (c: Choice) => void;
}) {
  const weeks = new Map<string, DayOption[]>();
  for (const o of props.options) {
    const key = weekStart(o.day.date);
    weeks.set(key, [...(weeks.get(key) ?? []), o]);
  }
  return (
    <div class="dp-weeks">
      {[...weeks].map(([start, opts]) => {
        const hid = `${props.id}-${start}`;
        return (
          <div class="dp-week" role="group" aria-labelledby={hid} key={start}>
            <h4 class="dp-week-h" id={hid}>
              Week of {formatMonthDay(start)}
            </h4>
            {opts.map(({ day, enabled }) => (
              <div class="dp-day" key={day.date}>
                <span class="dp-date">
                  {formatDay(day.date)}
                  {!enabled && <span class="dp-booked">Booked</span>}
                </span>
                <span class="dp-windows">
                  {(props.dayOnly ? day.windows.slice(0, 1) : day.windows).map(
                    (w) => {
                      const on =
                        props.chosen?.date === day.date &&
                        (props.dayOnly || props.chosen.windowId === w.id);
                      return (
                        <button
                          type="button"
                          key={w.id}
                          class={on ? 'dp-win on' : 'dp-win'}
                          disabled={!enabled}
                          aria-pressed={on}
                          aria-label={
                            props.dayOnly
                              ? `${props.verb} ${formatDay(day.date)}`
                              : `${props.verb} ${formatDay(day.date)}, ${shortLabel(w.label)}`
                          }
                          onClick={() =>
                            props.onChoose({
                              date: day.date,
                              windowId: w.id,
                              label: shortLabel(w.label),
                            })
                          }
                        >
                          {props.dayOnly ? 'Select' : shortLabel(w.label)}
                        </button>
                      );
                    },
                  )}
                </span>
              </div>
            ))}
          </div>
        );
      })}
    </div>
  );
}

interface SelectionInput {
  plan: QuoteRequest['plan'];
  planDays: number;
  selfReturn: boolean;
  addOns: QuoteRequest['addOns'];
  // Availability is only fetched while the dates step is showing.
  active: boolean;
  // When this changes (addresses, plan, self-return or packs), the selection and any hold are dropped.
  resetKey: string;
}

// The date selection and the hold, owned by the quote page so they outlive the dates step: going back from the
// booking details keeps the hold, and the sticky bar can act on it. A server-side hold that is dropped is released;
// one that is simply abandoned expires on the server.
export function useDateSelection({
  plan,
  planDays,
  selfReturn,
  addOns,
  active,
  resetKey,
}: SelectionInput) {
  const [days, setDays] = useState<AvailabilityDay[] | null>(null);
  const [loadFailed, setLoadFailed] = useState(false);
  const [reload, setReload] = useState(0);
  const [drop, setDrop] = useState<Choice | null>(null);
  const [pick, setPick] = useState<Choice | null>(null);
  const [hold, setHold] = useState<{ id: string; expiresAt: number } | null>(
    null,
  );
  const [now, setNow] = useState(Date.now());
  const [holding, setHolding] = useState(false);
  const [notice, setNotice] = useState('');
  // Set just before the redirect to checkout, so the release that follows keeps the hold for the booking.
  const keepHold = useRef(false);

  const { bigTotes, smallTotes, dollies } = addOns;

  // New addresses, plan, self-return or packs: start over. Dropping the hold releases it (see below).
  useEffect(() => {
    setDays(null);
    setDrop(null);
    setPick(null);
    setHold(null);
    setNotice('');
  }, [resetKey]);

  useEffect(() => {
    if (!active) return;
    // Fresh data on every entry (and retry): never show the last list or error as live while this loads.
    setDays(null);
    setLoadFailed(false);
    const ctrl = new AbortController();
    const from = todayInNewYork();
    getAvailability(
      from,
      addDays(from, SPAN_DAYS),
      { bigTotes, smallTotes, dollies },
      ctrl.signal,
    ).then(
      (d) => {
        if (ctrl.signal.aborted) return;
        setDays(d);
        setLoadFailed(false);
      },
      () => {
        if (!ctrl.signal.aborted) setLoadFailed(true);
      },
    );
    return () => ctrl.abort();
  }, [active, bigTotes, smallTotes, dollies, reload]);

  // Give the stock back when the hold is dropped (Change dates, expiry, leaving for the quote), or the plan or packs
  // change. Not once the booking is on its way to checkout: that hold now belongs to the booking. Fire and forget: a
  // failed release only leaves the hold to expire on the server.
  const holdId = hold?.id;
  useEffect(() => {
    if (holdId === undefined) return;
    return () => {
      if (keepHold.current) return;
      releaseHold(holdId).catch(() => {});
    };
  }, [holdId, plan, bigTotes, smallTotes, dollies]);

  // Back from checkout through the browser's back-forward cache the page comes back as it was. The hold now belongs
  // to the form again, so leaving must release it as usual.
  useEffect(() => {
    const restored = (e: PageTransitionEvent) => {
      if (e.persisted) keepHold.current = false;
    };
    window.addEventListener('pageshow', restored);
    return () => window.removeEventListener('pageshow', restored);
  }, []);

  const holdExpiresAt = hold?.expiresAt;
  useEffect(() => {
    if (holdExpiresAt === undefined) return;
    const timer = setInterval(() => {
      const t = Date.now();
      setNow(t);
      if (t >= holdExpiresAt) {
        setHold(null);
        setDrop(null);
        setPick(null);
        setNotice(EXPIRED);
        setReload((r) => r + 1);
      }
    }, TICK_MS);
    return () => clearInterval(timer);
  }, [holdExpiresAt]);

  // A drop-off day needs the server's go-ahead and a feasible pickup within the plan: a Sunday drop's first pickup
  // window is the next Saturday, which may not fit or may be past the plan.
  const dropOptions = useMemo<DayOption[]>(
    () =>
      (days ?? [])
        .filter((d) => d.windows.length > 0)
        .map((day) => ({
          day,
          enabled:
            day.available &&
            pickupOptions(days ?? [], day.date, planDays).some(
              (o) => o.enabled,
            ),
        })),
    [days, planDays],
  );
  const pickOptions = useMemo(
    () => (drop && days ? pickupOptions(days, drop.date, planDays) : []),
    [days, drop, planDays],
  );
  const anyPickup = pickOptions.some((o) => o.enabled);

  const chooseDrop = (c: Choice) => {
    setDrop(c);
    setPick(null);
    setNotice('');
  };
  const choosePick = (c: Choice) => {
    setPick(c);
    setNotice('');
  };

  // Drops the selection and any hold, and asks for fresh availability.
  const startOver = (message = '') => {
    setHold(null);
    setDrop(null);
    setPick(null);
    setNotice(message);
    setReload((r) => r + 1);
  };

  // True when the dates are held. If the page has moved on by the time the hold lands (isStale), the new hold is
  // released at once instead of kept.
  const submit = async (
    isStale: () => boolean = () => false,
  ): Promise<boolean> => {
    if (!drop || !pick || holding) return false;
    setHolding(true);
    setNotice('');
    try {
      const h = await createHold({
        dropoffDate: drop.date,
        dropoffWindow: drop.windowId,
        pickupDate: pick.date,
        pickupWindow: pick.windowId,
        plan,
        selfReturn,
        addOns: { bigTotes, smallTotes, dollies },
      });
      if (isStale()) {
        releaseHold(h.holdId).catch(() => {});
        return false;
      }
      const expiresAt = Date.parse(h.expiresAt);
      setNow(Date.now());
      setHold({ id: h.holdId, expiresAt });
      track('hold_created');
      return true;
    } catch (err) {
      if (err instanceof RequestError && err.status === 409) {
        setNotice(TAKEN);
        setDrop(null);
        setPick(null);
        setReload((r) => r + 1);
      } else {
        setNotice(HOLD_FAILED);
      }
      return false;
    } finally {
      setHolding(false);
    }
  };

  const summary = drop
    ? `Drop-off ${formatDay(drop.date)}, ${drop.label}` +
      (pick
        ? selfReturn
          ? ` · Return by ${formatDay(pick.date)}`
          : ` · Pickup ${formatDay(pick.date)}, ${pick.label}`
        : '')
    : '';

  return {
    selfReturn,
    days,
    loadFailed,
    retryLoad: () => setReload((r) => r + 1),
    drop,
    pick,
    hold,
    now,
    holding,
    notice,
    summary,
    dropOptions,
    pickOptions,
    anyPickup,
    canHold: drop !== null && pick !== null && !holding,
    chooseDrop,
    choosePick,
    submit,
    changeDates: () => startOver(),
    holdLost: startOver,
    keepForCheckout: () => {
      keepHold.current = true;
    },
    status: hold
      ? `Held for 30 minutes (until ${formatClock(hold.expiresAt)}).`
      : notice,
  };
}

export type DateSelection = ReturnType<typeof useDateSelection>;

// The held trip and the time left, shown on the dates and details steps.
export function HeldSummary({ sel }: { sel: DateSelection }) {
  if (!sel.hold) return null;
  return (
    <>
      <p class="dp-summary">{sel.summary}</p>
      <p class="dp-countdown" role="timer">
        {formatCountdown(sel.hold.expiresAt - sel.now)} left
      </p>
    </>
  );
}

// Step 2: the lists of days, or the held trip. The hold itself is made by the step's action in the sticky bar.
export function DatePicker({ sel }: { sel: DateSelection }) {
  const { days, hold, drop, pick, selfReturn, summary, status, loadFailed } =
    sel;
  return (
    <section class="dates" id="dates" aria-label="Delivery dates">
      {days === null && !loadFailed && !hold && (
        <p class="dp-note">Loading dates…</p>
      )}
      {days === null && loadFailed && !hold && (
        <>
          <p class="error-box" role="alert">
            {LOAD_FAILED}
          </p>
          <button type="button" class="dp-secondary" onClick={sel.retryLoad}>
            Try again
          </button>
        </>
      )}
      {days !== null && !hold && (
        <>
          <h3 class="dp-step">1. Drop-off day</h3>
          {sel.dropOptions.length === 0 ? (
            <p class="dp-note">No drop-off days are open right now.</p>
          ) : (
            <DayList
              id="dp-drop"
              verb="Drop-off"
              options={sel.dropOptions}
              chosen={drop}
              onChoose={sel.chooseDrop}
            />
          )}
          {drop && (
            <>
              <h3 class="dp-step">
                2. {selfReturn ? 'Return by' : 'Pickup day'}
              </h3>
              {sel.anyPickup ? (
                <DayList
                  id="dp-pick"
                  verb={selfReturn ? 'Return by' : 'Pickup'}
                  options={sel.pickOptions}
                  chosen={pick}
                  dayOnly={selfReturn}
                  onChoose={sel.choosePick}
                />
              ) : (
                <p class="dp-note">{NO_PICKUPS}</p>
              )}
            </>
          )}
          {summary && <p class="dp-summary">{summary}</p>}
        </>
      )}
      {hold && (
        <>
          <HeldSummary sel={sel} />
          <button type="button" class="dp-secondary" onClick={sel.changeDates}>
            Change dates
          </button>
        </>
      )}
      <p
        class={status ? 'dp-status' : 'sr-only'}
        role="status"
        aria-live="polite"
      >
        {status}
      </p>
    </section>
  );
}
