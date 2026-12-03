import type { ComponentChildren } from 'preact';
import { CopyButton } from '../shared/CopyButton';
import { useMemo, useState } from 'preact/hooks';
import {
  AdminError,
  adminApi,
  type ActionResult,
  type Block,
  type BookingDetail,
  type DayCounts,
  type HistoryEntry,
  type Stop,
  type TripDates,
} from './adminApi';
import {
  BookingActions,
  shortfalls,
  NoticeBar,
  QuickAction,
  smsLink,
  useAction,
  type Notice,
} from './AdminActions';
import {
  countsText,
  deliveredItemsOf,
  itemsOf,
  PARTY_SKUS,
  isParty,
  rowsFor,
} from '../shared/items';
import { BalanceCard, balanceLabel } from './AdminBalance';
import { LoadState, Title, formatWhen, useAdminData } from './AdminParts';
import { AdminMap } from './AdminMap';
import { absoluteManageUrl } from '../api';
import { addDays, formatDay, formatLongDay, shortLabel } from '../shared/dates';
import { formatMoney } from '../shared/money';
import { dollars } from '../storefront/pricing';
import type { StopPin } from '../shared/map';

export const KIND_LABEL: Record<string, string> = {
  dropoff: 'Delivery',
  handoff_pickup: 'Pick-up at our spot',
  pickup: 'Collection',
  handoff_return: 'Return to our spot',
  self_return: 'Return to our spot',
};

const STATUS_LABEL: Record<string, string> = {
  confirmed: 'Confirmed',
  pending_review: 'Pending review',
  needs_attention: 'Needs attention',
  pending_payment: 'Pending payment',
  awaiting_payment: 'Awaiting payment',
  delivered: 'Delivered',
  collected: 'Collected',
  declined: 'Declined',
  cancelled: 'Cancelled',
};

export function statusLabel(s: string): string {
  return STATUS_LABEL[s] ?? s.replace(/_/g, ' ');
}

function StatusBadge(props: { status: string }) {
  const calm = ['confirmed', 'delivered', 'collected'].includes(props.status);
  return (
    <span class={calm ? 'admin-status admin-status--ok' : 'admin-status'}>
      {statusLabel(props.status)}
    </span>
  );
}

const digits = (phone: string) => phone.replace(/[^\d+]/g, '');

export function directionsUrl(lat: number, lng: number): string {
  return `https://maps.apple.com/?daddr=${lat},${lng}`;
}

function PhoneLinks(props: { phone: string }) {
  const n = digits(props.phone);
  return (
    <span class="admin-contact">
      <a href={`tel:${n}`}>{props.phone}</a>
      <a href={`sms:${n}`}>Text</a>
    </span>
  );
}

function plural(n: number, one: string, many = `${one}s`) {
  return `${n} ${n === 1 ? one : many}`;
}

function dayCountsText(d: DayCounts): string {
  const parts: string[] = [];
  if (d.dropoff) parts.push(plural(d.dropoff, 'delivery', 'deliveries'));
  if (d.handoffPickup)
    parts.push(
      plural(d.handoffPickup, 'pick-up at our spot', 'pick-ups at our spot'),
    );
  if (d.pickup) parts.push(plural(d.pickup, 'collection'));
  if (d.selfReturn)
    parts.push(
      plural(d.selfReturn, 'return to our spot', 'returns to our spot'),
    );
  return parts.join(', ');
}

function DayRow(props: { d: DayCounts; blocked: boolean }) {
  const { d, blocked } = props;
  return (
    <li>
      <a
        class={d.total === 0 ? 'admin-row admin-row--empty' : 'admin-row'}
        href={`#/admin/day/${d.date}`}
      >
        <span class="admin-row-day">{formatDay(d.date)}</span>{' '}
        <span class="admin-row-counts">
          {dayCountsText(d) || 'Nothing scheduled'}
          {d.needsAttention > 0 && (
            <>
              {' '}
              <span class="badge">Needs attention</span>
            </>
          )}
          {blocked && (
            <>
              {' '}
              <span class="badge">Blocked</span>
            </>
          )}
        </span>
      </a>
    </li>
  );
}

