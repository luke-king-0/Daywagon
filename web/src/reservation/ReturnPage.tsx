import type { ComponentChildren } from 'preact';
import { useEffect, useRef, useState } from 'preact/hooks';
import { ApiError, getBooking, openReceipt, track, type Booking } from '../api';
import { countsText } from '../shared/items';
import { partyEquipment } from '../shared/items';
import { formatDay, formatDeadline, shortLabel } from '../shared/dates';
import { formatMoney } from '../shared/money';
import { SiteHeader } from '../shared/SiteHeader';
import { CalendarDownload } from './CalendarDownload';
import { SupportContact } from '../shared/SupportContact';
import { clearSubmission } from '../storefront/submission';
import {
  balanceTiming,
  firstStopLabel,
  handedOverWord,
  stopName,
} from '../shared/wording';

const POLL_MS = 2000;
const POLL_LIMIT_MS = 30_000;

type View =
  | { kind: 'waiting' }
  | { kind: 'booking'; booking: Booking }
  | { kind: 'slow' }
  | { kind: 'missing' }
  | { kind: 'verification' };

const SETTLED = [
  'confirmed',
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
  if (b.selfReturn) {
    if (b.product === 'party') {
      return (
        <li class="route-stop">
          Return: {formatDay(b.pickupDate)}, {shortLabel(b.pickupWindowLabel)}
          {b.collectionAddress && !b.handoffAddress && (
            <span class="receipt-address">{b.collectionAddress}</span>
          )}
        </li>
      );
    }
    return (
      <li class="route-stop">
        Return by: {formatDay(b.pickupDate)}
        {b.collectionAddress && !b.handoffAddress && (
          <span class="receipt-address">{b.collectionAddress}</span>
        )}
      </li>
    );
  }
  const address =
    b.collectionAddress ?? (b.product === 'party' ? b.dropAddress : undefined);
  return (
    <li class="route-stop" data-route-tone="pickup">
      Collection: {formatDay(b.pickupDate)}, {shortLabel(b.pickupWindowLabel)}
      {address && <span class="receipt-address">{address}</span>}
    </li>
  );
}

