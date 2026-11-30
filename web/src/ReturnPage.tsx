import type { ComponentChildren } from 'preact';
import { useEffect, useRef, useState } from 'preact/hooks';
import {
  absoluteManageUrl,
  ApiError,
  getBooking,
  track,
  type Booking,
} from './api';
import { CopyButton } from './CopyButton';
import { formatDay, shortLabel } from './dates';
import { SiteHeader } from './SiteHeader';

const POLL_MS = 2000;
const POLL_LIMIT_MS = 30_000;

type View =
  | { kind: 'waiting' }
  | { kind: 'booking'; booking: Booking }
  | { kind: 'slow' }
  | { kind: 'missing' };

const SETTLED = [
  'confirmed',
  'pending_review',
  'needs_attention',
  'expired',
  'failed',
  'delivered',
  'collected',
  'declined',
  'cancelled',
];

// The last stop. A self-return has only a return-by day (its window is a placeholder); a doorstep pickup keeps its
// window. The doorstep stop is always called a collection.
function LastStop({ b }: { b: Booking }) {
  if (b.selfReturn)
    return <li class="route-stop">Return by: {formatDay(b.pickupDate)}</li>;
  return (
    <li class="route-stop" data-route-tone="pickup">
      Collection: {formatDay(b.pickupDate)}, {shortLabel(b.pickupWindowLabel)}
    </li>
  );
}

function Trip({ b }: { b: Booking }) {
  return (
    <>
      <ul class="rp-trip route-rail" aria-label="Booking stops">
        <li
          class="route-stop"
          data-route-tone={b.selfPickup ? undefined : 'drop'}
        >
          {b.selfPickup ? 'Pick-up' : 'Delivery'}: {formatDay(b.dropoffDate)},{' '}
          {shortLabel(b.dropoffWindowLabel)}
        </li>
        <LastStop b={b} />
      </ul>
      {b.selfPickup && (
        <div class="rp-handoff">
          <p>
            <strong>{b.handoffLabel}</strong>
          </p>
          {b.handoffAddress && <p>{b.handoffAddress}</p>}
          {b.handoffInstructions && <p>{b.handoffInstructions}</p>}
        </div>
      )}
    </>
  );
}

// The private link back to this booking, shown while the server still hands it out on the booking id.
function ManageCard({ path }: { path: string }) {
  const url = absoluteManageUrl(path);
  return (
    <section class="rp-manage" aria-labelledby="rp-manage-h">
      <h2 id="rp-manage-h">Manage your booking</h2>
      <p>Save this link to change dates or cancel later.</p>
      <p class="rp-manage-url">{url}</p>
      <div class="rp-manage-actions">
        <CopyButton
          text={url}
          label="Copy"
          buttonClass="rp-btn rp-btn--primary"
          noteClass="rp-copied"
        />
        <a class="rp-btn" href={path}>
          Open
        </a>
      </div>
      <p class="rp-manage-hint">
        Bookmark it or text it to yourself. Anyone with this link can manage
        your booking, so keep it private.
      </p>
    </section>
  );
}

function Home() {
  return (
    <a class="rp-link" href="/">
      Back to ReadyBorrow
    </a>
  );
}

function Shell(props: {
  title: string;
  confirmed?: boolean;
  children?: ComponentChildren;
}) {
  const heading = useRef<HTMLHeadingElement>(null);
  useEffect(() => {
    if (props.confirmed) heading.current?.focus({ preventScroll: true });
  }, [props.confirmed]);

  return (
    <>
      <SiteHeader />
      <main class="page rp">
        <section class="card-plain rp-card">
          {props.confirmed && (
            <span class="rp-success" aria-hidden="true">
              <svg viewBox="0 0 24 24" width="28" height="28">
                <path d="m4 12 5 5 11-11" pathLength="24" />
              </svg>
            </span>
          )}
          <h1 ref={heading} tabIndex={props.confirmed ? -1 : undefined}>
            {props.title}
          </h1>
          <div role="status" aria-live="polite">
            {props.children}
          </div>
        </section>
      </main>
    </>
  );
}