export function AdminHome(props: { onExpired: () => void }) {
  const [jumpDate, setJumpDate] = useState('');
  const state = useAdminData(
    async () => {
      // Both reads start together; the blocks default range (90 days) covers the 60-day booking horizon.
      const [up, bl, reminders] = await Promise.allSettled([
        adminApi.upcoming(60),
        adminApi.blocks(),
        adminApi.handoffReminders(),
      ]);
      if (up.status === 'rejected') throw up.reason;
      const blocked = new Set<string>();
      let blocksFailed = false;
      if (bl.status === 'fulfilled') {
        for (const b of bl.value.blocks)
          if (!b.windowId && b.date >= up.value.from && b.date <= up.value.to)
            blocked.add(b.date);
      } else if (bl.reason instanceof AdminError && bl.reason.status === 401) {
        throw bl.reason;
      } else blocksFailed = true;
      if (
        reminders.status === 'rejected' &&
        reminders.reason instanceof AdminError &&
        reminders.reason.status === 401
      ) {
        throw reminders.reason;
      }
      return {
        up: up.value,
        blocked,
        blocksFailed,
        reminders:
          reminders.status === 'fulfilled' ? reminders.value.reminders : null,
      };
    },
    [],
    props.onExpired,
  );
  const allDays = state.data?.up.days ?? [];
  const next14 = allDays.slice(0, 14);
  const laterBooked = allDays.slice(14).filter((d) => d.total > 0);
  function openPickedDate(ev: Event) {
    ev.preventDefault();
    if (!DATE_RE.test(jumpDate)) return;
    location.hash = `#/admin/day/${jumpDate}`;
  }
  return (
    <div class="step-panel">
      <Title>Next 14 days</Title>
      <a class="admin-link" href="#/admin/week">
        Week calendar
      </a>
      {state.data?.reminders === null && (
        <p class="hint" role="status">
          Couldn't check handoff reminders.{' '}
          <button type="button" class="admin-btn" onClick={state.reload}>
            Retry
          </button>
        </p>
      )}
      {Boolean(state.data?.reminders?.length) && (
        <section class="admin-card" aria-labelledby="handoff-reminders">
          <h2 id="handoff-reminders" class="admin-window">
            Handoffs to confirm
          </h2>
          <p class="due">
            Open a booking to mark the handoff if the equipment went out.
          </p>
          <ul class="admin-list">
            {state.data?.reminders?.map((reminder) => (
              <li key={reminder.bookingId}>
                <a href={`#/admin/booking/${reminder.bookingId}`}>
                  {reminder.customerName} · {formatDay(reminder.date)} ·{' '}
                  {reminder.selfPickup ? 'Customer pick-up' : 'Delivery'}
                </a>
              </li>
            ))}
          </ul>
        </section>
      )}
      <form
        class="admin-card admin-jump bf"
        aria-label="Jump to a date"
        onSubmit={openPickedDate}
      >
        <div class="bf-field">
          <label for="admin-jump-date">Jump to date</label>
          <div class="admin-jump-row">
            <input
              id="admin-jump-date"
              type="date"
              value={jumpDate}
              onInput={(e) => setJumpDate((e.target as HTMLInputElement).value)}
            />
            <button
              type="submit"
              class="admin-btn"
              disabled={!DATE_RE.test(jumpDate)}
            >
              Open day
            </button>
          </div>
        </div>
      </form>
      <LoadState state={state}>
        {state.data?.blocksFailed && (
          <p class="hint" role="status">
            Couldn't check blocked dates
          </p>
        )}
        {laterBooked.length > 0 && (
          <p class="admin-later-summary">
            <a href={`#/admin/day/${laterBooked[0].date}`}>
              {plural(laterBooked.length, 'booked day')} after day 14 — next:{' '}
              {formatDay(laterBooked[0].date)}
            </a>
          </p>
        )}
        <ul class="admin-list">
          {next14.map((d) => (
            <DayRow
              key={d.date}
              d={d}
              blocked={state.data?.blocked.has(d.date) ?? false}
            />
          ))}
        </ul>
        <section class="admin-later" aria-label="Later bookings (days 15–60)">
          <h2 class="admin-window">Later bookings (days 15–60)</h2>
          {laterBooked.length === 0 ? (
            <p class="due">Nothing scheduled.</p>
          ) : (
            <ul class="admin-list">
              {laterBooked.map((d) => (
                <DayRow
                  key={d.date}
                  d={d}
                  blocked={state.data?.blocked.has(d.date) ?? false}
                />
              ))}
            </ul>
          )}
        </section>
      </LoadState>
      <a class="admin-link" href="#/admin/blocks">
        Blocked dates
      </a>
      <a class="admin-link" href="#/admin/devices">
        Devices &amp; recovery
      </a>
    </div>
  );
}

