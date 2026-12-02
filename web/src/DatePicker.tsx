import {
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from 'preact/hooks';
import { prefersReducedMotion } from './motion';
import { firstStopLabel, stopName } from './wording';
import {
  createHold,
  getAvailability,
  releaseHold,
  RequestError,
  track,
  type AvailabilityDay,
  type AvailabilityWindow,
  type PartyItems,
  type QuoteRequest,
} from './api';
import {
  addDays,
  chipParts,
  formatClock,
  formatCountdown,
  formatDay,
  formatLongDay,
  formatMonthDay,
  shortLabel,
  todayInNewYork,
  weekStart,
} from './dates';

// The span of days to ask availability for, from today. It is the widest the API accepts (its range limit is 62 days
// inclusive), and the API clamps it to its own lead time and horizon, so the two never need to agree.
const SPAN_DAYS = 61;
const TICK_MS = 1000;
// The hold shows its end time until this little is left, then a live countdown.
const COUNTDOWN_MS = 5 * 60 * 1000;

const TAKEN = 'Those dates just got taken. Pick another day.';
const WINDOW_FULL = 'That time window just filled up. Pick another time.';
const EXPIRED = 'Your hold ran out. Pick your dates again.';
const HOLD_FAILED =
  "We couldn't hold those dates right now. Try again in a moment.";
const noPickups = (selfPickup?: boolean) =>
  `No collection days fit this plan. Try the 2-week plan or another ${stopName(selfPickup)} day.`;
const LOAD_FAILED =
  "We couldn't load open dates right now. Try again in a moment.";

export interface Choice {
  date: string;
  windowId: string;
  label: string;
}

export interface DayOption {
  day: AvailabilityDay;
  enabled: boolean;
}

function hasOpenWindow(day: AvailabilityDay): boolean {
  return day.windows.some((w) => w.available !== false);
}

// The days with windows that a booking dropped off on `drop` could be picked up on. A pickup P is feasible when
// the need fits on every day drop..P-1, pickupFits holds on P (it covers P and the cleaning buffer), and—unless the
// customer returns the kit themselves—at least one collection window is open on P.
export function pickupOptions(
  days: AvailabilityDay[],
  drop: string,
  planDays: number,
  selfReturn = false,
): DayOption[] {
  const byDate = new Map(days.map((d) => [d.date, d]));
  const out: DayOption[] = [];
  let fitsSoFar = true;
  for (let k = 1; k <= planDays; k++) {
    fitsSoFar = fitsSoFar && byDate.get(addDays(drop, k - 1))?.fits === true;
    const day = byDate.get(addDays(drop, k));
    if (!day || day.windows.length === 0) continue;
    const windowOpen = selfReturn || hasOpenWindow(day);
    out.push({ day, enabled: fitsSoFar && day.pickupFits && windowOpen });
  }
  return out;
}

// The drop-off days with windows. One is enabled when the server allows it, a window is open, and a pickup fits within the plan.
export function dropoffOptions(
  days: AvailabilityDay[],
  pickDays: AvailabilityDay[],
  planDays: number,
  selfReturn = false,
): DayOption[] {
  return days
    .filter((d) => d.windows.length > 0)
    .map((day) => ({
      day,
      enabled:
        day.available &&
        hasOpenWindow(day) &&
        pickupOptions(pickDays, day.date, planDays, selfReturn).some(
          (o) => o.enabled,
        ),
    }));
}

// Why a disabled day can't be picked: the owner closed it, no kits are left that day, every crew window is full, or
// kits are free but no trip fits from it (for example no collection day is open within the plan).
export function unavailableText(
  day: AvailabilityDay,
): 'Closed' | 'Sold out' | 'Full' | 'Unavailable' {
  if (day.blocked) return 'Closed';
  if (!day.fits) return 'Sold out';
  if (
    day.full ||
    (day.windows.length > 0 && day.windows.every((w) => w.available === false))
  ) {
    return day.windows.length > 0 &&
      day.windows.every((w) => w.reason === 'blocked')
      ? 'Closed'
      : 'Full';
  }
  return 'Unavailable';
}

function windowReasonText(reason?: AvailabilityWindow['reason']): string {
  if (reason === 'full') return 'Full';
  if (reason === 'blocked') return 'Closed';
  return 'Unavailable';
}

// With self-pickup the days carry the handoff windows, and the collection or return day uses the delivery schedule
// from the same response, so no second call is needed.
export function collectionDays(days: AvailabilityDay[]): AvailabilityDay[] {
  return days.map((d) => ({ ...d, windows: d.deliveryWindows ?? [] }));
}

// ---- Party rentals: one party date, then a delivery window and a collection window around it. ----

// Mirrors the API's rule: delivery the day before or the morning of the party (a window that ends by noon), and
// collection the day after, or on Monday for a Saturday party. Parties are Friday, Saturday or Sunday.
const FRI = 5;
const SAT = 6;
const SUN = 0;

function weekdayOf(date: string): number {
  return new Date(`${date}T12:00:00Z`).getUTCDay();
}

// True when a window label such as "Sat 8–11 AM" ends at or before noon.
export function endsByNoon(label: string): boolean {
  const m = /[–-]\s*(\d{1,2})(?::(\d{2}))?\s*(AM|PM)/i.exec(label);
  if (!m) return false;
  const end =
    (Number(m[1]) % 12) * 60 +
    Number(m[2] ?? 0) +
    (m[3].toUpperCase() === 'PM' ? 720 : 0);
  return end <= 720;
}

// The delivery days for a party, each with the windows that may be used on it.
export function partyDeliveryDays(
  days: AvailabilityDay[],
  party: string,
): AvailabilityDay[] {
  const byDate = new Map(days.map((d) => [d.date, d]));
  return [addDays(party, -1), party].flatMap((date) => {
    const day = byDate.get(date);
    if (!day) return [];
    const windows =
      date === party
        ? day.windows.filter((w) => endsByNoon(w.label))
        : day.windows;
    return windows.length > 0 ? [{ ...day, windows }] : [];
  });
}

// The collection or handoff-return days for a party, with the windows each offers. Self-pickup availability already
// carries the handoff appointment schedule in each day's windows, so both modes read `days` directly.
export function partyCollectionDays(
  days: AvailabilityDay[],
  party: string,
): AvailabilityDay[] {
  const byDate = new Map(days.map((d) => [d.date, d]));
  const dates = [addDays(party, 1)];
  if (weekdayOf(party) === SAT) dates.push(addDays(party, 2));
  return dates.flatMap((date) => {
    const day = byDate.get(date);
    return day && day.windows.length > 0 ? [day] : [];
  });
}

// True when the stock fits from delivery through the day before collection, and the collection day (plus its buffer) fits.
function partyFeasible(
  days: AvailabilityDay[],
  drop: string,
  pick: string,
): boolean {
  const byDate = new Map(days.map((d) => [d.date, d]));
  for (let d = drop; d < pick; d = addDays(d, 1)) {
    if (byDate.get(d)?.fits !== true) return false;
  }
  return byDate.get(pick)?.pickupFits === true;
}

// The collection or return handoff days a delivery/pick-up on `drop` can use. Both doorstep collection and party
// self-return handoff appointments require an open window (the owner counts returned party items).
export function partyCollectionsFor(
  days: AvailabilityDay[],
  party: string,
  drop: string,
): DayOption[] {
  return partyCollectionDays(days, party).map((day) => ({
    day,
    enabled: partyFeasible(days, drop, day.date) && hasOpenWindow(day),
  }));
}

// The Friday, Saturday and Sunday party dates, enabled when some delivery window and collection/return window fit.
export function partyOptions(days: AvailabilityDay[]): DayOption[] {
  return days
    .filter((d) => [FRI, SAT, SUN].includes(weekdayOf(d.date)))
    .map((day) => {
      const enabled = partyDeliveryDays(days, day.date).some(
        (dd) =>
          dd.windows.some((w) => w.available !== false) &&
          partyCollectionsFor(days, day.date, dd.date).some((o) => o.enabled),
      );
      return { day, enabled };
    });
}

// The days as a horizontally scrollable strip of chips, grouped by Monday-start week. The chips are plain buttons, so touch
// scrolling and Tab both work.
export function DayStrip(props: {
  id: string;
  label: string;
  options: DayOption[];
  selected: string | null;
  onSelect: (date: string) => void;
}) {
  const weeks = new Map<string, DayOption[]>();
  for (const o of props.options) {
    const key = weekStart(o.day.date);
    weeks.set(key, [...(weeks.get(key) ?? []), o]);
  }
  const entries = [...weeks];
  const stripRef = useRef<HTMLDivElement>(null);
  const scrolledToOpen = useRef(false);
  const [visibleWeek, setVisibleWeek] = useState(0);
  const [canLeft, setCanLeft] = useState(false);
  const [canRight, setCanRight] = useState(entries.length > 1);

  const syncScroll = () => {
    const el = stripRef.current;
    if (!el) return;
    const groups = Array.from(el.children) as HTMLElement[];
    const week = groups.findIndex(
      (g) => g.offsetLeft + g.offsetWidth > el.scrollLeft + 2,
    );
    if (week >= 0) setVisibleWeek(week);
    const overflow = el.scrollWidth - el.clientWidth;
    setCanLeft(el.scrollLeft > 2);
    setCanRight(overflow > 2 && el.scrollLeft < overflow - 2);
  };

  useEffect(() => {
    const el = stripRef.current;
    if (!el) return;
    if (!scrolledToOpen.current && entries.length > 1) {
      const group =
        el
          .querySelector<HTMLElement>('.dp-chip.on')
          ?.closest<HTMLElement>('.dp-wkd') ??
        el.querySelector<HTMLElement>('.dp-wkd[data-has-open="true"]');
      if (group) el.scrollLeft = group.offsetLeft;
      scrolledToOpen.current = true;
    }
    syncScroll();
    window.addEventListener('resize', syncScroll);
    return () => window.removeEventListener('resize', syncScroll);
  }, [entries.length]);

  const showWeek = (index: number) => {
    const el = stripRef.current;
    if (!el) return;
    const week = el.children[index] as HTMLElement | undefined;
    if (!week) return;
    const next = week.offsetLeft;
    if (typeof el.scrollTo === 'function') {
      el.scrollTo({
        left: next,
        behavior: prefersReducedMotion() ? 'auto' : 'smooth',
      });
    } else {
      el.scrollLeft = next;
    }
  };

  const hasWeekdays = entries.some(([start, opts]) =>
    opts.some((o) => o.day.date < addDays(start, 5)),
  );

  return (
    <div class="dp-strip-outer">
      {entries.length > 1 && (
        <div class="dp-strip-nav">
          <label class="dp-scroll-hint">
            <span>{hasWeekdays ? 'Choose a week' : 'Choose a weekend'}</span>
            <select
              value={Math.min(visibleWeek, entries.length - 1)}
              onChange={(e) => showWeek(Number(e.currentTarget.value))}
            >
              {entries.map(([start, opts], i) => (
                <option key={start} value={i}>
                  {formatMonthDay(opts[0].day.date)} –{' '}
                  {formatMonthDay(opts[opts.length - 1].day.date)},{' '}
                  {start.slice(0, 4)}
                </option>
              ))}
            </select>
          </label>
          <div class="dp-strip-btns">
            <button
              type="button"
              class="dp-scroll-btn"
              aria-label={`Earlier ${props.label.toLowerCase()}s`}
              disabled={!canLeft}
              onClick={() => showWeek(Math.max(0, visibleWeek - 1))}
            >
              ‹
            </button>
            <button
              type="button"
              class="dp-scroll-btn"
              aria-label={`More ${props.label.toLowerCase()}s`}
              disabled={!canRight}
              onClick={() =>
                showWeek(Math.min(entries.length - 1, visibleWeek + 1))
              }
            >
              ›
            </button>
          </div>
        </div>
      )}
      <div
        class="dp-strip-wrap"
        data-can-left={canLeft ? 'true' : undefined}
        data-can-right={canRight ? 'true' : undefined}
      >
        <div
          class="dp-strip"
          role="group"
          aria-label={props.label}
          ref={stripRef}
          onScroll={syncScroll}
        >
          {entries.map(([start, opts]) => {
            const hid = `${props.id}-${start}`;
            const hasOpen = opts.some((o) => o.enabled);
            const groupHasWeekdays = opts.some(
              (o) => o.day.date < addDays(start, 5),
            );
            return (
              <div
                class={groupHasWeekdays ? 'dp-wkd dp-wkd--week' : 'dp-wkd'}
                role="group"
                aria-labelledby={hid}
                data-has-open={hasOpen ? 'true' : 'false'}
                key={start}
              >
                <span class="dp-wkd-h" id={hid}>
                  {groupHasWeekdays
                    ? `Week of ${formatMonthDay(start)}`
                    : `Weekend of ${formatMonthDay(addDays(start, 5))}`}
                </span>
                <div class="dp-chips">
                  {opts.map(({ day, enabled }) => {
                    const p = chipParts(day.date);
                    const on = props.selected === day.date;
                    return (
                      <button
                        type="button"
                        key={day.date}
                        class={on ? 'dp-chip on' : 'dp-chip'}
                        disabled={!enabled}
                        aria-pressed={on}
                        onClick={() => props.onSelect(day.date)}
                      >
                        <span class="dp-chip-wd">{p.weekday}</span>
                        <span class="dp-chip-day">{p.day}</span>
                        <span class="dp-chip-mo">{p.month}</span>
                        <span class="sr-only">, {formatLongDay(day.date)}</span>
                        {!enabled && (
                          <span class="dp-unavail">{unavailableText(day)}</span>
                        )}
                      </button>
                    );
                  })}
                </div>
              </div>
            );
          })}
        </div>
      </div>
    </div>
  );
}

// The window buttons of one day. Full or blocked windows stay visible so the customer sees why a time is gone.
function Windows(props: {
  day: AvailabilityDay;
  chosen: Choice | null;
  verb: string;
  onChoose: (c: Choice) => void;
}) {
  const { day } = props;
  return (
    <div class="dp-windows" role="group" aria-label={formatLongDay(day.date)}>
      <p class="dp-time-heading" aria-live="polite">
        {props.verb} times · {formatLongDay(day.date)}
      </p>
      {day.windows.map((w) => {
        const disabled = w.available === false;
        const reason = disabled ? windowReasonText(w.reason) : '';
        const on =
          !disabled &&
          props.chosen?.date === day.date &&
          props.chosen.windowId === w.id;
        const time = shortLabel(w.label);
        return (
          <button
            type="button"
            key={w.id}
            class={on ? 'dp-win on' : 'dp-win'}
            disabled={disabled}
            aria-pressed={on}
            aria-label={
              disabled
                ? `${props.verb} ${formatDay(day.date)}, ${time} — ${reason}`
                : `${props.verb} ${formatDay(day.date)}, ${time}`
            }
            onClick={() =>
              props.onChoose({
                date: day.date,
                windowId: w.id,
                label: time,
              })
            }
          >
            <span>{time}</span>
            {disabled && <span class="dp-win-reason">{reason}</span>}
          </button>
        );
      })}
    </div>
  );
}

interface SelectionInput {
  plan: QuoteRequest['plan'];
  planDays: number;
  selfReturn: boolean;
  // The customer collects the kit at the handoff spot, so the first stop is an appointment there.
  selfPickup?: boolean;
  handoffLabel?: string;
  addOns: QuoteRequest['addOns'];
  // A party rental: the items by SKU. Absent for moving totes.
  party?: PartyItems;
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
  selfPickup = false,
  handoffLabel,
  addOns,
  party,
  active,
  resetKey,
}: SelectionInput) {
  const [days, setDays] = useState<AvailabilityDay[] | null>(null);
  const [loadFailed, setLoadFailed] = useState(false);
  const [reload, setReload] = useState(0);
  const [drop, setDrop] = useState<Choice | null>(null);
  const [pick, setPick] = useState<Choice | null>(null);
  // Party only: the day of the party itself.
  const [partyDate, setPartyDate] = useState<string | null>(null);
  const [hold, setHold] = useState<{ id: string; expiresAt: number } | null>(
    null,
  );
  const [now, setNow] = useState(Date.now());
  const [holding, setHolding] = useState(false);
  const [notice, setNotice] = useState('');
  // Set just before the redirect to checkout, so the release that follows keeps the hold for the booking.
  const keepHold = useRef(false);
  // Bumped whenever the selection is dropped, so a hold request that was in flight across it can tell it is stale.
  const generation = useRef(0);

  const { bigTotes, smallTotes, dollies } = addOns;
  const partyKey = party ? JSON.stringify(party) : '';

  // New addresses, plan, self-return or packs: start over. Dropping the hold releases it (see below).
  useEffect(() => {
    generation.current++;
    setDays(null);
    setDrop(null);
    setPick(null);
    setPartyDate(null);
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
      selfPickup,
      undefined,
      party,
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
  }, [active, selfPickup, bigTotes, smallTotes, dollies, partyKey, reload]);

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
  }, [holdId, plan, bigTotes, smallTotes, dollies, partyKey]);

  // Back from checkout through the browser's back-forward cache the page comes back as it was. The hold now belongs
  // to the form again, so leaving must release it as usual.
  // A layout effect, so the listener is added in the commit itself: a deferred effect can run after a test
  // environment is torn down ("window is not defined").
  useLayoutEffect(() => {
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
        setPartyDate(null);
        setNotice(EXPIRED);
        setReload((r) => r + 1);
      }
    }, TICK_MS);
    return () => clearInterval(timer);
  }, [holdExpiresAt]);

  // A drop-off day needs the server's go-ahead and a feasible pickup within the plan: a Sunday drop's first pickup
  // window is the next Saturday, which may not fit or may be past the plan.
  const pickDays = useMemo(
    () => (days && selfPickup ? collectionDays(days) : days),
    [days, selfPickup],
  );
  const dropOptions = useMemo<DayOption[]>(
    () => dropoffOptions(days ?? [], pickDays ?? [], planDays, selfReturn),
    [days, pickDays, planDays, selfReturn],
  );
  const pickOptions = useMemo(
    () =>
      drop && pickDays
        ? pickupOptions(pickDays, drop.date, planDays, selfReturn)
        : [],
    [pickDays, drop, planDays, selfReturn],
  );
  const anyPickup = pickOptions.some((o) => o.enabled);

  const partyDayOptions = useMemo<DayOption[]>(
    () => (party && days ? partyOptions(days) : []),
    [party, days],
  );
  const partyDeliveries = useMemo(
    () =>
      party && days && partyDate ? partyDeliveryDays(days, partyDate) : [],
    [party, days, partyDate],
  );
  const partyCollections = useMemo(
    () =>
      party && days && partyDate && drop
        ? partyCollectionsFor(days, partyDate, drop.date)
        : [],
    [party, days, partyDate, drop],
  );
  const choosePartyDate = (date: string) => {
    setPartyDate(date);
    setDrop(null);
    setPick(null);
    setNotice('');
  };

  const chooseDrop = (c: Choice) => {
    setDrop(c);
    setPick(null);
    setNotice('');
  };
  // Back to choosing the drop-off day. The pickup depends on it, so it goes too.
  const changeDrop = () => {
    setDrop(null);
    setPick(null);
    setNotice('');
  };
  const clearPick = () => setPick(null);
  const choosePick = (c: Choice) => {
    setPick(c);
    setNotice('');
  };

  // Drops the selection and any hold, and asks for fresh availability.
  const startOver = (message = '') => {
    generation.current++;
    setHold(null);
    setDrop(null);
    setPick(null);
    setPartyDate(null);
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
    const started = generation.current;
    try {
      const h = await createHold({
        ...(party && partyDate
          ? {
              product: 'party' as const,
              items: Object.fromEntries(
                Object.entries(party).filter(([, n]) => n > 0),
              ),
              partyDate,
            }
          : {}),
        dropoffDate: drop.date,
        dropoffWindow: drop.windowId,
        pickupDate: pick.date,
        pickupWindow: pick.windowId,
        plan,
        selfReturn,
        ...(selfPickup ? { selfPickup: true } : {}),
        addOns: party
          ? { bigTotes: 0, smallTotes: 0, dollies: 0 }
          : { bigTotes, smallTotes, dollies },
      });
      if (isStale() || generation.current !== started) {
        releaseHold(h.holdId).catch(() => {});
        return false;
      }
      const expiresAt = Date.parse(h.expiresAt);
      setNow(Date.now());
      setHold({ id: h.holdId, expiresAt });
      track('hold_created', party ? 'party' : undefined);
      return true;
    } catch (err) {
      if (err instanceof RequestError && err.status === 409) {
        setNotice(err.code === 'window_full' ? WINDOW_FULL : TAKEN);
        setDrop(null);
        setPick(null);
        setPartyDate(null);
        setReload((r) => r + 1);
      } else {
        setNotice(HOLD_FAILED);
      }
      return false;
    } finally {
      setHolding(false);
    }
  };

  // The doorstep stops are Delivery and Collection; with self-pickup the first stop is a Pick-up at our spot.
  const summary = drop
    ? `${party && partyDate ? `Party ${formatDay(partyDate)} · ` : ''}${selfPickup ? 'Pick-up' : 'Delivery'} ${formatDay(drop.date)}${selfPickup ? ' · ' : ', '}${drop.label}` +
      (pick
        ? selfReturn
          ? party
            ? ` · Return ${formatDay(pick.date)}, ${pick.label}`
            : ` · Return by ${formatDay(pick.date)}`
          : ` · Collection ${formatDay(pick.date)}, ${pick.label}`
        : '')
    : '';

  return {
    selfReturn,
    selfPickup,
    handoffLabel,
    isParty: Boolean(party),
    partyDate,
    partyDayOptions,
    partyDeliveries,
    partyCollections,
    choosePartyDate,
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
    clearPick,
    changeDrop,
    submit,
    changeDates: () => startOver(),
    holdLost: startOver,
    keepForCheckout: () => {
      keepHold.current = true;
    },
    // Announced once when the hold lands and once when the countdown starts, not on every tick.
    status: hold
      ? hold.expiresAt - now <= COUNTDOWN_MS
        ? `Less than 5 minutes left on your hold (until ${formatClock(hold.expiresAt)}).`
        : `Held for 30 minutes (until ${formatClock(hold.expiresAt)}).`
      : notice,
  };
}

