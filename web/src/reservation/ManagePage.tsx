import type { ComponentChildren } from 'preact';
import { useEffect, useLayoutEffect, useRef, useState } from 'preact/hooks';
import {
  cancelManage,
  confirmFakeBalance,
  type BalancePayment,
  getAvailability,
  getManage,
  payBalanceManage,
  RequestError,
  rescheduleManage,
  signOutReservation,
  type AvailabilityDay,
  type ManageBooking,
} from '../api';
import {
  DayChoices,
  PartyDayChoices,
  useTripChoices,
  type Choice,
} from '../storefront/DatePicker';
import { CalendarDownload } from './CalendarDownload';
import '../shared/checkoutReceipt.css';
import { countsText } from '../shared/items';
import { partyEquipment } from '../shared/items';
import {
  addDays,
  formatDay,
  formatDeadline,
  shortLabel,
  todayInNewYork,
} from '../shared/dates';
import { formatMoney } from '../shared/money';
import { planDays as rentalDays } from '../storefront/pricing';
import { ReservationSignIn } from './ReservationAccess';
import { SiteHeader } from '../shared/SiteHeader';
import {
  balanceChargeText,
  firstStopLabel,
  handedOverWord,
  stopName,
} from '../shared/wording';
import {
  clearBalanceManage,
  loadBalanceStripe,
  paymentReturnURL,
  type StripeClient,
  type Elements,
} from './balancePayment';

const SPAN_DAYS = 61;
// The cutoff comes from the server (cancelFreeHours); this is used only if an older API omits it.
const DEFAULT_FREE_HOURS = 72;
const freeHours = (b?: ManageBooking) =>
  b?.cancelFreeHours ?? DEFAULT_FREE_HOURS;

export const NOT_VALID =
  "This link isn't valid or has expired. Text us and we'll help.";
export const TOO_MANY = 'Too many tries. Wait a few minutes.';
const LOAD_FAILED = "We couldn't load your booking. Try again in a moment.";
const TEXT_US = 'Text us and we will help.';

const STATUS_LABELS: Record<string, string> = {
  awaiting_payment: 'Deposit due',
  pending_review: 'Pending review',
  needs_attention: 'Needs review',
  collected: 'Completed',
  declined: 'Declined',
};

const STATUS_TEXT: Record<string, string> = {
  confirmed: 'Confirmed',
  awaiting_payment: 'Waiting for your deposit',
  pending_review: "We're reviewing your trip. We'll confirm within a day.",
  needs_attention: "We'll be in touch about your dates.",
  delivered: 'Delivered', // self-pickup bookings say handed over instead: see statusWords
  collected: 'All done. Thanks for renting with Daywagon.',
  cancelled: 'Cancelled',
  declined: "We couldn't take this trip.",
};

export const statusWords = (status: string, selfPickup?: boolean) =>
  status === 'delivered'
    ? handedOverWord(selfPickup)
    : (STATUS_TEXT[status] ?? 'Not completed');

// The sentence for a failed reschedule. too_late and too_many_changes also change what the page offers, so the
// caller refreshes after them.
export function rescheduleMessage(
  err: unknown,
  hours = DEFAULT_FREE_HOURS,
  selfPickup?: boolean,
): string {
  if (err instanceof RequestError) {
    if (err.status === 429) return TOO_MANY;
    if (err.status === 404) return NOT_VALID;
    switch (err.code) {
      case 'window_full':
        return 'That time window just filled up. Pick another time.';
      case 'sold_out':
        return 'Those dates just got taken. Pick others.';
      case 'date_blocked':
        return "We're not available that day. Pick another.";
      case 'too_late':
        return `It's now less than ${hours} hours before your ${stopName(selfPickup)}, so dates can't be changed online. ${TEXT_US}`;
      case 'too_many_changes':
        return `You've used all your free date changes. ${TEXT_US}`;
      case 'wrong_status':
        return `This booking can't be changed right now. ${TEXT_US}`;
      case 'no_change':
        return 'Those are your current dates. Pick different ones.';
      case 'trip_changed':
        return 'Your booking just changed. Check the details and try again.';
    }
    if (err.status === 400)
      return "Those dates can't be booked. Pick others, or text us.";
  }
  return "We couldn't move your booking right now. Try again in a moment, or text us.";
}