interface Group {
  label: string;
  stops: { stop: Stop; n: number | null }[];
}

// Groups the server's order by window label (a new group whenever the label changes) and numbers the doorstep stops.
export function groupStops(stops: Stop[]): Group[] {
  const groups: Group[] = [];
  let n = 0;
  for (const stop of stops) {
    let g = groups[groups.length - 1];
    if (!g || g.label !== stop.windowLabel) {
      g = { label: stop.windowLabel, stops: [] };
      groups.push(g);
    }
    g.stops.push({ stop, n: stop.address ? ++n : null });
  }
  return groups;
}

function StopCard(props: {
  stop: Stop;
  n: number | null;
  busy: boolean;
  run: (
    call: () => Promise<ActionResult>,
    message: (r: ActionResult) => string,
  ) => void;
}) {
  const { stop, n } = props;
  return (
    <li class="admin-stop">
      <div class="admin-stop-head">
        {n !== null && (
          <span class="admin-num" aria-label={`Stop ${n}`}>
            {n}
          </span>
        )}
        <strong>{KIND_LABEL[stop.kind] ?? stop.kind}</strong>
        <StatusBadge status={stop.status} />
        {isParty(stop.product) && <span class="badge">Party</span>}
        {stop.shortDelivery && <span class="badge">Short delivery</span>}
        {(stop.balanceStatus === 'failed' ||
          stop.balanceStatus === 'action_required' ||
          stop.balanceStatus === 'charging') && (
          <span class="badge">Balance: {balanceLabel(stop.balanceStatus)}</span>
        )}
      </div>
      <a class="admin-name" href={`#/admin/booking/${stop.bookingId}`}>
        {stop.customerName}
      </a>
      <PhoneLinks phone={stop.customerPhone} />
      {stop.address && (
        <p class="admin-addr">
          {stop.address.label}{' '}
          <a
            href={directionsUrl(stop.address.lat, stop.address.lng)}
            target="_blank"
            rel="noopener"
          >
            Directions
          </a>
        </p>
      )}
      {stop.handoffLabel && (
        <p class="admin-addr">Handoff: {stop.handoffLabel}</p>
      )}
      <p class="admin-packs">
        {countsText(deliveredItemsOf(stop), stop.product)}
      </p>
      <QuickAction
        bookingId={stop.bookingId}
        revision={stop.revision}
        kind={stop.kind}
        status={stop.status}
        name={stop.customerName}
        packs={deliveredItemsOf(stop)}
        product={stop.product}
        busy={props.busy}
        run={props.run}
      />
    </li>
  );
}

const DATE_RE = /^\d{4}-\d{2}-\d{2}$/;