export type DateSelection = ReturnType<typeof useDateSelection>;

// The held trip and when the hold ends. The live countdown only shows in the last 5 minutes, and only then is it a
// timer (which assistive tech does not announce on every tick).
export function HeldSummary({ sel }: { sel: DateSelection }) {
  if (!sel.hold) return null;
  const left = sel.hold.expiresAt - sel.now;
  return (
    <>
      <p class="dp-summary">{sel.summary}</p>
      {left <= COUNTDOWN_MS ? (
        <p class="dp-countdown dp-urgent" role="timer">
          {formatCountdown(left)} left
        </p>
      ) : (
        <p class="dp-held">Held until {formatClock(sel.hold.expiresAt)}</p>
      )}
    </>
  );
}

// The steps' day pickers. Which day's windows are showing is local, and this only renders while the days are loaded
// and no hold is shown, so any restart (reload, hold lost) remounts it fresh.
// What the day pickers need from a selection: the hold-making hook gives it all, and so does the manage page's
// reschedule, which has no hold.
export type DayChoicesSel = Pick<
  DateSelection,
  | 'drop'
  | 'pick'
  | 'summary'
  | 'selfReturn'
  | 'selfPickup'
  | 'handoffLabel'
  | 'dropOptions'
  | 'pickOptions'
  | 'anyPickup'
  | 'chooseDrop'
  | 'choosePick'
  | 'clearPick'
  | 'changeDrop'