export function cancelMessage(err: unknown): string {
  if (err instanceof RequestError) {
    if (err.status === 429) return TOO_MANY;
    if (err.status === 404) return NOT_VALID;
    if (err.code === 'payments_unavailable')
      return "We can't process that right now. Text us.";
    if (err.code === 'wrong_status')
      return `This booking can't be cancelled online. ${TEXT_US}`;
  }
  return "We couldn't cancel right now. Try again in a moment, or text us.";
}

function Row(props: { label: string; children: ComponentChildren }) {
  return (
    <div class="mp-kv">
      <dt>{props.label}</dt>
      <dd>{props.children}</dd>
    </div>
  );
}

function Trip({ b }: { b: ManageBooking }) {
  const isParty = b.product === 'party';
  const last = b.selfReturn
    ? isParty
      ? [
          'Return',
          `${formatDay(b.pickupDate)}, ${shortLabel(b.pickupWindowLabel)}`,
        ]
      : ['Return by', formatDay(b.pickupDate)]
    : [
        'Collection',
        `${formatDay(b.pickupDate)}, ${shortLabel(b.pickupWindowLabel)}`,
      ];
  return (
    <section class="mp-card" aria-labelledby="mp-trip">
      <h2 id="mp-trip">{isParty ? 'Your party rental' : 'Your trip'}</h2>
      <dl>
        {isParty && b.partyDate && (
          <Row label="Party date">{formatDay(b.partyDate)}</Row>
        )}
        <Row label={firstStopLabel(b.selfPickup)}>
          {formatDay(b.dropoffDate)}, {shortLabel(b.dropoffWindowLabel)}
        </Row>
        <Row label={last[0]}>{last[1]}</Row>
        {isParty ? (
          <Row label="Items">{partyEquipment(b.items ?? {})}</Row>
        ) : (
          <Row label="Kit">{countsText({ ...b.packs })}</Row>
        )}
        {isParty ? (
          b.dropoffLabel && <Row label="Party address">{b.dropoffLabel}</Row>
        ) : (
          <>
            {b.dropoffLabel && (
              <Row label="Delivery address">{b.dropoffLabel}</Row>
            )}
            {b.pickupLabel && (
              <Row label="Collection address">{b.pickupLabel}</Row>
            )}
          </>
        )}
      </dl>
      {(b.selfPickup || b.selfReturn) && b.handoff && (
        <div class="rp-handoff">
          <p>
            <strong>{b.handoff.label}</strong>
          </p>
          {b.handoff.address && <p>{b.handoff.address}</p>}
          {b.handoff.instructions && <p>{b.handoff.instructions}</p>}
        </div>
      )}
    </section>
  );
}

export function payBalanceMessage(err: unknown): string {
  if (err instanceof RequestError) {
    if (err.status === 429) return TOO_MANY;
    if (err.status === 404) return NOT_VALID;
    if (err.code === 'wrong_status')
      return "There's nothing to pay right now. Refresh the page.";
  }
  return `We couldn't start the payment. Try again in a moment, or text us.`;
}

type OpenPayment = BalancePayment & {
  stripe?: StripeClient;
};

function BalanceForm(props: {
  payment: OpenPayment;
  token: string;
  cents: number;
  onPaid: () => void;
  onDismiss: () => void;
}) {
  const { payment } = props;
  const mount = useRef<HTMLDivElement>(null);
  const elements = useRef<Elements | undefined>(undefined);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const action = payment.status === 'requires_action';
  useEffect(() => {
    if (!mount.current || !payment.stripe || action) return;
    try {
      elements.current = payment.stripe.elements({
        clientSecret: payment.clientSecret,
      });
      const form = elements.current.create('payment', {
        wallets: { applePay: 'never', googlePay: 'never' },
      });
      form.mount(mount.current);
      return () => {
        form.destroy();
        elements.current = undefined;
      };
    } catch {
      clearBalanceManage();
      setError('The card form could not load. Close it and try again.');
    }
  }, [payment, action]);

  const submit = async () => {
    if (busy) return;
    setBusy(true);
    setError('');
    try {
      if (payment.fake) {
        await confirmFakeBalance(props.token);
      } else if (payment.stripe) {
        const returnURL = paymentReturnURL(props.token);
        const result = action
          ? await payment.stripe.handleNextAction({
              clientSecret: payment.clientSecret,
            })
          : elements.current &&
            (await payment.stripe.confirmPayment({
              elements: elements.current,
              confirmParams: { return_url: returnURL },
              redirect: 'if_required',
            }));
        if (
          result?.error ||
          !['succeeded', 'processing'].includes(
            result?.paymentIntent?.status ?? '',
          )
        ) {
          throw new Error('Payment incomplete');
        }
      }
      props.onPaid();
    } catch {
      clearBalanceManage();
      setError(
        "The payment hasn't been confirmed. Try again or refresh to check its status.",
      );
    } finally {
      setBusy(false);
    }
  };

  return (
    <form
      class="mp-actions"
      onSubmit={(event) => {
        event.preventDefault();
        void submit();
      }}
    >
      {payment.fake && <p>Test payment. No card details needed.</p>}
      {!payment.fake && !action && (
        <div ref={mount} aria-label="Card details" />
      )}
      {error && (
        <p class="error-box" role="alert">
          {error}
        </p>
      )}
      <button type="submit" class="mp-btn" disabled={busy}>
        {busy
          ? 'Confirming…'
          : action && !payment.fake
            ? 'Approve saved card'
            : `Pay ${formatMoney(props.cents)}`}
      </button>
      <button
        type="button"
        class="link-button"
        disabled={busy}
        onClick={props.onDismiss}
      >
        Close payment
      </button>
    </form>
  );
}