export function AdminDay(props: { date: string; onExpired: () => void }) {
  const valid = DATE_RE.test(props.date);
  const state = useAdminData(
    async () => {
      if (!valid) return null;
      const [day, bl] = await Promise.allSettled([
        adminApi.day(props.date),
        adminApi.blocks(props.date, props.date),
      ]);
      if (day.status === 'rejected') throw day.reason;
      let blocks: Block[] = [];
      if (bl.status === 'fulfilled') {
        blocks = bl.value.blocks.filter((b) => b.date === props.date);
      } else if (bl.reason instanceof AdminError && bl.reason.status === 401) {
        throw bl.reason;
      }
      return { ...day.value, blocks };
    },
    [props.date],
    props.onExpired,
  );
  const [notice, setNotice] = useState<Notice | null>(null);
  const { busy, run } = useAction(props.onExpired, state.reload, setNotice);
  const groups = useMemo(
    () => groupStops(state.data?.stops ?? []),
    [state.data],
  );
  const pins = useMemo<StopPin[]>(() => {
    const out: StopPin[] = [];
    for (const g of groups)
      for (const { stop, n } of g.stops)
        if (stop.address && n !== null)
          out.push({
            n,
            at: { lat: stop.address.lat, lng: stop.address.lng },
            tone: stop.kind === 'pickup' ? 'pickup' : 'drop',
            label: `${KIND_LABEL[stop.kind] ?? stop.kind}, ${stop.customerName}`,
            href: `#/admin/booking/${stop.bookingId}`,
          });
    return out;
  }, [groups]);

  if (!valid)
    return (
      <div class="step-panel">
        <Title>Day</Title>
        <p class="hint error" role="alert">
          That date isn't valid.
        </p>
        <a class="admin-link" href="#/admin">
          All days
        </a>
      </div>
    );
  return (
    <div class="step-panel">
      <div class="step-nav">
        <a class="step-back" href={`#/admin/day/${addDays(props.date, -1)}`}>
          ← Previous day
        </a>
        <a class="step-back" href={`#/admin/day/${addDays(props.date, 1)}`}>
          Next day →
        </a>
      </div>
      <Title>{formatLongDay(props.date)}</Title>
      <NoticeBar notice={notice} />
      <LoadState state={state}>
        {state.data?.blocks.map((block) => (
          <div
            key={block.windowId ?? 'day'}
            class="admin-warn admin-day-block"
            role="status"
          >
            <span class="badge">Blocked</span>
            <span>
              {block.windowLabel || block.windowId || 'This day'} is blocked for
              new bookings
              {block.reason ? `: ${block.reason}` : '.'}
            </span>
            <a href="#/admin/blocks">Manage blocks</a>
          </div>
        ))}
        {state.data?.windows?.length ? (
          <p class="due">
            Service windows ·{' '}
            {state.data.windows.map((w) => w.label).join(', ')}
          </p>
        ) : null}
        {groups.length === 0 ? (
          <p class="due">No stops this day.</p>
        ) : (
          <>
            {pins.length > 0 && <AdminMap pins={pins} />}
            {groups.map((g) => (
              <section key={g.label} aria-label={g.label}>
                <h2 class="admin-window">{g.label}</h2>
                <ul class="admin-list">
                  {g.stops.map(({ stop, n }) => (
                    <StopCard
                      key={`${stop.bookingId}-${stop.kind}`}
                      stop={stop}
                      n={n}
                      busy={busy}
                      run={run}
                    />
                  ))}
                </ul>
              </section>
            ))}
          </>
        )}
      </LoadState>
      <a class="admin-link" href="#/admin">
        All days
      </a>
    </div>
  );
}

function Row(props: { label: string; children: ComponentChildren }) {
  return (
    <div class="admin-kv">
      <dt>{props.label}</dt>
      <dd>{props.children}</dd>
    </div>
  );
}

function PlaceRow(props: {
  label: string;
  p: { label: string; lat: number; lng: number };
}) {
  return (
    <Row label={props.label}>
      {props.p.label}{' '}
      <a
        href={directionsUrl(props.p.lat, props.p.lng)}
        target="_blank"
        rel="noopener"
      >
        Directions
      </a>
    </Row>
  );
}

const HISTORY_LABEL: Record<string, string> = {
  delivered: 'Marked delivered',
  collected: 'Marked collected',
  declined: 'Declined',
  approved: 'Approved and charged',
  approved_pay_link: 'Approved, pay link made',
  cancelled: 'Cancelled',
  refunded: 'Refund sent',
  refund_failed: 'Refund failed',
  refund_pending: 'Refund pending',
  rescheduled_by_customer: 'Customer changed dates',
  cancelled_by_customer: 'Customer cancelled',
  paid: 'Deposit paid',
  refunded_late: 'Late payment refunded',
  refunded_duplicate: 'Duplicate payment refunded',
};