>;

export function DayChoices({ sel }: { sel: DayChoicesSel }) {
  const { drop, pick, selfReturn, selfPickup } = sel;
  const [dropDay, setDropDay] = useState<string | null>(drop?.date ?? null);
  const [pickDay, setPickDay] = useState<string | null>(pick?.date ?? null);
  const pickRef = useRef<HTMLDivElement>(null);
  const pickHeadRef = useRef<HTMLHeadingElement>(null);
  const dropHeadRef = useRef<HTMLHeadingElement>(null);
  const prevDrop = useRef(drop?.date);

  // The pickup strip sits right below the collapsed drop-off, so bring it into view when it appears.
  const dropDate = drop?.date;
  useEffect(() => {
    if (dropDate === undefined) return;
    pickRef.current?.scrollIntoView?.({
      behavior: prefersReducedMotion() ? 'auto' : 'smooth',
      block: 'start',
    });
    // The control that was clicked is gone (the strip collapsed, or Change), so focus moves on with the flow.
    if (prevDrop.current === undefined) pickHeadRef.current?.focus();
  }, [dropDate]);

  useEffect(() => {
    if (prevDrop.current !== undefined && dropDate === undefined)
      dropHeadRef.current?.focus();
    prevDrop.current = dropDate;
  }, [dropDate]);

  const dropDayOpt = sel.dropOptions.find((o) => o.day.date === dropDay);
  const pickDayOpt = sel.pickOptions.find((o) => o.day.date === pickDay);

  return (
    <>
      <h2 class="dp-step" tabIndex={-1} ref={dropHeadRef}>
        {selfPickup ? '1. Pick-up' : '1. Delivery day'}
      </h2>
      {selfPickup && (
        <p class="dp-note" id="dp-handoff">
          Pick-up at {sel.handoffLabel || 'our spot'}
        </p>
      )}
      {drop ? (
        <p class="dp-collapsed">
          <span>
            {selfPickup ? 'Pick-up' : 'Delivery'} {formatDay(drop.date)} ·{' '}
            {drop.label}
          </span>
          <button
            type="button"
            class="dp-change"
            aria-label={selfPickup ? 'Change pick-up' : 'Change delivery'}
            onClick={() => {
              sel.changeDrop();
              setPickDay(null);
            }}
          >
            Change
          </button>
        </p>
      ) : sel.dropOptions.length === 0 ? (
        <p class="dp-note">
          {selfPickup
            ? 'No pick-up times are open right now.'
            : 'No delivery days are open right now.'}
        </p>
      ) : (
        <>
          <DayStrip
            id="dp-drop"
            label={selfPickup ? 'Pick-up day' : 'Delivery day'}
            options={sel.dropOptions}
            selected={dropDay}
            onSelect={setDropDay}
          />
          {dropDayOpt?.enabled && (
            <Windows
              day={dropDayOpt.day}
              chosen={drop}
              verb={selfPickup ? 'Pick-up' : 'Delivery'}
              onChoose={sel.chooseDrop}
            />
          )}
        </>
      )}
      {drop && (
        <div ref={pickRef} class="dp-next">
          <h2 class="dp-step" tabIndex={-1} ref={pickHeadRef}>
            2. {selfReturn ? 'Return by' : 'Collection day'}
          </h2>
          {sel.anyPickup ? (
            <>
              <DayStrip
                id="dp-pick"
                label={selfReturn ? 'Return-by day' : 'Collection day'}
                options={sel.pickOptions}
                selected={selfReturn ? (pick?.date ?? null) : pickDay}
                onSelect={(date) => {
                  const opt = sel.pickOptions.find((o) => o.day.date === date);
                  if (!opt) return;
                  if (selfReturn) {
                    // Self-return needs only the day, so the chip is the choice.
                    const w = opt.day.windows[0];
                    sel.choosePick({
                      date,
                      windowId: w.id,
                      label: shortLabel(w.label),
                    });
                    return;
                  }
                  if (pick && pick.date !== date) sel.clearPick();
                  setPickDay(date);
                }}
              />
              {!selfReturn && pickDayOpt?.enabled && (
                <Windows
                  day={pickDayOpt.day}
                  chosen={pick}
                  verb="Collection"
                  onChoose={sel.choosePick}
                />
              )}
            </>
          ) : (
            <p class="dp-note">{noPickups(selfPickup)}</p>
          )}
          {pick && <p class="dp-summary">{sel.summary}</p>}
        </div>
      )}
    </>
  );
}