export function ReturnPage(props: {
  bookingId: string;
  outcome: 'success' | 'cancel';
}) {
  const { bookingId, outcome } = props;
  const [view, setView] = useState<View>({ kind: 'waiting' });
  // After a cancelled Checkout: the booking, when it is still waiting for the deposit.
  const [unpaid, setUnpaid] = useState<Booking | null>(null);

  useEffect(() => {
    if (outcome !== 'cancel') return;
    const ctrl = new AbortController();
    getBooking(bookingId, ctrl.signal).then(
      (b) => {
        if (!ctrl.signal.aborted && b.status === 'awaiting_payment')
          setUnpaid(b);
      },
      () => {}, // keep the timer text
    );
    return () => ctrl.abort();
  }, [bookingId, outcome]);

  useEffect(() => {
    if (outcome !== 'success') return;
    const ctrl = new AbortController();
    let elapsed = 0;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const poll = () => {
      getBooking(bookingId, ctrl.signal).then(
        (b) => {
          if (ctrl.signal.aborted) return;
          if (b.status === 'awaiting_payment') {
            // The customer paid the pay link and the webhook has not confirmed it yet: say so and keep polling.
            setView({ kind: 'slow' });
            next();
            return;
          }
          if (SETTLED.includes(b.status)) {
            if (b.status === 'confirmed') track('booking_confirmed_view');
            setView({ kind: 'booking', booking: b });
            return;
          }
          next();
        },
        (err) => {
          if (ctrl.signal.aborted) return;
          if (
            err instanceof ApiError &&
            err.status >= 400 &&
            err.status < 500
          ) {
            setView({ kind: 'missing' });
            return;
          }
          next();
        },
      );
    };
    // The next poll, or the slow message once the 30 s are used up.
    const next = () => {
      elapsed += POLL_MS;
      if (elapsed >= POLL_LIMIT_MS) {
        setView({ kind: 'slow' });
        return;
      }
      timer = setTimeout(poll, POLL_MS);
    };
    poll();
    return () => {
      ctrl.abort();
      clearTimeout(timer);
    };
  }, [bookingId, outcome]);

  if (outcome === 'cancel' && unpaid) {
    const link = unpaid.payLink?.startsWith('https://') ? unpaid.payLink : '';
    return (
      <Shell title="Payment not completed">
        <p>Payment wasn't completed. Your dates are held for now.</p>
        {link ? (
          <p>
            <a class="rp-link" href={link}>
              Pay the deposit
            </a>
          </p>
        ) : (
          <p>We'll send you a new payment link.</p>
        )}
        <Home />
      </Shell>
    );
  }
  if (outcome === 'cancel') {
    return (
      <Shell title="Checkout cancelled">
        <p>Checkout cancelled. Your dates are held until the timer runs out.</p>
        <Home />
      </Shell>
    );
  }
  if (view.kind === 'waiting') {
    return (
      <Shell title="Confirming your booking">
        <p>Checking your payment…</p>
      </Shell>
    );
  }
  if (view.kind === 'slow') {
    return (
      <Shell title="Payment received">
        <p>Payment received, confirming… Check back here shortly.</p>
      </Shell>
    );
  }
  if (view.kind === 'missing') {
    return (
      <Shell title="Booking not found">
        <p>We couldn't find that booking.</p>
        <Home />
      </Shell>
    );
  }
  const b = view.booking;
  switch (b.status) {
    case 'confirmed':
      return (
        <Shell title="Booking confirmed" confirmed>
          <Trip b={b} />
          {b.managePath && <ManageCard path={b.managePath} />}
          <Home />
        </Shell>
      );
    case 'delivered':
    case 'collected':
      return (
        <Shell title="Booking confirmed">
          <p>
            {b.status === 'delivered'
              ? 'Delivered'
              : 'All done. Thanks for renting with ReadyBorrow.'}
          </p>
          <Trip b={b} />
          <Home />
        </Shell>
      );
    case 'declined':
      return (
        <Shell title="Trip not accepted">
          <p>We couldn't take this trip. You weren't charged.</p>
          <Home />
        </Shell>
      );
    case 'cancelled':
      return (
        <Shell title="Booking cancelled">
          <p>This booking was cancelled.</p>
          {b.refunded && <p>Your deposit is being refunded.</p>}
          <Home />
        </Shell>
      );
    case 'pending_review':
      return (
        <Shell title="Card saved">
          <p>Card saved. We'll confirm your trip within a day.</p>
          <Trip b={b} />
          {b.managePath && <ManageCard path={b.managePath} />}
          <Home />
        </Shell>
      );
    case 'needs_attention':
      return (
        <Shell title="Payment received">
          <p>Payment received. We'll contact you about your dates.</p>
          <Home />
        </Shell>
      );
    default:
      return (
        <Shell title="Booking not completed">
          <p>
            This booking didn't go through, and your dates are no longer held.
            Start again to pick new dates.
          </p>
          <Home />
        </Shell>
      );
  }
}
