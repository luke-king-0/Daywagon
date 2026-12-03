import { PARTY_ROWS, TOTE_ROWS } from '../shared/items';
import {
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from 'preact/hooks';
import './DateCalendar.css';
import { firstStopLabel, stopName } from '../shared/wording';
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
} from '../api';
import {
  addDays,
  formatClock,
  formatCountdown,
  formatDay,
  formatLongDay,
  shortLabel,
  todayInNewYork,
} from '../shared/dates';

// The span of days to ask availability for, from today. It is the widest the API accepts (its range limit is 62 days
// inclusive), and the API clamps it to its own lead time and horizon, so the two never need to agree.
const SPAN_DAYS = 61;
const TICK_MS = 1000;
// The hold shows its end time until this little is left, then a live countdown.
const COUNTDOWN_MS = 5 * 60 * 1000;

const TAKEN = 'Availability changed. We kept any choices that are still open.';
const WINDOW_FULL =
  'A time window filled up. We kept any choices that are still open.';
const EXPIRED = 'Your hold ran out. Pick your dates again.';
const HOLD_FAILED =
  "We couldn't hold those dates right now. Try again in a moment.";
const noPickups = (selfPickup?: boolean) =>
  `No collection days fit this plan. Try the 2-week plan or another ${stopName(selfPickup)} day.`;
const LOAD_FAILED =
  "We couldn't load open dates right now. Try again in a moment.";

type AdjustParty = (limits: Record<string, number>) => void;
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
// the need fits on every day drop..P-1, pickupFits holds on P (including the cleaning buffer),
// and a collection or return window is open on P.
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
    const windowOpen = hasOpenWindow(day);
    const enabled = fitsSoFar && day.pickupFits && windowOpen;
    if (!enabled && windowOpen && !day.blocked) {
      const limits = { ...day.pickupShortages };
      for (let i = 0; i < k; i++) {
        for (const [sku, count] of Object.entries(
          byDate.get(addDays(drop, i))?.shortages ?? {},
        )) {
          limits[sku] = Math.min(limits[sku] ?? count, count);
        }
      }
      if (Object.keys(limits).length) {
        out.push({ day: { ...day, shortages: limits }, enabled });
        continue;
      }
    }
    out.push({ day, enabled });
  }
  return out;
}

