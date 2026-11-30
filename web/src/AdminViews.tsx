import type { ComponentChildren } from 'preact';
import { useMemo } from 'preact/hooks';
import {
  adminApi,
  type BookingDetail,
  type DayCounts,
  type Stop,
} from './adminApi';
import { LoadState, Title, formatWhen, useAdminData } from './AdminParts';
import { AdminMap } from './AdminMap';
import { addDays, formatDay, formatLongDay } from './dates';
import { formatMoney } from './money';
import type { StopPin } from './map';

export const KIND_LABEL: Record<string, string> = {
  dropoff: 'Drop-off',
  handoff_pickup: 'Pick-up at handoff',
  pickup: 'Pickup',
  self_return: 'Self-return',
};

const STATUS_LABEL: Record<string, string> = {
  confirmed: 'Confirmed',
  pending_review: 'Pending review',
  needs_attention: 'Needs attention',
  pending_payment: 'Pending payment',
};

export function statusLabel(s: string): string {
  return STATUS_LABEL[s] ?? s.replace(/_/g, ' ');
}

function StatusBadge(props: { status: string }) {
  const calm = props.status === 'confirmed';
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

function countsText(d: DayCounts): string {
  const parts: string[] = [];
  if (d.dropoff) parts.push(plural(d.dropoff, 'drop-off'));
  if (d.handoff_pickup) parts.push(plural(d.handoff_pickup, 'handoff pick-up'));
  if (d.pickup) parts.push(plural(d.pickup, 'pickup'));
  if (d.self_return) parts.push(plural(d.self_return, 'self-return'));
  return parts.join(', ');
}

export function AdminHome(props: {
  onExpired: () => void;
  children?: ComponentChildren;
}) {
  const state = useAdminData(() => adminApi.upcoming(14), [], props.onExpired);
  return (
    <div class="step-panel">
      <Title>Next 14 days</Title>
      {props.children}
      <LoadState state={state}>
        <ul class="admin-list">
          {state.data?.days.map((d) => (
            <li key={d.date}>
              <a
                class={
                  d.total === 0 ? 'admin-row admin-row--empty' : 'admin-row'
                }
                href={`#/admin/day/${d.date}`}
                aria-label={`${formatLongDay(d.date)}: ${countsText(d) || 'nothing scheduled'}${d.needsAttention ? ', needs attention' : ''}`}
              >
                <span class="admin-row-day">{formatDay(d.date)}</span>
                <span class="admin-row-counts">
                  {countsText(d) || 'Nothing scheduled'}
                  {d.needsAttention > 0 && (
                    <span class="badge">Needs attention</span>
                  )}
                </span>
              </a>
            </li>
          ))}
        </ul>
      </LoadState>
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

function packsText(p: Stop['packs']): string {
  const parts: string[] = [];
  if (p.bigTotes) parts.push(plural(p.bigTotes, 'big tote'));
  if (p.smallTotes) parts.push(plural(p.smallTotes, 'small tote'));
  if (p.dollies) parts.push(plural(p.dollies, 'dolly', 'dollies'));
  return parts.join(', ') || 'No packs';
}

function StopCard(props: { stop: Stop; n: number | null }) {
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
      <p class="admin-packs">{packsText(stop.packs)}</p>
    </li>
  );
}

const DATE_RE = /^\d{4}-\d{2}-\d{2}$/;

export function AdminDay(props: { date: string; onExpired: () => void }) {
  const valid = DATE_RE.test(props.date);
  const state = useAdminData(
    () => (valid ? adminApi.day(props.date) : Promise.resolve(null)),
    [props.date],
    props.onExpired,
  );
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
      <LoadState state={state}>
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

function Place(props: {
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

function Detail(props: { b: BookingDetail }) {
  const { b } = props;
  const q = b.quote;
  return (
    <>
      <p>
        <StatusBadge status={b.status} />
        {q.needsReview && <span class="badge">Price needs review</span>}
      </p>
      <section class="admin-card">
        <h2 class="admin-window">Trip</h2>
        <dl>
          <Row label="Drop-off">
            {formatDay(b.dropoffDate)}, {b.dropoffWindowLabel}
            {b.selfPickup ? ' (customer picks up)' : ''}
          </Row>
          <Row label="Pickup">
            {formatDay(b.pickupDate)}, {b.pickupWindowLabel}
            {b.selfReturn ? ' (customer returns)' : ''}
          </Row>
          <Row label="Plan">{b.plan}</Row>
          <Row label="Packs">{packsText(b.packs)}</Row>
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
      <section class="admin-card">
        <h2 class="admin-window">Addresses</h2>
        <dl>
          {b.dropoff && <Place label="Drop-off" p={b.dropoff} />}
          {b.pickup && <Place label="Pickup" p={b.pickup} />}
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
      <section class="admin-card">
        <h2 class="admin-window">Quote</h2>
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
          <Row label="Total">
            <strong>{formatMoney(q.totalCents)}</strong>
          </Row>
          <Row label="Deposit">
            {formatMoney(b.depositCents)}
            {b.hasSession ? ' (checkout started)' : ''}
          </Row>
          <Row label="Due later">{formatMoney(b.dueLaterCents)}</Row>
          <Row label="Card saved">{b.cardSaved ? 'Yes' : 'No'}</Row>
        </dl>
      </section>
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
      <LoadState state={state}>
        {state.data && <Detail b={state.data} />}
      </LoadState>
    </div>
  );
}