// How a cancelled booking's deposit ended: refunded, kept under the late-cancel policy, or a refund that needs us.
export function RefundLine(props: {
  refund: NonNullable<ManageBooking['refund']>;
  deposit: number;
}) {
  const { refund } = props;
  if (refund.pending) return <p>Your deposit refund is pending.</p>;
  if (refund.kept)
    return (
      <p class="mp-refund">
        Your {formatMoney(props.deposit)} deposit was kept because the booking
        was cancelled after the free-cancellation deadline.
      </p>
    );
  if (refund.failed)
    return (
      <p class="error-box" role="alert">
        We couldn't confirm your {formatMoney(refund.cents)} deposit refund.{' '}
        {TEXT_US}
      </p>
    );
  return (
    <p class="mp-refund">
      {formatMoney(refund.cents)} refunded to your original card. It can take
      5–10 business days to show up.
    </p>
  );
}

function Money({
  b,
  token,
  refresh,
}: {
  b: ManageBooking;
  token: string;
  refresh: () => void;
}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [submitted, setSubmitted] = useState(false);
  const [payment, setPayment] = useState<OpenPayment>();
  const pay = async () => {
    setBusy(true);
    setError('');
    try {
      const reply = await payBalanceManage(token);
      if (reply.fake) {
        setPayment(reply);
      } else {
        paymentReturnURL(token);
        setPayment({
          ...reply,
          stripe: await loadBalanceStripe(reply.publishableKey),
        });
      }
    } catch (err) {
      clearBalanceManage();
      setError(payBalanceMessage(err));
    } finally {
      setBusy(false);
    }
  };
  useEffect(() => {
    if (b.balanceStatus === 'paid') clearBalanceManage();
  }, [b.balanceStatus]);
  const needsYou =
    b.balanceStatus === 'failed' || b.balanceStatus === 'action_required';
  const total = b.totalCents ?? b.depositCents + b.dueLaterCents;
  const paid =
    b.paidCents ??
    (b.depositPaid ? b.depositCents : 0) +
      (b.balanceStatus === 'paid' ? b.balanceCents : 0);
  const remaining =
    b.remainingCents ??
    (b.status === 'cancelled' ||
    b.balanceStatus === 'none' ||
    b.balanceStatus === 'paid'
      ? 0
      : Math.max(0, total - paid));
  // A confirmed booking is waiting for the outbound handoff.
  const collecting =
    b.status === 'confirmed' &&
    b.depositPaid &&
    remaining > 0 &&
    b.balanceStatus !== 'paid' &&
    b.balanceStatus !== 'none' &&
    b.balanceStatus !== 'held' &&
    !needsYou &&
    !b.canPayBalance;
  return (
    <section class="mp-card" aria-labelledby="mp-pay">
      <h2 id="mp-pay">Payment</h2>
      <dl>
        <Row
          label={b.status === 'pending_review' ? 'Estimated total' : 'Total'}
        >
          {formatMoney(total)}
        </Row>
        <Row label="Paid">{formatMoney(paid)}</Row>
        <Row label="Remaining">
          {b.balanceStatus === 'held'
            ? 'On hold pending review'
            : formatMoney(remaining)}
        </Row>
      </dl>
      {b.balanceStatus === 'paid' && <p>Paid in full.</p>}
      {b.balanceStatus === 'none' && <p>Nothing due.</p>}
      {b.refund && <RefundLine refund={b.refund} deposit={b.depositCents} />}
      {b.balanceRefundStatus === 'refunded' && (
        <p>
          {formatMoney(b.balanceCents)} balance refunded to your original card.
        </p>
      )}
      {b.balanceRefundStatus === 'failed' && (
        <p>We couldn't confirm your balance refund. {TEXT_US}</p>
      )}
      {(b.balanceRefundStatus === 'pending' ||
        b.balanceRefundStatus === 'owed') && (
        <p>Your balance refund is pending.</p>
      )}
      {b.balanceStatus === 'held' && (
        <p>
          Fewer items were delivered than ordered, so your remaining balance is
          on hold while we adjust it. You don't need to pay anything right now.
        </p>
      )}
      {collecting && (
        <p>
          {balanceChargeText(remaining, b.selfPickup)} using the card you paid
          the deposit with. You don't need to do anything right now.
        </p>
      )}
      {needsYou && (
        <p class="error-box" role="alert">
          {b.balanceStatus === 'action_required'
            ? 'Your bank needs you to approve the balance payment. Pay it now to finish.'
            : "We couldn't charge the card we have on file for the balance. Pay it now with another card, or text us."}
        </p>
      )}
      {b.canPayBalance && !payment && !submitted && (
        <button type="button" class="mp-btn" disabled={busy} onClick={pay}>
          {busy
            ? 'Opening payment…'
            : `Pay balance ${formatMoney(b.balanceCents)}`}
        </button>
      )}
      {payment && (
        <BalanceForm
          payment={payment}
          cents={b.balanceCents}
          token={token}
          onDismiss={() => {
            clearBalanceManage();
            setPayment(undefined);
          }}
          onPaid={() => {
            setPayment(undefined);
            setSubmitted(true);
            refresh();
          }}
        />
      )}
      {submitted && b.balanceStatus === 'paid' && (
        <p class="mp-done" role="status">
          Balance paid. We charged {formatMoney(b.balanceCents)}. You're all
          set, and nothing more is due.
        </p>
      )}
      {submitted && b.balanceStatus !== 'paid' && (
        <p role="status">
          Payment submitted. Refresh in a moment to check its status.
        </p>
      )}
      {error && (
        <p class="error-box" role="alert">
          {error}
        </p>
      )}
    </section>
  );
}