const HISTORY_REASON_LABEL: Record<string, string> = {
  full_refund: 'Full refund under cancellation policy',
  late_cancel: 'Inside cancellation cutoff',
  no_deposit_paid: 'No deposit was paid',
};

export function historyReason(
  reason: string | undefined,
): { text: string; quoted: boolean } | null {
  if (!reason) return null;
  if (reason in HISTORY_REASON_LABEL)
    return { text: HISTORY_REASON_LABEL[reason], quoted: false };
  return { text: reason, quoted: true };
}

// "Sat Dec 5, 8–11 AM" style is not available (the history keeps window ids), so a trip reads as its two days.
function tripDays(t: TripDates): string {
  return `${formatDay(t.dropoffDate)} to ${formatDay(t.pickupDate)}`;
}

export function historyText(h: HistoryEntry): string {
  const d = h.details ?? {};
  const parts = [HISTORY_LABEL[h.action] ?? statusLabel(h.action)];
  if (d.from && d.to) parts.push(`${tripDays(d.from)} → ${tripDays(d.to)}`);
  if (d.refundCents !== undefined)
    parts.push(
      d.refundCents > 0
        ? `${dollars(d.refundCents)} refund requested`
        : d.reason === 'no_deposit_paid'
          ? 'no deposit paid'
          : 'deposit kept',
    );
  if (d.charged !== undefined) parts.push(dollars(d.charged));
  if (d.refunded !== undefined) parts.push(dollars(d.refunded));
  if (d.counts)
    parts.push(
      `${countsText(d.counts, PARTY_SKUS.some((key) => Object.hasOwn(d.counts!, key)) ? 'party' : undefined)} ${h.action === 'delivered' ? 'left' : 'back'}`,
    );
  if (d.refund !== undefined)
    parts.push(d.refund ? 'deposit refund requested' : 'deposit kept');
  return parts.join(' · ');
}

function History(props: { history: HistoryEntry[] }) {
  // The server lists oldest first.
  const items = [...props.history].reverse();
  return (
    <section class="admin-card">
      <h2 class="admin-window">History</h2>
      {items.length === 0 ? (
        <p class="due">Nothing yet.</p>
      ) : (
        <ol class="admin-history">
          {items.map((h, i) => {
            const reason = historyReason(h.details?.reason);
            return (
              <li key={`${h.at}-${i}`}>
                <span>{historyText(h)}</span>
                {reason && (
                  <span class="admin-reason">
                    {reason.quoted ? `“${reason.text}”` : reason.text}
                  </span>
                )}
                <span class="admin-when">{formatWhen(h.at)}</span>
              </li>
            );
          })}
        </ol>
      )}
    </section>
  );
}

function ManageLink(props: { b: BookingDetail; path: string }) {
  const url = absoluteManageUrl(props.path);
  const first = props.b.contact.name.split(' ')[0] || 'there';
  const settled = ['cancelled', 'collected', 'declined'].includes(
    props.b.status,
  );
  return (
    <section class="admin-card">
      <h2 class="admin-window">Customer manage link</h2>
      <p class="admin-notes admin-url">{url}</p>
      <div class="admin-actions">
        <CopyButton text={url} label="Copy link" />
        <a
          class="admin-btn admin-btn--link"
          href={smsLink(
            props.b.contact.phone,
            `Here's your Daywagon booking link: ${url}`,
          )}
        >
          Text it to the customer
        </a>
      </div>
      <p class="due">
        {settled
          ? `Lets ${first} view their booking details. This booking can no longer be changed or cancelled.`
          : `Lets ${first} change dates or cancel. Their booking phone number is verified before access.`}
      </p>
    </section>
  );
}