function Trip({ b }: { b: Booking }) {
  return (
    <>
      {b.reference && (
        <p class="rp-reference">
          Booking reference <strong>{b.reference}</strong>
        </p>
      )}
      {(b.packs || b.items) && (
        <p>
          <strong>Equipment</strong> ·{' '}
          <span>
            {b.product === 'party'
              ? partyEquipment(b.items ?? {})
              : countsText(b.packs ?? {})}
          </span>
        </p>
      )}
      {b.product === 'party' && b.partyDate && (
        <p>
          <strong>Party date:</strong> {formatDay(b.partyDate)}
        </p>
      )}
      <ul
        class="rp-trip route-rail handoff-pass-stops"
        aria-label="Booking stops"
      >
        <li
          class="route-stop"
          data-route-tone={b.selfPickup ? undefined : 'drop'}
        >
          {firstStopLabel(b.selfPickup)}: {formatDay(b.dropoffDate)},{' '}
          {shortLabel(b.dropoffWindowLabel)}
          {b.dropAddress && !(b.selfPickup && b.handoffAddress) && (
            <span class="receipt-address">{b.dropAddress}</span>
          )}
        </li>
        <LastStop b={b} />
      </ul>
      {(b.selfPickup || b.selfReturn) &&
        (b.handoffLabel || b.handoffAddress || b.handoffInstructions) && (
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

// Payment details for confirmed and fulfilled bookings.
function MoneyCard({ b }: { b: Booking }) {
  if (b.totalCents === undefined || b.balanceCents === undefined) return null;
  const pendingReview = b.status === 'pending_review';
  const deadline =
    b.status === 'confirmed' ? formatDeadline(b.cancelDeadline) : '';
  const held = b.balanceStatus === 'held';
  const paid = b.paidCents ?? (pendingReview ? 0 : b.depositCents);
  return (
    <section class="rp-money" aria-labelledby="rp-money-h">
      <h2 id="rp-money-h">Your payment</h2>
      <dl class="rp-money-list">
        <div>
          <dt>{pendingReview ? 'Estimated total' : 'Total'}</dt>
          <dd>{formatMoney(b.totalCents)}</dd>
        </div>
        <div>
          <dt>Paid</dt>
          <dd>{formatMoney(paid)}</dd>
        </div>
        <div>
          <dt>Remaining balance</dt>
          <dd>
            {held
              ? 'On hold'
              : formatMoney(pendingReview ? b.totalCents : b.balanceCents)}
          </dd>
        </div>
      </dl>
      {pendingReview ? (
        <p>
          No payment was taken. If approved, we’ll charge the deposit to your
          saved card.
        </p>
      ) : held ? (
        <p>
          Fewer items were delivered than ordered, so your remaining balance is
          on hold while we adjust it. You don't need to pay anything right now.
        </p>
      ) : b.balanceCents === 0 ? (
        <p>
          {paid >= b.totalCents
            ? 'Paid in full.'
            : 'No remaining rental balance.'}
        </p>
      ) : b.status === 'confirmed' ? (
        <p>
          The balance is normally charged to the card you paid with{' '}
          {balanceTiming(b.selfPickup)}. You don't need to do anything before
          then.
        </p>
      ) : null}
      {deadline && (
        <p>
          Cancel or change your dates free until <strong>{deadline}</strong>.
          After that the deposit is kept.
        </p>
      )}
    </section>
  );
}

// The link falls back to phone lookup. A normal click tries to open the reservation with current verification.
function ManageCard({
  pendingReview,
  bookingId,
}: {
  pendingReview?: boolean;
  bookingId: string;
}) {
  const [opening, setOpening] = useState(false);
  const resume = async () => {
    if (opening) return;
    setOpening(true);
    try {
      const { token } = await openReceipt(bookingId);
      window.location.assign('/?manage=' + encodeURIComponent(token));
    } catch {
      window.location.assign('/?page=reservation');
    }
  };
  return (
    <section class="rp-manage" aria-labelledby="rp-manage-h">
      <h2 id="rp-manage-h">Manage your booking</h2>
      <p>
        {pendingReview
          ? "Your request is pending review and isn't confirmed yet. We'll email your confirmation once we approve your trip."
          : "Your booking is confirmed. We'll email your confirmation details shortly."}
      </p>
      <div class="rp-manage-actions">
        <a
          class="rp-btn rp-btn--primary"
          href="/?page=reservation"
          aria-busy={opening}
          onClick={(e) => {
            if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
            e.preventDefault();
            void resume();
          }}
        >
          Manage my reservation
        </a>
      </div>
      <p class="rp-manage-hint">
        On this device, you can open your reservation while your phone
        verification is current. On another device, enter the phone number on
        your booking and verify the code. Keep your sign-in code private.{' '}
        <a href="/?page=reservation-help">Contact us</a> if you no longer have
        that number.
      </p>
      <SupportContact />
    </section>
  );
}

// What a party rental is, and what the customer does on the day. Draft wording: the terms page has the rules.
function PartyCard({ b }: { b: Booking }) {
  if (b.product !== 'party') return null;
  return (
    <section class="rp-money" aria-labelledby="rp-party-h">
      <h2 id="rp-party-h">Your party rental</h2>
      {b.selfPickup ? (
        <p>
          One price covers the weekend. Pick up and return your items at our
          handoff spot during the windows you chose, and please wipe off food,
          stack the chairs and fold the tables before returning them.
        </p>
      ) : (
        <p>
          One price covers the weekend. We leave everything stacked at a
          ground-level spot within about 50 feet of our vehicle, so please wipe
          off food, stack the chairs and fold the tables before we collect them.
        </p>
      )}
      <p>
        Weather: cancel at least 48 hours before {stopName(b.selfPickup)} for a
        full deposit refund, or move to another date free, subject to
        availability.
      </p>
    </section>
  );
}

// One line that offers the other product. A booking holds one product, so a customer who wants both books twice.
function CrossSell({ b }: { b: Booking }) {
  const party = b.product === 'party';
  return (
    <p class="rp-cross">
      {party
        ? 'Moving soon? Rent a tote kit, delivered to your door. '
        : 'Hosting a housewarming or party? Rent tables and chairs. '}
      <a class="rp-link" href={party ? '/?rent=moving' : '/?rent=party'}>
        {party ? 'See moving totes' : 'See party rentals'}
      </a>
    </p>
  );
}

function Home() {
  return (
    <a class="rp-link" href="/">
      Back to Daywagon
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
  // After a cancelled Checkout: the booking, once read. Its state decides what the page says.
  const [seen, setSeen] = useState<Booking | null>(null);
  const [unread, setUnread] = useState(false);
  // Bumped by "Check again", which starts the polling over.
  const [attempt, setAttempt] = useState(0);

  useEffect(() => {
    if (outcome !== 'cancel') return;
    const ctrl = new AbortController();
    getBooking(bookingId, ctrl.signal).then(
      (b) => {
        if (!ctrl.signal.aborted) setSeen(b);
      },
      (err) => {
        if (ctrl.signal.aborted) return;
        if (err instanceof ApiError && err.status === 401)
          setView({ kind: 'verification' });
        else setUnread(true);
      },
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
          if (
            SETTLED.includes(b.status) ||
            (b.status === 'pending_review' && b.cardSaved)
          ) {
            clearSubmission(); // the attempt is complete
            if (b.status === 'confirmed')
              track(
                'booking_confirmed_view',
                b.product === 'party' ? 'party' : undefined,
              );
            setView({ kind: 'booking', booking: b });
            return;
          }
          next();
        },
        (err) => {
          if (ctrl.signal.aborted) return;
          if (err instanceof ApiError && err.status === 401) {
            setView({ kind: 'verification' });
            return;
          }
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
  }, [bookingId, outcome, attempt]);

  if (view.kind === 'verification') {
    return (
      <Shell title="Verify to view your reservation">
        <p>
          This checkout receipt is no longer available here. Enter the phone
          number on your booking to view or manage your reservation.
        </p>
        <p>
          <a href="/?page=reservation">Find my reservation</a>
        </p>
        <Home />
      </Shell>
    );
  }

  // Checkout was cancelled, but the booking may already be confirmed, cancelled or finished (a second tab, an old
  // link): then it is shown as it is, never as a hold.
  if (outcome === 'cancel' && seen && !isHeld(seen))
    return <BookingView b={seen} bookingId={bookingId} />;
  const unpaid =
    outcome === 'cancel' && seen?.status === 'awaiting_payment' ? seen : null;
  if (unpaid) {
    return (
      <Shell title="Payment not completed">
        <p>Payment wasn't completed. Your dates are held for now.</p>
        <p>
          Open{' '}
          <a class="rp-link" href="/?page=reservation">
            Manage reservation
          </a>{' '}
          and verify the phone number on your booking. Open the matching
          reservation from the list, then choose Pay the deposit.
        </p>
        <Home />
      </Shell>
    );
  }
  if (outcome === 'cancel' && !seen && !unread) {
    return (
      <Shell title="Checking your booking">
        <p>Checking your booking…</p>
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
      <Shell title="Still checking your checkout">
        <p>We haven't been able to verify your checkout yet.</p>
        <p>
          Check again now or come back to this page later. To avoid paying
          twice, check your reservation before trying another payment.
        </p>
        <button
          type="button"
          class="rp-btn rp-btn--primary"
          onClick={() => {
            setView({ kind: 'waiting' });
            setAttempt((n) => n + 1);
          }}
        >
          Check again
        </button>
        <Home />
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
  return <BookingView b={view.booking} bookingId={bookingId} />;
}

// Booking statuses where the dates are still held for a customer who left Checkout.
function isHeld(b: Booking): boolean {
  return (
    b.status === 'pending_payment' ||
    b.status === 'awaiting_payment' ||
    (b.status === 'pending_review' && !b.cardSaved)
  );
}

// A booking in the state the server has it in.
function BookingView({ b, bookingId }: { b: Booking; bookingId: string }) {
  switch (b.status) {
    case 'confirmed':
      return (
        <Shell title="Booking confirmed" confirmed>
          <Trip b={b} />
          <PartyCard b={b} />
          <CalendarDownload booking={b} />
          <MoneyCard b={b} />
          <ManageCard bookingId={bookingId} />
          <CrossSell b={b} />
          <Home />
        </Shell>
      );
    case 'delivered':
    case 'collected':
      return (
        <Shell title="Booking confirmed">
          <p>
            {b.status === 'delivered'
              ? handedOverWord(b.selfPickup)
              : 'All done. Thanks for renting with Daywagon.'}
          </p>
          <Trip b={b} />
          <MoneyCard b={b} />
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
          {b.refund?.pending ? (
            <p>Your deposit refund is pending.</p>
          ) : b.refund?.failed ? (
            <p>
              We couldn't confirm your {formatMoney(b.refund.cents)} deposit
              refund.
            </p>
          ) : b.refund && !b.refund.kept ? (
            <p>{formatMoney(b.refund.cents)} of your deposit was refunded.</p>
          ) : (
            b.refunded && <p>Your deposit is being refunded.</p>
          )}
          {b.balanceRefundStatus === 'refunded' && (
            <p>
              {formatMoney(b.balanceRefundCents ?? 0)} balance refunded to your
              original card.
            </p>
          )}
          {b.balanceRefundStatus === 'failed' && (
            <p>We couldn't confirm your balance refund.</p>
          )}
          {(b.balanceRefundStatus === 'pending' ||
            b.balanceRefundStatus === 'owed') && (
            <p>Your balance refund is pending.</p>
          )}
          <Home />
        </Shell>
      );
    case 'pending_review':
      return (
        <Shell title="Card saved">
          <p>Card saved. We'll review your request within a day.</p>
          <Trip b={b} />
          <PartyCard b={b} />
          <MoneyCard b={b} />
          <ManageCard pendingReview bookingId={bookingId} />
          <Home />
        </Shell>
      );
    case 'needs_attention':
      return (
        <Shell
          title={b.paidCents ? 'Payment received' : 'Booking needs review'}
        >
          <p>
            {b.paidCents
              ? "Payment received. We'll contact you about your dates."
              : "We couldn't confirm your checkout. We'll contact you about your dates."}
          </p>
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