// Why the dates can't be changed here, in the order a customer would wonder: the booking's state, then the limit,
// then the 72-hour cutoff.
export function whyNoReschedule(b: ManageBooking): string {
  const stop = stopName(b.selfPickup);
  if (b.status === 'cancelled') return '';
  if (b.status === 'pending_review')
    return `We're still reviewing your trip, so dates can't be changed yet. ${TEXT_US}`;
  if (b.status !== 'confirmed' && b.status !== 'awaiting_payment')
    return `Your booking is already under way, so dates can't be changed online. ${TEXT_US}`;
  if (b.reschedulesLeft <= 0)
    return `You've used all your free date changes. Text us if you need different dates.`;
  return `It's less than ${freeHours(b)} hours before your ${stop}, so dates can't be changed online. ${TEXT_US}`;
}

function useReschedulePick(b: ManageBooking, token: string) {
  const [days, setDays] = useState<AvailabilityDay[] | null>(null);
  const [loadFailed, setLoadFailed] = useState(false);
  const [retry, setRetry] = useState(0);
  const { selfPickup, selfReturn } = b;
  const isParty = b.product === 'party';
  const planDays = rentalDays(b.plan);
  const trip = useTripChoices(days, {
    planDays,
    selfPickup,
    selfReturn,
    isParty,
  });
  const { drop, pick } = trip;
  const { bigTotes, smallTotes, dollies } = b.addOns;
  const partyKey = isParty ? JSON.stringify(b.items ?? {}) : '';
  useEffect(() => {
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
      token,
      isParty ? (b.items ?? {}) : undefined,
    ).then(
      (d) => {
        if (ctrl.signal.aborted) return;
        trip.revalidateChoices(d);
        setDays(d);
      },
      () => {
        if (!ctrl.signal.aborted) setLoadFailed(true);
      },
    );
    return () => ctrl.abort();
  }, [
    token,
    selfPickup,
    selfReturn,
    planDays,
    bigTotes,
    smallTotes,
    dollies,
    isParty,
    partyKey,
    retry,
  ]);

  return {
    days,
    loadFailed,
    retryLoad: () => setRetry((r) => r + 1),
    refresh: () => {
      setDays(null);
      setRetry((r) => r + 1);
    },
    sel: {
      ...trip,
      isParty,
      summary: drop && pick ? tripText(b, drop, pick).join(' · ') : '',
      selfReturn,
      selfPickup,
      handoffLabel: b.handoff?.label,
    },
  };
}