function Detail(props: {
  b: BookingDetail;
  busy: boolean;
  run: (
    call: () => Promise<ActionResult>,
    message: (r: ActionResult) => string,
  ) => void;
}) {
  const { b } = props;
  const q = b.quote;
  const depositPaid = b.depositPaid || Boolean(b.depositPaidAt);
  const bal = b.balance;
  const paidCents =
    (depositPaid && !b.refunded ? b.depositCents : 0) +
    (bal?.status === 'paid' && !bal.refunded ? bal.cents : 0);
  const closed = ['cancelled', 'declined', 'expired', 'failed'].includes(
    b.status,
  );
  const rentalSettled = bal?.status === 'paid' || bal?.status === 'none';
  const remainingCents = closed
    ? 0
    : (depositPaid ? 0 : b.depositCents) +
      (rentalSettled ? 0 : (bal?.cents ?? b.dueLaterCents));
  const scheduledDays =
    1 + (Date.parse(b.pickupDate) - Date.parse(b.dropoffDate)) / 86_400_000;
  const hasSavedCard = b.hasSavedCard ?? b.cardSaved;
  return (
    <>
      <p>
        <StatusBadge status={b.status} />
        {q.needsReview && <span class="badge">Price needs review</span>}
        {b.shortDelivery && <span class="badge">Short delivery</span>}
        {b.missingItems && <span class="badge">Items missing</span>}
        {b.refundPending && <span class="badge">Refund pending</span>}
        {b.refundFailed && <span class="badge">Refund failed</span>}
      </p>
      {b.shortDelivery && (
        <p class="admin-warn" role="status">
          <strong>Short delivery.</strong> Fewer items went out (
          {countsText(b.countsOut ?? {}, b.product)}) than ordered (
          {countsText(itemsOf(b), b.product)}).{' '}
          {b.balance?.status === 'none'
            ? 'The original quoted balance is settled. Charge an adjusted balance below if still owed.'
            : b.balance?.status === 'paid'
              ? 'The original balance was already paid.'
              : 'Automatic balance charging is paused. Mark the original balance settled first, then charge an adjusted amount if needed.'}
        </p>
      )}
      <BookingActions b={b} busy={props.busy} run={props.run} />
      <section class="admin-card">
        <h2 class="admin-window">Balance</h2>
        <dl>
          <Row label="Rental total">{formatMoney(q.totalCents)}</Row>
          <Row label="Paid toward rental">
            {formatMoney(paidCents)}
            {depositPaid &&
            paidCents > 0 &&
            remainingCents > 0 &&
            !rentalSettled
              ? ' (deposit)'
              : ''}
          </Row>
          <Row label="Remaining rental balance">
            <strong>{formatMoney(remainingCents)}</strong>
          </Row>
        </dl>
        <details>
          <summary>Rental price and payment details</summary>
          <ul class="admin-lines">
            {q.lines.map((l) => (
              <li key={l.code + l.label}>
                <span>{l.label}</span>
                <span>{formatMoney(l.amountCents)}</span>
              </li>
            ))}
          </ul>
          <dl>
            <Row label="Subtotal">{formatMoney(q.subtotalCents)}</Row>
            <Row label="Tax">{formatMoney(q.taxCents)}</Row>
            <Row label="Deposit">
              {formatMoney(b.depositCents)}
              {depositPaid
                ? ' (paid)'
                : b.hasSession && !hasSavedCard
                  ? ' (checkout started)'
                  : ''}
            </Row>
            <Row label="Card saved">{hasSavedCard ? 'Yes' : 'No'}</Row>
            <Row label="Deposit paid">
              {depositPaid ? formatWhen(b.depositPaidAt) : 'Not paid'}
            </Row>
            {(b.refunded || b.refundFailed) && (
              <Row label="Refunded">
                {b.refunded ? formatWhen(b.refundedAt) : 'No'}
              </Row>
            )}
            {b.refundPending && <Row label="Refund pending">Yes</Row>}
            {b.refundFailed && <Row label="Refund failed">Yes</Row>}
          </dl>
        </details>
        <BalanceCard b={b} busy={props.busy} run={props.run} />
      </section>
      {b.countsReturned && (
        <section class="admin-card">
          <h2 class="admin-window">Collection</h2>
          <dl>
            <Row label="Went out">
              {countsText(b.countsOut ?? itemsOf(b), b.product)}
            </Row>
            <Row label="Came back">
              {countsText(b.countsReturned, b.product)}
            </Row>
          </dl>
          {b.missingItems && (
            <p class="admin-warn">
              <strong>Items are missing.</strong>{' '}
              {b.countsOut &&
                shortfalls(
                  b.countsOut,
                  b.countsReturned,
                  rowsFor(b.product),
                ).join('; ')}
            </p>
          )}
        </section>
      )}
      <section class="admin-card">
        <h2 class="admin-window">Rental dates</h2>
        <dl>
          <Row label={b.selfPickup ? 'Customer pick-up' : 'Delivery'}>
            {formatDay(b.dropoffDate)}, {shortLabel(b.dropoffWindowLabel)}
          </Row>
          {b.selfReturn && !isParty(b.product) && !b.pickupWindowLabel ? (
            <Row label="Customer return by">{formatDay(b.pickupDate)}</Row>
          ) : (
            <Row label={b.selfReturn ? 'Customer return' : 'Collection'}>
              {formatDay(b.pickupDate)}, {shortLabel(b.pickupWindowLabel)}
            </Row>
          )}
          <Row label="Scheduled days">
            {scheduledDays} {scheduledDays === 1 ? 'day' : 'days'} including
            both handoffs
          </Row>
          <Row label="Plan">{b.plan}</Row>
          {isParty(b.product) ? (
            <Row label="Items">{countsText(itemsOf(b), b.product)}</Row>
          ) : (
            <Row label="Packs">{countsText(itemsOf(b))}</Row>
          )}
        </dl>
      </section>
      <section class="admin-card">
        <h2 class="admin-window">Contact</h2>
        <dl>
          <Row label="Name">{b.contact.name}</Row>
          <Row label="Phone">
            <PhoneLinks phone={b.contact.phone} />
          </Row>
          <Row label="Email">
            <a href={`mailto:${b.contact.email}`}>{b.contact.email}</a>
          </Row>
        </dl>
      </section>
      {b.managePath && <ManageLink b={b} path={b.managePath} />}
      <section class="admin-card">
        <h2 class="admin-window">Addresses</h2>
        <dl>
          {b.dropoff && <PlaceRow label="Delivery" p={b.dropoff} />}
          {b.pickup && <PlaceRow label="Collection" p={b.pickup} />}
          {b.handoff && (
            <>
              <Row label="Handoff">{b.handoff.label}</Row>
              <Row label="Handoff address">{b.handoff.address}</Row>
              {b.handoff.instructions && (
                <Row label="Instructions">{b.handoff.instructions}</Row>
              )}
            </>
          )}
        </dl>
      </section>
      <History history={b.history ?? []} />
      <section class="admin-card">
        <h2 class="admin-window">Notes</h2>
        <p class="admin-notes">{b.notes || 'None'}</p>
        <p class="due">Booked {formatWhen(b.createdAt)}</p>
      </section>
    </>
  );
}

export function AdminBooking(props: { id: string; onExpired: () => void }) {
  const state = useAdminData(
    () => adminApi.booking(props.id),
    [props.id],
    props.onExpired,
  );
  const [notice, setNotice] = useState<Notice | null>(null);
  const { busy, run } = useAction(props.onExpired, state.reload, setNotice);
  return (
    <div class="step-panel">
      <div class="step-nav">
        <a
          class="step-back"
          href="#/admin"
          onClick={(e) => {
            if (history.length > 1) {
              e.preventDefault();
              history.back();
            }
          }}
        >
          ← Back
        </a>
      </div>
      <Title>Booking</Title>
      <NoticeBar notice={notice} />
      <LoadState state={state}>
        {state.data && <Detail b={state.data} busy={busy} run={run} />}
      </LoadState>
    </div>
  );
}