// The drop-off days with windows. One is enabled when the server allows it, a window is open, and a pickup fits within the plan.
export function dropoffOptions(
  days: AvailabilityDay[],
  pickDays: AvailabilityDay[],
  planDays: number,
): DayOption[] {
  return days
    .filter((d) => d.windows.length > 0)
    .map((day) => ({
      day,
      enabled:
        day.available &&
        hasOpenWindow(day) &&
        pickupOptions(pickDays, day.date, planDays).some((o) => o.enabled),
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

function inboundDays(
  days: AvailabilityDay[],
  selfPickup: boolean,
  selfReturn: boolean,
) {
  const inbound = selfPickup ? collectionDays(days) : days;
  if (!selfReturn) return inbound;
  return inbound.map((d) => ({ ...d, windows: d.returnWindows ?? [] }));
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
        ? day.windows.filter(
            (w) => w.endMinute !== undefined && w.endMinute <= 12 * 60,
          )
        : day.windows;
    return windows.length > 0 ? [{ ...day, windows }] : [];
  });
}

// The collection or handoff-return days for a party, with the windows each offers. Self-pickup availability already
// carries the handoff appointment schedule in each day's windows, so both modes read `days` directly.
export function partyCollectionDays(
  days: AvailabilityDay[],
  party: string,
  selfReturn = false,
): AvailabilityDay[] {
  const byDate = new Map(days.map((d) => [d.date, d]));
  const dates = [addDays(party, 1)];
  if (weekdayOf(party) === SAT) dates.push(addDays(party, 2));
  return dates.flatMap((date) => {
    const day = byDate.get(date);
    if (!day) return [];
    const windows = selfReturn ? (day.returnWindows ?? []) : day.windows;
    return windows.length > 0 ? [{ ...day, windows }] : [];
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
  selfReturn = false,
): DayOption[] {
  return partyCollectionDays(days, party, selfReturn).map((day) => ({
    day,
    enabled: partyFeasible(days, drop, day.date) && hasOpenWindow(day),
  }));
}

// The Friday, Saturday and Sunday party dates, enabled when some delivery window and collection/return window fit.
export function partyOptions(
  days: AvailabilityDay[],
  selfReturn = false,
): DayOption[] {
  return days
    .filter((d) => [FRI, SAT, SUN].includes(weekdayOf(d.date)))
    .map((day) => {
      const enabled = partyDeliveryDays(days, day.date).some(
        (dd) =>
          dd.windows.some((w) => w.available !== false) &&
          partyCollectionsFor(days, day.date, dd.date, selfReturn).some(
            (o) => o.enabled,
          ),
      );
      return { day, enabled };
    });
}

const WEEKDAYS = [
  ['Sun', 'Sunday'],
  ['Mon', 'Monday'],
  ['Tue', 'Tuesday'],
  ['Wed', 'Wednesday'],
  ['Thu', 'Thursday'],
  ['Fri', 'Friday'],
  ['Sat', 'Saturday'],
];
const CALENDAR_STEP: Record<string, number> = {
  ArrowLeft: -1,
  ArrowRight: 1,
  ArrowUp: -7,
  ArrowDown: 7,
};
const MONTH_FORMAT = new Intl.DateTimeFormat('en-US', {
  month: 'long',
  year: 'numeric',
  timeZone: 'UTC',
});

const monthStart = (date: string) => date.slice(0, 7) + '-01';
const nextMonth = (month: string) => monthStart(addDays(month, 32));

// Keep date arithmetic on calendar dates so DST and the browser's time zone cannot shift a cell.
export function DayCalendar(props: {
  adjustParty?: AdjustParty;
  label: string;
  options: DayOption[];
  selected: string | null;
  suggested?: string;
  previousHandoff?: { date: string; label: string };
  onSelect: (date: string) => void;
}) {
  const { options, selected, suggested } = props;
  const [inspect, setInspect] = useState('');
  const first = options[0]?.day.date ?? todayInNewYork();
  const last = options.at(-1)?.day.date ?? first;
  const firstMonth = monthStart(first);
  const lastMonth = monthStart(last);
  const [view, setView] = useState(() =>
    monthStart(
      selected ??
        suggested ??
        options.find((o) => o.enabled)?.day.date ??
        first,
    ),
  );
  const month =
    view < firstMonth ? firstMonth : view > lastMonth ? lastMonth : view;
  const end = nextMonth(month);
  const start = props.previousHandoff?.date;
  const finish =
    selected &&
    options.some((option) => option.enabled && option.day.date === selected)
      ? selected
      : suggested;
  const showRange =
    start && finish && start >= month && start < finish && finish < end;
  const title = MONTH_FORMAT.format(new Date(month + 'T12:00:00Z'));
  const optionsByDate = new Map(
    options.map((option) => [option.day.date, option]),
  );
  const dates: string[] = [];
  for (
    let date = addDays(month, -weekdayOf(month));
    date < end || dates.length % 7 !== 0;
    date = addDays(date, 1)
  ) {
    dates.push(date);
  }

  const detail = inspect.startsWith(month.slice(0, 7))
    ? optionsByDate.get(inspect)
    : undefined;
  const limits =
    detail && !detail.enabled && !detail.day.blocked
      ? detail.day.shortages
      : undefined;
  const shortageCopy =
    limits &&
    [...PARTY_ROWS, ...TOTE_ROWS]
      .filter(({ key }) => key in limits)
      .map(
        ({ key, one, many }) =>
          `${limits[key]} ${limits[key] === 1 ? one : many}`,
      )
      .join(', ');
  const shortcut = suggested ?? options.find((o) => o.enabled)?.day.date;
  const daysRef = useRef<HTMLDivElement>(null);
  const focusDay = useRef<string | null>(null);
  useLayoutEffect(() => {
    if (!focusDay.current) return;
    daysRef.current
      ?.querySelector<HTMLButtonElement>(`[data-date="${focusDay.current}"]`)
      ?.focus();
    focusDay.current = null;
  }, [month]);

  const moveFocus = (date: string, key: string): boolean => {
    const step: number | undefined = CALENDAR_STEP[key];
    if (!step) return false;
    let target = addDays(date, step);
    while (
      target >= first &&
      target <= last &&
      !optionsByDate.get(target)?.enabled
    ) {
      target = addDays(target, step);
    }
    if (target >= first && target <= last) {
      if (monthStart(target) === month) {
        daysRef.current
          ?.querySelector<HTMLButtonElement>(`[data-date="${target}"]`)
          ?.focus();
      } else {
        focusDay.current = target;
        setView(monthStart(target));
      }
    }
    return true;
  };

  return (
    <div class="dc">
      {shortcut && (
        <button
          type="button"
          class="dc-shortcut"
          onClick={() => {
            setView(monthStart(shortcut));
            props.onSelect(shortcut);
          }}
        >
          {suggested ? 'Use suggested date' : 'First available'} ·{' '}
          {formatDay(shortcut)}
        </button>
      )}
      <div class="dc-nav">
        <button
          type="button"
          aria-label={`Previous month for ${props.label.toLowerCase()}`}
          aria-disabled={month === firstMonth}
          onClick={() => {
            if (month > firstMonth) setView(monthStart(addDays(month, -1)));
          }}
        >
          <span aria-hidden="true">‹</span>
        </button>
        <p class="dc-month" aria-live="polite">
          {title}
        </p>
        <button
          type="button"
          aria-label={`Next month for ${props.label.toLowerCase()}`}
          aria-disabled={month === lastMonth}
          onClick={() => {
            if (month < lastMonth) setView(end);
          }}
        >
          <span aria-hidden="true">›</span>
        </button>
      </div>
      <div class="dc-grid" role="group" aria-label={props.label} ref={daysRef}>
        {WEEKDAYS.map(([abbr, full]) => (
          <span key={full} class="dc-weekday">
            <span aria-hidden="true">{abbr}</span>
            <span class="sr-only">{full}</span>
          </span>
        ))}
        {dates.map((date) => {
          if (date < month || date >= end)
            return <span key={date} aria-hidden="true" />;
          const option = optionsByDate.get(date);
          let range: 'start' | 'middle' | 'end' | undefined;
          if (showRange && date >= start && date <= finish) {
            if (date === start) range = 'start';
            else if (date === finish) range = 'end';
            else range = 'middle';
          }
          const number = Number(date.slice(-2));
          if (!option)
            return (
              <span key={date} class="dc-day dc-off" data-range={range}>
                <span aria-hidden="true">{number}</span>
                {props.previousHandoff?.date === date && (
                  <small class="dc-reason">{props.previousHandoff.label}</small>
                )}
                <span class="sr-only">{formatLongDay(date)}, not offered</span>
              </span>
            );
          const on = selected === date && option.enabled;
          const reason = option.enabled ? '' : unavailableText(option.day);
          return (
            <button
              type="button"
              key={date}
              data-date={date}
              data-range={range}
              data-suggested={suggested === date || undefined}
              class="dc-day"
              disabled={
                !option.enabled && (!option.day.shortages || option.day.blocked)
              }
              aria-pressed={on}
              onClick={() => {
                if (option.enabled) {
                  setInspect('');
                  props.onSelect(date);
                } else setInspect(date);
              }}
              onKeyDown={(e) => {
                if (moveFocus(date, e.key)) e.preventDefault();
              }}
            >
              <span aria-hidden="true">{number}</span>
              <span class="sr-only">
                {formatLongDay(date)}
                {reason ? ` ${reason}` : ''}
              </span>
              {reason && (
                <span class="dc-reason" aria-hidden="true">
                  {option.day.shortages && !option.day.blocked
                    ? 'Low stock'
                    : reason === 'Unavailable'
                      ? 'Closed'
                      : reason}
                </span>
              )}
            </button>
          );
        })}
      </div>
      {limits && (
        <div role="status" class="dp-note">
          Available{' '}
          {props.label.toLowerCase().includes('collection') ||
          props.label.toLowerCase().includes('return')
            ? 'for a rental ending'
            : 'on'}{' '}
          {formatLongDay(inspect)}: {shortageCopy}. Choose another day
          {props.adjustParty ? ' or adjust your equipment.' : '.'}
          {props.adjustParty && (
            <button type="button" onClick={() => props.adjustParty?.(limits)}>
              Use {shortageCopy}
            </button>
          )}
        </div>
      )}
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
  const heading = useRef<HTMLParagraphElement>(null);
  useEffect(() => {
    heading.current?.focus({ preventScroll: true });
    const bounds = heading.current?.getBoundingClientRect();
    if (bounds && bounds.top > window.innerHeight - 110)
      heading.current?.scrollIntoView?.({ block: 'center' });
  }, [day.date]);
  return (
    <div class="dp-windows" role="group" aria-label={formatLongDay(day.date)}>
      <p ref={heading} tabIndex={-1} class="dp-time-heading" aria-live="polite">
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

type TripDraft = {
  partyDate: string | null;
  dropDay: string | null;
  pickDay: string | null;
  drop: Choice | null;
  pick: Choice | null;
};

const EMPTY_TRIP: TripDraft = {
  partyDate: null,
  dropDay: null,
  pickDay: null,
  drop: null,
  pick: null,
};

type TripRules = {
  planDays: number;
  selfPickup?: boolean;
  selfReturn: boolean;
  isParty: boolean;
};

const openDay = (options: DayOption[], date: string | null) =>
  options.find((o) => o.enabled && o.day.date === date)?.day;

function stillOpen(
  choice: Choice | null,
  day: AvailabilityDay | undefined,
): Choice | null {
  if (!day || !choice) return null;
  const w = day.windows.find(
    (w) => w.id === choice.windowId && w.available !== false,
  );
  return w ? { ...choice, label: shortLabel(w.label) } : null;
}

function partyDeliveryChoices(
  days: AvailabilityDay[],
  partyDate: string,
  selfReturn: boolean,
) {
  return partyDeliveryDays(days, partyDate).filter((d) =>
    partyCollectionsFor(days, partyDate, d.date, selfReturn).some(
      (o) => o.enabled,
    ),
  );
}

// A failed save does not identify which stop or day changed. Revalidate each choice against
// the fresh response, preserving a usable date even if its specific window no longer fits.
function reconcileTrip(
  draft: TripDraft,
  days: AvailabilityDay[],
  rules: TripRules,
): TripDraft {
  const { isParty, planDays, selfPickup, selfReturn } = rules;
  if (!draft.dropDay && !draft.partyDate) return draft;
  if (isParty) {
    const partyDate = draft.partyDate;
    if (!partyDate || !openDay(partyOptions(days, selfReturn), partyDate))
      return EMPTY_TRIP;
    const date = draft.dropDay;
    const delivery = partyDeliveryChoices(days, partyDate, selfReturn).find(
      (d) => d.date === date && hasOpenWindow(d),
    );
    const drop = stillOpen(draft.drop, delivery);
    const pick = stillOpen(
      draft.pick,
      delivery &&
        openDay(
          partyCollectionsFor(days, partyDate, delivery.date, selfReturn),
          draft.pickDay,
        ),
    );
    return {
      partyDate,
      dropDay: delivery?.date ?? null,
      pickDay: pick?.date ?? null,
      drop,
      pick,
    };
  }
  const pickDays = inboundDays(days, selfPickup === true, selfReturn);
  const delivery = openDay(
    dropoffOptions(days, pickDays, planDays),
    draft.dropDay,
  );
  if (!delivery) return EMPTY_TRIP;
  const collection = openDay(
    pickupOptions(pickDays, delivery.date, planDays),
    draft.pickDay,
  );
  const pick = stillOpen(draft.pick, collection);
  return {
    partyDate: null,
    dropDay: delivery.date,
    pickDay: collection?.date ?? null,
    drop: stillOpen(draft.drop, delivery),
    pick,
  };
}

// Booking and rescheduling share both the visible date choices and reconciliation rules.
export function useTripChoices(
  days: AvailabilityDay[] | null,
  rules: TripRules,
) {
  const { isParty, planDays, selfPickup, selfReturn } = rules;
  const [draft, setDraft] = useState(EMPTY_TRIP);
  const { drop, partyDate } = draft;
  // A retained collection is not a complete trip until the replacement delivery time is chosen.
  const pick = drop ? draft.pick : null;
  const pickDays = useMemo(
    () => days && inboundDays(days, selfPickup === true, selfReturn),
    [days, selfPickup, selfReturn],
  );
  const dropOptions = useMemo(
    () =>
      !isParty && days && pickDays
        ? dropoffOptions(days, pickDays, planDays)
        : [],
    [isParty, days, pickDays, planDays],
  );
  const pickOptions = useMemo(
    () =>
      !isParty && drop && pickDays
        ? pickupOptions(pickDays, drop.date, planDays)
        : [],
    [isParty, pickDays, drop, planDays],
  );
  const partyDayOptions = useMemo(
    () => (isParty && days ? partyOptions(days, selfReturn) : []),
    [isParty, days, selfReturn],
  );
  const partyDeliveries = useMemo(
    () =>
      isParty && days && partyDate
        ? partyDeliveryChoices(days, partyDate, selfReturn)
        : [],
    [isParty, days, partyDate, selfReturn],
  );
  const partyCollections = useMemo(
    () =>
      isParty && days && partyDate && drop
        ? partyCollectionsFor(days, partyDate, drop.date, selfReturn)
        : [],
    [isParty, days, partyDate, drop, selfReturn],
  );

  return {
    ...draft,
    pick,
    planDays,
    dropOptions,
    pickOptions,
    anyPickup: pickOptions.some((o) => o.enabled),
    partyDayOptions,
    partyDeliveries,
    partyCollections,
    resetChoices: () => setDraft(EMPTY_TRIP),
    revalidateChoices: (fresh: AvailabilityDay[]) =>
      setDraft((d) => reconcileTrip(d, fresh, rules)),
    choosePartyDate: (date: string) =>
      setDraft((d) =>
        d.partyDate === date ? d : { ...EMPTY_TRIP, partyDate: date },
      ),
    chooseDropDay: (date: string) =>
      setDraft((d) =>
        d.dropDay === date ? d : { ...EMPTY_TRIP, dropDay: date },
      ),
    chooseDrop: (choice: Choice) =>
      setDraft((d) => ({
        ...d,
        dropDay: choice.date,
        drop: choice,
        pickDay: d.dropDay === choice.date ? d.pickDay : null,
        pick: d.dropDay === choice.date ? d.pick : null,
      })),
    changeDrop: () =>
      setDraft((d) => ({ ...d, drop: null, pick: null, pickDay: null })),
    choosePickDay: (date: string) =>
      setDraft((d) =>
        d.pickDay === date ? d : { ...d, pickDay: date, pick: null },
      ),
    choosePick: (choice: Choice) =>
      setDraft((d) => ({ ...d, pickDay: choice.date, pick: choice })),
  };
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
// TODO: When changing rescheduling, separate shared date choices from storefront hold ownership.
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
  const trip = useTripChoices(days, {
    planDays,
    selfPickup,
    selfReturn,
    isParty: Boolean(party),
  });
  const { partyDate, drop, pick } = trip;
  const holdContext = JSON.stringify([resetKey, plan, planDays]);
  const [savedHold, setHold] = useState<{
    id: string;
    expiresAt: number;
    context: string;
  } | null>(null);
  const hold = savedHold?.context === holdContext ? savedHold : null;
  const [now, setNow] = useState(Date.now());
  const [holding, setHolding] = useState(false);
  const [notice, setNotice] = useState('');
  // Set just before the redirect to checkout, so the release that follows keeps the hold for the booking.
  const keepHold = useRef(false);
  const releasing = useRef<Promise<void> | null>(null);
  // Bumped whenever the selection is dropped, so a hold request that was in flight across it can tell it is stale.
  const generation = useRef(0);

  const { bigTotes, smallTotes, dollies } = addOns;
  const partyKey = party ? JSON.stringify(party) : '';

  // New addresses, plan, self-return or packs: start over. Dropping the hold releases it (see below).
  useEffect(() => {
    generation.current++;
    setDays(null);
    trip.resetChoices();
    setHold(null);
    setNotice('');
  }, [resetKey, plan, planDays]);

  useEffect(() => {
    // Public availability excludes this customer's held stock. Keep the held choices until release.
    if (!active || hold) return;
    // Fresh data on every entry (and retry): never show the last list or error as live while this loads.
    setDays(null);
    setLoadFailed(false);
    const ctrl = new AbortController();
    void (async () => {
      // Otherwise the request can see this customer's old hold as another renter.
      await releasing.current;
      if (ctrl.signal.aborted) return;
      const from = todayInNewYork();
      try {
        const d = await getAvailability(
          from,
          addDays(from, SPAN_DAYS),
          { bigTotes, smallTotes, dollies },
          ctrl.signal,
          selfPickup,
          undefined,
          party,
        );
        if (ctrl.signal.aborted) return;
        trip.revalidateChoices(d);
        setDays(d);
        setLoadFailed(false);
      } catch {
        if (!ctrl.signal.aborted) setLoadFailed(true);
      }
    })();
    return () => ctrl.abort();
  }, [
    active,
    hold,
    selfPickup,
    selfReturn,
    planDays,
    bigTotes,
    smallTotes,
    dollies,
    partyKey,
    resetKey,
    reload,
  ]);

  // Give the stock back when the hold is dropped (Change dates, expiry, leaving for the quote), or the plan or packs
  // change. The cleanup runs before the next availability request on this page. A failed release leaves the
  // hold to expire on the server. After redirecting to checkout the hold belongs to the booking.
  const holdId = hold?.id;
  useLayoutEffect(() => {
    if (holdId === undefined) return;
    return () => {
      if (keepHold.current) return;
      releasing.current = releaseHold(holdId).catch(() => {});
    };
  }, [holdId]);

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
        setDays(null);
        setNotice(EXPIRED);
        setReload((r) => r + 1);
      }
    }, TICK_MS);
    return () => clearInterval(timer);
  }, [holdExpiresAt]);

  // Releases any local hold before loading current availability. An explicit Change dates
  // starts a new selection, while a failed hold attempt preserves usable choices.
  const refreshDates = (message = '', reset = false) => {
    generation.current++;
    setHold(null);
    setDays(null);
    if (reset) trip.resetChoices();
    setNotice(message);
    setReload((r) => r + 1);
  };

  // True when the dates are held. If the page has moved on by the time the hold lands (isStale), the new hold is
  // released at once instead of kept.
  const submit = async (
    isStale: () => boolean = () => false,
  ): Promise<boolean> => {
    if (!days || !drop || !pick || holding) return false;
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
        releasing.current = releaseHold(h.holdId).catch(() => {});
        return false;
      }
      const expiresAt = Date.parse(h.expiresAt);
      setNow(Date.now());
      setHold({ id: h.holdId, expiresAt, context: holdContext });
      track('hold_created', party ? 'party' : undefined);
      return true;
    } catch (err) {
      if (isStale() || generation.current !== started) return false;
      if (err instanceof RequestError && err.status === 409) {
        refreshDates(err.code === 'window_full' ? WINDOW_FULL : TAKEN);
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
    ? `${party && partyDate ? `Party ${formatDay(partyDate)} · ` : ''}${firstStopLabel(selfPickup)} ${formatDay(drop.date)}${selfPickup ? ' · ' : ', '}${drop.label}` +
      (pick
        ? selfReturn
          ? ` · Return ${formatDay(pick.date)}, ${pick.label}`
          : ` · Collection ${formatDay(pick.date)}, ${pick.label}`
        : '')
    : '';

  return {
    selfReturn,
    selfPickup,
    handoffLabel,
    isParty: Boolean(party),
    ...trip,
    days,
    loadFailed,
    retryLoad: () => setReload((r) => r + 1),
    hold,
    now,
    holding,
    notice,
    summary,
    canHold: days !== null && drop !== null && pick !== null && !holding,
    choosePartyDate: (date: string) => {
      trip.choosePartyDate(date);
      setNotice('');
    },
    chooseDropDay: (date: string) => {
      trip.chooseDropDay(date);
      setNotice('');
    },
    chooseDrop: (c: Choice) => {
      trip.chooseDrop(c);
      setNotice('');
    },
    choosePickDay: (date: string) => {
      trip.choosePickDay(date);
      setNotice('');
    },
    choosePick: (c: Choice) => {
      trip.choosePick(c);
      setNotice('');
    },
    changeDrop: () => {
      trip.changeDrop();
      setNotice('');
    },
    submit,
    changeDates: () => refreshDates('', true),
    holdLost: refreshDates,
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

// What the day pickers need from a selection: the hold-making hook gives it all, and so does the manage page's
// reschedule, which has no hold.
export type DayChoicesSel = Pick<
  DateSelection,
  | 'drop'
  | 'pick'
  | 'planDays'
  | 'selfReturn'
  | 'selfPickup'
  | 'handoffLabel'
  | 'summary'
  | 'dropOptions'
  | 'pickOptions'
  | 'anyPickup'
  | 'chooseDrop'
  | 'choosePick'
  | 'dropDay'
  | 'pickDay'
  | 'chooseDropDay'
  | 'choosePickDay'
  | 'changeDrop'
>;

function scheduledRental(start: string, end: string, planDays: number) {
  const days = (Date.parse(end) - Date.parse(start)) / 86_400_000;
  const duration = `${days} ${days === 1 ? 'day' : 'days'}`;
  const warning =
    days < planDays
      ? ` Your plan covers up to ${planDays} days. The plan price stays the same.`
      : '';
  return `Scheduled rental: ${duration}.${warning}`;
}

export function DayChoices({
  sel,
  showSummary = true,
}: {
  sel: DayChoicesSel;
  showSummary?: boolean;
}) {
  const { drop, dropDay, pick, pickDay, selfReturn, selfPickup } = sel;
  const pickHeadRef = useRef<HTMLHeadingElement>(null);
  const dropHeadRef = useRef<HTMLHeadingElement>(null);
  const prevDrop = useRef(drop?.date);

  // Preserve scroll position when the delivery control collapses.
  const dropDate = drop?.date;
  useEffect(() => {
    if (dropDate === undefined || prevDrop.current !== undefined) return;
    pickHeadRef.current?.focus({ preventScroll: true });
  }, [dropDate]);

  useEffect(() => {
    if (prevDrop.current !== undefined && dropDate === undefined)
      dropHeadRef.current?.focus();
    prevDrop.current = dropDate;
  }, [dropDate]);

  const dropDayOpt = sel.dropOptions.find((o) => o.day.date === dropDay);
  const pickDayOpt = sel.pickOptions.find((o) => o.day.date === pickDay);
  const suggested = sel.pickOptions.filter((o) => o.enabled).at(-1)?.day.date;
  let rentalNote = '';
  if (drop && suggested) {
    const selected = pickDayOpt?.enabled ? pickDayOpt.day.date : undefined;
    // The plan counts calendar days between handoffs, not hours between time windows.
    const days =
      (Date.parse(selected ?? suggested) - Date.parse(drop.date)) / 86_400_000;
    const duration = `${days} ${days === 1 ? 'day' : 'days'}`;
    const shorter = days < sel.planDays;
    if (selected) {
      rentalNote = scheduledRental(drop.date, selected, sel.planDays);
    } else {
      const stop = selfReturn ? 'return date' : 'collection';
      rentalNote = `Suggested ${stop}: ${formatDay(suggested)}. `;
      rentalNote += shorter
        ? `The longest stay available on this start date is ${duration}. Your plan covers up to ${sel.planDays} days. Try a different start date for the full length.`
        : `This gives you the full ${duration}.`;
    }
  }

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
            {firstStopLabel(selfPickup)} {formatDay(drop.date)} · {drop.label}
          </span>
          <button
            type="button"
            class="dp-change"
            aria-label={selfPickup ? 'Change pick-up' : 'Change delivery'}
            onClick={sel.changeDrop}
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
          <DayCalendar
            label={selfPickup ? 'Pick-up day' : 'Delivery day'}
            options={sel.dropOptions}
            selected={dropDay}
            onSelect={sel.chooseDropDay}
          />
          {dropDayOpt?.enabled && (
            <Windows
              day={dropDayOpt.day}
              chosen={drop}
              verb={firstStopLabel(selfPickup)}
              onChoose={sel.chooseDrop}
            />
          )}
        </>
      )}
      {drop && (
        <div class="dp-next">
          <h2 class="dp-step" tabIndex={-1} ref={pickHeadRef}>
            2. {selfReturn ? 'Return day' : 'Collection day'}
          </h2>
          {sel.anyPickup ? (
            <>
              {rentalNote && (
                <p class="dp-note" aria-live="polite">
                  {rentalNote}
                </p>
              )}
              <DayCalendar
                label={selfReturn ? 'Return day' : 'Collection day'}
                options={sel.pickOptions}
                selected={pickDay}
                suggested={suggested}
                previousHandoff={{
                  date: drop.date,
                  label: selfPickup ? 'Pickup' : 'Delivery',
                }}
                onSelect={(date) => {
                  const opt = sel.pickOptions.find((o) => o.day.date === date);
                  if (!opt) return;
                  if (selfReturn) {
                    // The chosen date has one fixed return appointment.
                    const w = opt.day.windows[0];
                    sel.choosePick({
                      date,
                      windowId: w.id,
                      label: shortLabel(w.label),
                    });
                    return;
                  }
                  sel.choosePickDay(date);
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
          {pick && showSummary && <p class="dp-summary">{sel.summary}</p>}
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
export function PartyDayChoices({
  sel,
  adjustParty,
  showSummary = true,
}: {
  sel: PartyDayChoicesSel;
  adjustParty?: AdjustParty;
  showSummary?: boolean;
}) {
  const { partyDate, drop, pick, selfPickup, selfReturn } = sel;
  const stop = selfPickup ? 'Pick-up' : 'Delivery';
  return (
    <>
      <h2 class="dp-step" tabIndex={-1}>
        1. Party day
      </h2>
      <p class="dp-note">
        Party rentals are for Friday, Saturday or Sunday events. {stop} can be
        the day before or the morning of your party.
        {selfReturn ? ' Return' : ' Collection'} is the next day, or Monday for
        a Saturday party, depending on availability.
      </p>
      {sel.partyDayOptions.length === 0 ? (
        <p class="dp-note">No party days are open right now.</p>
      ) : (
        <DayCalendar
          label="Party day"
          adjustParty={adjustParty}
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
                  <Windows
                    day={day}
                    chosen={pick}
                    verb={selfReturn ? 'Return' : 'Collection'}
                    onChoose={sel.choosePick}
                  />
                </div>
              ))
          )}
          {pick && showSummary && <p class="dp-summary">{sel.summary}</p>}
        </div>
      )}
    </>
  );
}

// Step 2: customer calendars or the held trip. The hold itself is made by the step's action in the sticky bar.
function Appointments({
  sel,
  outboundLocation,
  returnLocation,
}: {
  sel: DateSelection;
  outboundLocation?: string;
  returnLocation?: string;
}) {
  const { drop, pick, partyDate, isParty, selfPickup, selfReturn, hold } = sel;
  return (
    <section class="dp-appointments" aria-label="Your schedule">
      <h2>Your schedule</h2>
      <ol role="list">
        <li>
          <strong>{firstStopLabel(selfPickup)}</strong>
          {drop ? (
            <>
              <time dateTime={drop.date}>{formatLongDay(drop.date)}</time>
              <span>{drop.label}</span>
            </>
          ) : (
            <span>Not selected yet</span>
          )}
          {outboundLocation && <span>{outboundLocation}</span>}
        </li>
        {partyDate && (
          <li class="dp-event">
            <strong>Party day · event</strong>
            <time dateTime={partyDate}>{formatLongDay(partyDate)}</time>
          </li>
        )}
        <li>
          <strong>{selfReturn ? 'Return' : 'Collection'}</strong>
          {pick ? (
            <>
              <time dateTime={pick.date}>{formatLongDay(pick.date)}</time>
              <span>{pick.label}</span>
            </>
          ) : (
            <span>Not selected yet</span>
          )}
          {returnLocation && <span>{returnLocation}</span>}
        </li>
      </ol>
      {hold && drop && pick && !isParty && (
        <p>{scheduledRental(drop.date, pick.date, sel.planDays)}</p>
      )}
    </section>
  );
}

export function DatePicker({
  sel,
  adjustParty,
  outboundLocation,
  returnLocation,
}: {
  sel: DateSelection;
  adjustParty?: AdjustParty;
  outboundLocation?: string;
  returnLocation?: string;
}) {
  const { days, hold, status, loadFailed } = sel;
  return (
    <section
      class="dates"
      id="dates"
      aria-label={`${firstStopLabel(sel.selfPickup)} dates`}
    >
      <p
        class={status && !hold ? 'dp-status' : 'sr-only'}
        role="status"
        aria-live="polite"
      >
        {status}
      </p>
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
      {(days !== null || hold) && (
        <Appointments
          sel={sel}
          outboundLocation={
            outboundLocation ?? (sel.selfPickup ? sel.handoffLabel : undefined)
          }
          returnLocation={
            returnLocation ?? (sel.selfReturn ? sel.handoffLabel : undefined)
          }
        />
      )}
      {days !== null && !hold && (
        <div class="dc-choices" inert={sel.holding}>
          {sel.isParty ? (
            <PartyDayChoices
              sel={sel}
              adjustParty={adjustParty}
              showSummary={false}
            />
          ) : (
            <DayChoices sel={sel} showSummary={false} />
          )}
        </div>
      )}
      {hold && (
        <>
          <HeldSummary sel={sel} />
          <button type="button" class="dp-secondary" onClick={sel.changeDates}>
            Change dates
          </button>
        </>
      )}
    </section>
  );
}