function tripText(
  b: ManageBooking,
  drop: Choice,
  pick: Choice,
): [string, string] {
  return [
    `${firstStopLabel(b.selfPickup)} ${formatDay(drop.date)}, ${drop.label}`,
    b.selfReturn
      ? b.product === 'party'
        ? `Return ${formatDay(pick.date)}, ${pick.label}`
        : `Return by ${formatDay(pick.date)}`
      : `Collection ${formatDay(pick.date)}, ${pick.label}`,
  ];
}

// The date step: the customer calendar, then one request to move the booking.
// TODO: When changing rescheduling, move this flow and its state into a reservation-local module.
function Reschedule(props: {
  token: string;
  b: ManageBooking;
  onBack: () => void;
  onMoved: (b: ManageBooking) => void;
  onFail: (err: unknown) => void;
}) {
  const { b } = props;
  const { days, loadFailed, retryLoad, refresh, sel } = useReschedulePick(
    b,
    props.token,
  );
  const [moving, setMoving] = useState(false);
  const [error, setError] = useState('');
  const headRef = useRef<HTMLHeadingElement>(null);
  useLayoutEffect(() => headRef.current?.focus(), []);

  const move = async () => {
    if (!days || !sel.drop || !sel.pick || moving) return;
    setMoving(true);
    setError('');
    try {
      const next = await rescheduleManage(props.token, {
        ...(sel.isParty && sel.partyDate ? { partyDate: sel.partyDate } : {}),
        dropoffDate: sel.drop.date,
        dropoffWindow: sel.drop.windowId,
        pickupDate: sel.pick.date,
        pickupWindow: sel.pick.windowId,
      });
      props.onMoved(next);
    } catch (err) {
      const code = err instanceof RequestError ? err.code : '';
      if (
        err instanceof RequestError &&
        (err.status === 404 ||
          code === 'too_late' ||
          code === 'too_many_changes' ||
          code === 'wrong_status')
      ) {
        props.onFail(err); // the page changes: it shows the message and what is still possible
        return;
      }
      if (
        err instanceof RequestError &&
        err.status === 409 &&
        code !== 'no_change'
      ) {
        setError(
          code === 'trip_changed'
            ? rescheduleMessage(err, freeHours(b), b.selfPickup)
            : 'Availability changed. We kept any choices that are still open.',
        );
        refresh();
      } else {
        setError(rescheduleMessage(err, freeHours(b), b.selfPickup));
      }
    } finally {
      setMoving(false);
    }
  };

  const ready = days && sel.drop && sel.pick;
  return (
    <section class="mp-card" aria-labelledby="mp-change">
      <h2 id="mp-change" tabIndex={-1} ref={headRef}>
        Change dates
      </h2>
      <p class="mp-note">
        Your booking keeps its current dates until you save changes.
      </p>
      {error && (
        <p class="error-box" role="alert">
          {error}
        </p>
      )}
      <div class="dates mp-dates" inert={moving}>
        {days === null && !loadFailed && <p class="dp-note">Loading dates…</p>}
        {days === null && loadFailed && (
          <>
            <p class="error-box" role="alert">
              We couldn't load open dates right now. Try again in a moment.
            </p>
            <button type="button" class="dp-secondary" onClick={retryLoad}>
              Try again
            </button>
          </>
        )}
        {days !== null &&
          (sel.isParty ? (
            <PartyDayChoices sel={sel} />
          ) : (
            <DayChoices sel={sel} />
          ))}
      </div>
      <div class="mp-actions">
        <button
          type="button"
          class="cta"
          disabled={!ready || moving}
          onClick={move}
        >
          {moving ? 'Moving…' : 'Move my booking'}
        </button>
        <button
          type="button"
          class="link-button"
          disabled={moving}
          onClick={props.onBack}
        >
          Keep my dates
        </button>
      </div>
    </section>
  );
}