export type PartyDayChoicesSel = Pick<
  DateSelection,
  | 'partyDate'
  | 'partyDayOptions'
  | 'partyDeliveries'
  | 'partyCollections'
  | 'choosePartyDate'
  | 'drop'
  | 'pick'
  | 'summary'
  | 'selfPickup'
  | 'selfReturn'
  | 'chooseDrop'
  | 'choosePick'
  | 'changeDrop'
>;

// Party step 2: the party day, then a delivery window and a collection window around it.
export function PartyDayChoices({ sel }: { sel: PartyDayChoicesSel }) {
  const { partyDate, drop, pick, selfPickup, selfReturn } = sel;
  const stop = selfPickup ? 'Pick-up' : 'Delivery';
  return (
    <>
      <h2 class="dp-step" tabIndex={-1}>
        1. Party day
      </h2>
      {sel.partyDayOptions.length === 0 ? (
        <p class="dp-note">No party days are open right now.</p>
      ) : (
        <DayStrip
          id="dp-party"
          label="Party day"
          options={sel.partyDayOptions}
          selected={partyDate}
          onSelect={sel.choosePartyDate}
        />
      )}
      {partyDate && (
        <div class="dp-next">
          <h2 class="dp-step" tabIndex={-1}>
            2. {stop} time
          </h2>
          {drop ? (
            <p class="dp-collapsed">
              <span>
                {stop} {formatDay(drop.date)} · {drop.label}
              </span>
              <button
                type="button"
                class="dp-change"
                aria-label={`Change ${stop.toLowerCase()}`}
                onClick={sel.changeDrop}
              >
                Change
              </button>
            </p>
          ) : (
            sel.partyDeliveries.map((day) => (
              <div key={day.date}>
                <p class="dp-day-h">{formatLongDay(day.date)}</p>
                <Windows
                  day={day}
                  chosen={drop}
                  verb={stop}
                  onChoose={sel.chooseDrop}
                />
              </div>
            ))
          )}
        </div>
      )}
      {drop && (
        <div class="dp-next">
          <h2 class="dp-step" tabIndex={-1}>
            3. {selfReturn ? 'Return time' : 'Collection time'}
          </h2>
          {!sel.partyCollections.some((o) => o.enabled) ? (
            <p class="dp-note">
              No {selfReturn ? 'return' : 'collection'} times fit that{' '}
              {stop.toLowerCase()}. Pick another time.
            </p>
          ) : (
            sel.partyCollections
              .filter((o) => o.enabled)
              .map(({ day }) => (
                <div key={day.date}>
                  <p class="dp-day-h">{formatLongDay(day.date)}</p>
                  <Windows
                    day={day}
                    chosen={pick}
                    verb={selfReturn ? 'Return' : 'Collection'}
                    onChoose={sel.choosePick}
                  />
                </div>
              ))
          )}
          {pick && <p class="dp-summary">{sel.summary}</p>}
        </div>
      )}
    </>
  );
}

// Step 2: the strips of days, or the held trip. The hold itself is made by the step's action in the sticky bar.
export function DatePicker({ sel }: { sel: DateSelection }) {
  const { days, hold, status, loadFailed } = sel;
  return (
    <section
      class="dates"
      id="dates"
      aria-label={`${firstStopLabel(sel.selfPickup)} dates`}
    >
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
      {days !== null &&
        !hold &&
        (sel.isParty ? (
          <PartyDayChoices sel={sel} />
        ) : (
          <DayChoices sel={sel} />
        ))}
      {hold && (
        <>
          <HeldSummary sel={sel} />
          <button type="button" class="dp-secondary" onClick={sel.changeDates}>
            Change dates
          </button>
        </>
      )}
      <p
        class={status && !hold ? 'dp-status' : 'sr-only'}
        role="status"
        aria-live="polite"
      >
        {status}
      </p>
    </section>
  );
}