// The exact outcome of cancelling now, from the server's refund figure.
export function CancelOutcome({ b }: { b: ManageBooking }) {
  const deposit = formatMoney(b.depositCents);
  if (b.status === 'pending_review' || !b.depositPaid)
    return <p>Nothing has been charged.</p>;
  if (b.cancelRefundCents > 0) {
    const full = b.cancelRefundCents >= b.depositCents;
    return (
      <p>
        {full
          ? `Your ${deposit} deposit is refunded in full if you cancel now.`
          : `${formatMoney(b.cancelRefundCents)} of your ${deposit} deposit is refunded if you cancel now.`}{' '}
        Refunds go back to your original card within 5–10 business days.
      </p>
    );
  }
  const stop = stopName(b.selfPickup);
  return (
    <>
      <p>
        Your {stop} is less than {freeHours(b)} hours away. We've already
        reserved your {b.product === 'party' ? 'items' : 'kit'} and cleaning
        time, so the {deposit} deposit is non-refundable.
      </p>
      <p>
        {b.canReschedule
          ? 'You can change your dates instead, free.'
          : 'You can still ask us about different dates if we have room.'}{' '}
        Contact us if something unexpected has happened.
      </p>
    </>
  );
}

function Cancel(props: {
  token: string;
  b: ManageBooking;
  onBack: () => void;
  onChangeDates: () => void;
  onCancelled: (message: string) => void;
  onFail: (err: unknown) => void;
}) {
  const { b } = props;
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const headRef = useRef<HTMLHeadingElement>(null);
  useLayoutEffect(() => headRef.current?.focus(), []);

  const confirm = async () => {
    if (busy) return;
    setBusy(true);
    setError('');
    try {
      const r = await cancelManage(props.token);
      props.onCancelled(r.message);
    } catch (err) {
      if (err instanceof RequestError && err.status === 404) {
        props.onFail(err); // the link is gone: the page shows that
        return;
      }
      setError(cancelMessage(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <section class="mp-card" aria-labelledby="mp-cancel">
      <h2 id="mp-cancel" tabIndex={-1} ref={headRef}>
        Cancel this booking?
      </h2>
      <div class="mp-outcome">
        <CancelOutcome b={b} />
      </div>
      {error && (
        <p class="error-box" role="alert">
          {error}
        </p>
      )}
      <div class="mp-actions">
        <button
          type="button"
          class="mp-btn mp-btn--danger"
          disabled={busy}
          onClick={confirm}
        >
          {busy ? 'Cancelling…' : 'Yes, cancel my booking'}
        </button>
        {b.canReschedule && (
          <button
            type="button"
            class="mp-btn"
            disabled={busy}
            onClick={props.onChangeDates}
          >
            Change dates instead
          </button>
        )}
        <button
          type="button"
          class="link-button"
          disabled={busy}
          onClick={props.onBack}
        >
          Keep my booking
        </button>
      </div>
    </section>
  );
}

type Load =
  | { kind: 'loading' }
  | { kind: 'ok'; b: ManageBooking }
  | { kind: 'unverified' }
  | { kind: 'notfound' }
  | { kind: 'limited' }
  | { kind: 'failed' };

function loadFailure(err: unknown): Load {
  if (err instanceof RequestError && err.status === 401)
    return { kind: 'unverified' };
  if (err instanceof RequestError && err.status === 404)
    return { kind: 'notfound' };
  if (err instanceof RequestError && err.status === 429)
    return { kind: 'limited' };
  return { kind: 'failed' };
}

const changedMessage = (b: ManageBooking) =>
  b.status === 'cancelled'
    ? 'This booking has been cancelled, so nothing more can be changed.'
    : 'Your booking changed since this page loaded. Check the details below.';

export function ManagePage({ token }: { token: string }) {
  const [load, setLoad] = useState<Load>({ kind: 'loading' });
  const [mode, setMode] = useState<'view' | 'change' | 'cancel'>('view');
  const changeAction = useRef<HTMLButtonElement>(null);
  const cancelAction = useRef<HTMLButtonElement>(null);
  const restoreAction = useRef<'change' | 'cancel' | null>(null);
  const closeAction = (which: 'change' | 'cancel') => {
    restoreAction.current = which;
    setMode('view');
  };
  useLayoutEffect(() => {
    if (mode !== 'view' || !restoreAction.current) return;
    const action =
      restoreAction.current === 'change' ? changeAction : cancelAction;
    restoreAction.current = null;
    action.current?.focus();
  }, [mode]);

  // What the last action told the customer. It stays above the trip until the next action.
  const [done, setDone] = useState('');
  const [signingOut, setSigningOut] = useState(false);
  const [problem, setProblem] = useState('');
  const alive = useRef(true);
  useEffect(
    () => () => {
      alive.current = false;
    },
    [],
  );
  // Counts every read and every direct write of the booking. A read lands only if no later one started or wrote since,
  // so a slow older answer never replaces a newer one.
  const latest = useRef(0);
  // The read a visibility change started, while it is still out: coming back to the tab again shares it.
  const showRead = useRef<Promise<unknown> | null>(null);

  // Reads the booking again and shows it, unless a newer read or write superseded this one. Returns the booking as read,
  // or undefined when the read failed or was superseded, so a caller never acts on an answer the page dropped.
  const refresh = async (
    signal?: AbortSignal,
  ): Promise<ManageBooking | undefined> => {
    const mine = ++latest.current;
    const current = () =>
      alive.current && !signal?.aborted && latest.current === mine;
    try {
      const b = await getManage(token, signal);
      if (!current()) return undefined;
      setLoad({ kind: 'ok', b });
      return b;
    } catch (err) {
      if (current()) setLoad(loadFailure(err));
      return undefined;
    }
  };
  // Shows a booking the page already holds (the answer of an action), and supersedes any read still out.
  const show = (b: ManageBooking) => {
    latest.current++;
    setLoad({ kind: 'ok', b });
  };
  useEffect(() => {
    const ctrl = new AbortController();
    void refresh(ctrl.signal);
    return () => ctrl.abort();
  }, [token]);
  // A tab left open goes stale: coming back to it reads the booking again, once however fast the tab is switched.
  useEffect(() => {
    const onShow = () => {
      if (document.visibilityState !== 'visible' || showRead.current) return;
      const read = refresh().finally(() => {
        if (showRead.current === read) showRead.current = null;
      });
      showRead.current = read;
    };
    document.addEventListener('visibilitychange', onShow);
    return () => document.removeEventListener('visibilitychange', onShow);
  }, [token]);
  // The booking as last read no longer allows the open form: close it and say why.
  useEffect(() => {
    if (load.kind !== 'ok' || mode === 'view') return;
    const b = load.b;
    if (mode === 'change' ? b.canReschedule : b.canCancel) return;
    setMode('view');
    setDone('');
    setProblem(changedMessage(b));
  }, [load, mode]);
  // Opens change or cancel only if the booking, read just now, still allows it.
  const openAction = async (next: 'change' | 'cancel') => {
    setProblem('');
    setDone('');
    const fresh = await refresh();
    if (!alive.current || !fresh) return;
    const ok = next === 'change' ? fresh.canReschedule : fresh.canCancel;
    if (ok) setMode(next);
    else setProblem(changedMessage(fresh));
  };

  const fail = (err: unknown, cancelling: boolean) => {
    setMode('view');
    if (
      err instanceof RequestError &&
      (err.status === 401 || err.status === 404 || err.status === 429)
    )
      return setLoad(loadFailure(err));
    setDone('');
    setProblem(
      cancelling
        ? cancelMessage(err)
        : rescheduleMessage(
            err,
            freeHours(load.kind === 'ok' ? load.b : undefined),
            load.kind === 'ok' ? load.b.selfPickup : undefined,
          ),
    );
    void refresh();
  };

  if (load.kind === 'unverified')
    return (
      <Shell>
        <ReservationSignIn
          token={token}
          onVerified={() => {
            setMode('view');
            setDone('');
            setProblem('');
            setLoad({ kind: 'loading' });
            void refresh();
          }}
        />
      </Shell>
    );
  if (load.kind === 'loading')
    return (
      <Shell>
        <p role="status">Loading your booking…</p>
      </Shell>
    );
  if (
    load.kind === 'notfound' ||
    load.kind === 'limited' ||
    load.kind === 'failed'
  ) {
    return (
      <Shell>
        <p class="error-box" role="alert">
          {load.kind === 'notfound'
            ? NOT_VALID
            : load.kind === 'limited'
              ? TOO_MANY
              : LOAD_FAILED}
        </p>
        {load.kind === 'failed' && (
          <button
            type="button"
            class="mp-btn"
            onClick={() => {
              setLoad({ kind: 'loading' });
              void refresh();
            }}
          >
            Try again
          </button>
        )}
      </Shell>
    );
  }

  const b = load.b;
  const gone = b.status === 'cancelled';
  const deadline = formatDeadline(b.cancelDeadline);
  const statusDetail = STATUS_LABELS[b.status]
    ? statusWords(b.status, b.selfPickup)
    : '';
  return (
    <Shell>
      <p class="mp-hi">Hi {b.firstName}</p>
      <p class="mp-status" data-status={b.status}>
        <span class="sr-only">Status: </span>
        <strong>
          {STATUS_LABELS[b.status] ?? statusWords(b.status, b.selfPickup)}
        </strong>
      </p>
      {statusDetail && <p class="mp-status-detail">{statusDetail}</p>}
      {b.reference && (
        <p class="mp-reference">
          Booking reference <strong>{b.reference}</strong>
        </p>
      )}
      <div role="status" aria-live="polite">
        {done && <p class="mp-done">{done}</p>}
      </div>
      {problem && (
        <p class="error-box" role="alert">
          {problem}
        </p>
      )}
      {b.depositPayLink?.startsWith('https://') && (
        <p>
          <a
            class="mp-btn"
            href={b.depositPayLink}
            target="_blank"
            rel="noopener noreferrer"
          >
            Pay the deposit
          </a>
        </p>
      )}
      <Trip b={b} />
      {b.status === 'confirmed' && (
        <CalendarDownload
          booking={{
            ...b,
            dropAddress: b.selfPickup ? b.handoff?.address : b.dropoffLabel,
            collectionAddress: b.selfReturn
              ? b.handoff?.address
              : (b.pickupLabel ??
                (b.product === 'party' ? b.dropoffLabel : undefined)),
          }}
        />
      )}
      <Money
        b={b}
        token={token}
        refresh={() => {
          void refresh();
        }}
      />
      {mode === 'change' && (
        <Reschedule
          token={token}
          b={b}
          onBack={() => closeAction('change')}
          onMoved={(next) => {
            setMode('view');
            setProblem('');
            setDone('Done. Your booking has moved to the new dates.');
            show(next);
            void refresh();
          }}
          onFail={(err) => fail(err, false)}
        />
      )}
      {mode === 'cancel' && (
        <Cancel
          token={token}
          b={b}
          onBack={() => closeAction('cancel')}
          onChangeDates={() => setMode('change')}
          onCancelled={(message) => {
            setMode('view');
            setProblem('');
            setDone(message);
            void refresh();
          }}
          onFail={(err) => fail(err, true)}
        />
      )}
      {mode === 'view' && !gone && (
        <section class="mp-card" aria-labelledby="mp-manage">
          <h2 id="mp-manage">Need to change something?</h2>
          {b.canReschedule ? (
            <>
              <p>
                Free. You can change dates {b.reschedulesLeft} more{' '}
                {b.reschedulesLeft === 1 ? 'time' : 'times'}, up to{' '}
                {freeHours(b)} hours before {stopName(b.selfPickup)}
                {deadline && (
                  <>
                    {' '}
                    (until <strong>{deadline}</strong>)
                  </>
                )}
                .{b.depositPaid && ' Your deposit moves with you.'}
              </p>
              <button
                type="button"
                class="mp-btn"
                ref={changeAction}
                onClick={() => void openAction('change')}
              >
                Change dates
              </button>
            </>
          ) : (
            <p>{whyNoReschedule(b)}</p>
          )}
          {b.canCancel && (
            <>
              <p class="mp-policy">
                {b.depositPaid ? (
                  <>
                    {b.cancelPolicyText}
                    {deadline && (
                      <>
                        {' '}
                        Free cancellation ends <strong>{deadline}</strong>.
                      </>
                    )}
                  </>
                ) : (
                  'Nothing has been charged.'
                )}
              </p>
              <button
                type="button"
                class="mp-btn mp-btn--danger"
                ref={cancelAction}
                onClick={() => void openAction('cancel')}
              >
                Cancel booking
              </button>
            </>
          )}
        </section>
      )}
      <button
        type="button"
        class="mp-btn"
        disabled={signingOut}
        onClick={async () => {
          setSigningOut(true);
          try {
            await signOutReservation(token);
            latest.current++;
            clearBalanceManage();
            setLoad({ kind: 'unverified' });
          } catch {
            setProblem('Could not sign out. Try again.');
          } finally {
            setSigningOut(false);
          }
        }}
      >
        Sign out
      </button>
    </Shell>
  );
}

function Shell(props: { children: ComponentChildren }) {
  return (
    <>
      <SiteHeader />
      <main class="page mp">
        <h1>Your booking</h1>
        {props.children}
      </main>
    </>
  );
}
