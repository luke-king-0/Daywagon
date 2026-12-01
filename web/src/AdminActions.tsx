import type { ComponentChildren } from 'preact';
import { useState } from 'preact/hooks';
import {
  AdminError,
  adminApi,
  type ActionResult,
  type BookingDetail,
  type Counts,
} from './adminApi';
import { CopyButton } from './CopyButton';
import { dollars } from './pricing';
import { stopName } from './wording';

export function actionError(e: unknown): string {
  if (e instanceof AdminError) {
    if (e.status === 409 && e.code === 'wrong_status')
      return 'This booking changed. Refresh.';
    if (e.status === 409 && e.code === 'no_deposit_on_record')
      return "No deposit payment is on record for this booking, so there's nothing to refund.";
    if (e.status === 503 && e.code === 'payments_unavailable')
      return "Payments aren't set up yet.";
    if (e.status === 502) return "Stripe didn't respond. Try again.";
    if (e.status >= 400 && e.status < 500)
      return "That didn't work. Check it and try again.";
  }
  return "Couldn't reach the server. Try again.";
}

export interface Notice {
  kind: 'ok' | 'error';
  text: string;
}

// Runs one admin action: a 401 ends the session, other failures become an error notice, and a success
// becomes the notice built from the reply. onDone runs after a success, a 409, no reply, or a 503
// hold_unavailable/booking_unavailable. A transient "Refreshing…" notice clears once onDone finishes.
export function useAction(
  onExpired: () => void,
  onDone: () => void | Promise<void>,
  setNotice: (
    n: Notice | null | ((cur: Notice | null) => Notice | null),
  ) => void,
) {
  const [busy, setBusy] = useState(false);
  async function run(
    call: () => Promise<ActionResult>,
    message: (r: ActionResult) => string,
  ) {
    setBusy(true);
    setNotice(null);
    try {
      const res = await call();
      setNotice({ kind: 'ok', text: message(res) });
      void onDone();
    } catch (e) {
      if (e instanceof AdminError && e.status === 401) onExpired();
      else {
        const known = e instanceof AdminError;
        // No reply, or a 503 that can follow a written status change: the booking may have moved, so look again.
        const maybeDone =
          !known ||
          (e.status === 503 &&
            (e.code === 'hold_unavailable' ||
              e.code === 'booking_unavailable'));
        const notice: Notice = {
          kind: 'error',
          text: known
            ? actionError(e)
            : 'No reply. The action may have gone through. Refreshing…',
        };
        setNotice(notice);
        if (maybeDone || (known && e.status === 409)) {
          const done = onDone();
          if (!known) {
            void Promise.resolve(done).then(() =>
              setNotice((cur) => (cur === notice ? null : cur)),
            );
          }
        }
      }
    } finally {
      setBusy(false);
    }
  }
  return { busy, run };
}

export function NoticeBar(props: { notice: Notice | null }) {
  const n = props.notice;
  // The region stays in the page so a screen reader announces the text when it appears.
  return (
    <div role={n?.kind === 'error' ? 'alert' : 'status'}>
      {n && (
        <p class={n.kind === 'error' ? 'hint error' : 'hint ok admin-notice'}>
          {n.text}
        </p>
      )}
    </div>
  );
}

export function Confirm(props: {
  question: string;
  yes: string;
  busy: boolean;
  onYes: () => void;
  onNo: () => void;
  danger?: boolean;
  children?: ComponentChildren;
}) {
  return (
    <div class="admin-confirm" role="group" aria-label={props.question}>
      <p>
        <strong>{props.question}</strong>
      </p>
      {props.children}
      <div class="admin-actions">
        <button
          type="button"
          class={props.danger ? 'admin-btn admin-btn--danger' : 'cta'}
          disabled={props.busy}
          onClick={props.onYes}
        >
          {props.yes}
        </button>
        <button
          type="button"
          class="link-button"
          disabled={props.busy}
          onClick={props.onNo}
        >
          Not yet
        </button>
      </div>
    </div>
  );
}

const MAX_COUNT = 200;

const COUNT_ROWS: { key: keyof Counts; label: string; noun: string }[] = [
  { key: 'bigTotes', label: 'Big totes', noun: 'big totes' },
  { key: 'smallTotes', label: 'Small totes', noun: 'small totes' },
  { key: 'dollies', label: 'Dollies', noun: 'dollies' },
];

// What is short, as one line per item: "Big totes: 1 back of 2, 1 short".
export function shortfalls(out: Counts, back: Counts): string[] {
  return COUNT_ROWS.filter((r) => back[r.key] < out[r.key]).map(
    (r) =>
      `${r.label}: ${back[r.key]} back of ${out[r.key]}, ${out[r.key] - back[r.key]} short`,
  );
}

// Count steppers prefilled with what went out, and a live warning for anything below it.
export function CountForm(props: {
  out: Counts;
  yes: string;
  busy: boolean;
  onSubmit: (c: Counts) => void;
  onCancel: () => void;
}) {
  const { out } = props;
  const [back, setBack] = useState<Counts>({ ...out });
  const set = (key: keyof Counts, n: number) =>
    setBack({ ...back, [key]: Math.max(0, Math.min(MAX_COUNT, n || 0)) });
  const short = shortfalls(out, back);
  return (
    <div class="admin-confirm" role="group" aria-label="Count what came back">
      <p>
        <strong>How many came back?</strong>
      </p>
      {COUNT_ROWS.map((r) => (
        <div class="admin-count-row" key={r.key}>
          <span class="addon-text">
            <span class="addon-label">{r.label}</span>
            <span class="addon-price">{out[r.key]} went out</span>
          </span>
          <span class="stepper">
            <button
              type="button"
              aria-label={`Fewer ${r.noun} back`}
              disabled={back[r.key] <= 0}
              onClick={() => set(r.key, back[r.key] - 1)}
            >
              −
            </button>
            <span class="count" aria-label={`${r.label} back`}>
              {back[r.key]}
            </span>
            <button
              type="button"
              aria-label={`More ${r.noun} back`}
              disabled={back[r.key] >= MAX_COUNT}
              onClick={() => set(r.key, back[r.key] + 1)}
            >
              +
            </button>
          </span>
        </div>
      ))}
      <div role="status">
        {short.length > 0 && (
          <div class="admin-warn">
            <strong>Something is short</strong>
            <ul>
              {short.map((s) => (
                <li key={s}>{s}</li>
              ))}
            </ul>
            <span>It will be flagged on the booking.</span>
          </div>
        )}
      </div>
      <div class="admin-actions">
        <button
          type="button"
          class="cta"
          disabled={props.busy}
          onClick={() => props.onSubmit(back)}
        >
          {props.yes}
        </button>
        <button
          type="button"
          class="link-button"
          disabled={props.busy}
          onClick={props.onCancel}
        >
          Not yet
        </button>
      </div>
    </div>
  );
}

// What the owner is told about the balance after a delivered mark or "Charge balance now".
export function balanceNote(r: ActionResult): string {
  switch (r.balance) {
    case 'paid':
      return ' Balance charged.';
    case 'failed':
    case 'action_required':
      return " The balance couldn't be charged: see the booking.";
    case 'ambiguous':
      return " The balance charge didn't get an answer. It will be retried: see the booking.";
  }
  return '';
}

export const deliveredWords = (self: boolean) =>
  self
    ? {
        button: 'Mark handed over',
        yes: 'Yes, mark handed over',
        done: 'Marked handed over.',
      }
    : {
        button: 'Mark delivered',
        yes: 'Yes, mark delivered',
        done: 'Marked delivered.',
      };

export const collectedWords = (self: boolean) =>
  self
    ? {
        button: 'Mark returned',
        yes: 'Yes, mark returned',
        done: 'Marked returned.',
      }
    : {
        button: 'Mark collected',
        yes: 'Yes, mark collected',
        done: 'Marked collected.',
      };

export const collectedMessage = (self: boolean) => (r: ActionResult) =>
  collectedWords(self).done +
  (r.missingItems ? ' Something is short: see the booking.' : '');

function CancelForm(props: {
  b: BookingDetail;
  busy: boolean;
  onSubmit: (refund: boolean, reason: string) => void;
  onCancel: () => void;
}) {
  const paid = !!props.b.depositPaid;
  const [choice, setChoice] = useState<'refund' | 'keep' | null>(null);
  const [reason, setReason] = useState('');
  const deposit = dollars(props.b.depositCents);
  return (
    <form
      class="admin-confirm bf"
      aria-label="Cancel this booking"
      onSubmit={(e) => {
        e.preventDefault();
        if (paid && !choice) return;
        props.onSubmit(paid && choice === 'refund', reason.trim());
      }}
    >
      <p>
        <strong>Cancel this booking?</strong>
      </p>
      <p class="due">
        Our terms: full deposit back if cancelled 72+ hours before{' '}
        {stopName(props.b.selfPickup)}, or if we can't serve the booking.
      </p>
      {paid ? (
        <fieldset class="admin-choice">
          <legend>What happens to the deposit?</legend>
          <label>
            <input
              type="radio"
              name="refund-choice"
              checked={choice === 'refund'}
              onChange={() => setChoice('refund')}
            />
            Refund the {deposit} deposit
          </label>
          <label>
            <input
              type="radio"
              name="refund-choice"
              checked={choice === 'keep'}
              onChange={() => setChoice('keep')}
            />
            Keep the deposit
          </label>
        </fieldset>
      ) : (
        <p class="due">
          No deposit was paid for this booking, so there is nothing to refund.
        </p>
      )}
      <div class="bf-field">
        <label for="cancel-reason">
          Reason <span class="bf-hint">(optional)</span>
        </label>
        <input
          id="cancel-reason"
          type="text"
          maxLength={500}
          value={reason}
          onInput={(e) => setReason((e.target as HTMLInputElement).value)}
        />
      </div>
      <div class="admin-actions">
        <button
          type="submit"
          class="admin-btn admin-btn--danger"
          disabled={props.busy || (paid && !choice)}
        >
          Yes, cancel booking
        </button>
        <button
          type="button"
          class="link-button"
          disabled={props.busy}
          onClick={props.onCancel}
        >
          Not yet
        </button>
      </div>
    </form>
  );
}

export function smsLink(phone: string, body: string): string {
  const n = phone.replace(/[^\d+]/g, '');
  return `sms:${n}?&body=${encodeURIComponent(body)}`;
}

function PayLink(props: { b: BookingDetail; link: string }) {
  const { b, link } = props;
  const first = b.contact.name.split(' ')[0] || 'there';
  const msg = `Hi ${first}, here is the link to pay your ${dollars(b.depositCents)} ReadyBorrow deposit: ${link}`;
  return (
    <div class="admin-confirm">
      <p>
        <strong>Waiting for the customer to pay</strong>
      </p>
      <p class="admin-link-text">{link}</p>
      <div class="admin-actions">
        <CopyButton text={link} label="Copy pay link" />
        <a
          class="admin-btn admin-btn--link"
          href={smsLink(b.contact.phone, msg)}
        >
          Text the pay link
        </a>
      </div>
    </div>
  );
}

type Mode =
  | 'delivered'
  | 'collected'
  | 'approve'
  | 'decline'
  | 'newlink'
  | 'cancel'
  | 'refund'
  | null;

// The action buttons that fit a booking's status, each with its confirm step.
export function BookingActions(props: {
  b: BookingDetail;
  busy: boolean;
  run: (
    call: () => Promise<ActionResult>,
    message: (r: ActionResult) => string,
  ) => void;
}) {
  const { b, busy, run } = props;
  const [mode, setMode] = useState<Mode>(null);
  const [reason, setReason] = useState('');
  const back = () => setMode(null);
  const dep = dollars(b.depositCents);
  const del = deliveredWords(b.selfPickup);
  const col = collectedWords(b.selfReturn);
  const payMessage = (r: ActionResult) =>
    r.charged !== undefined
      ? `Charged ${dollars(r.charged)}`
      : 'Card needs the customer: text them the pay link';

  const btn = (m: Exclude<Mode, null>, label: string, danger = false) => (
    <button
      type="button"
      class={danger ? 'admin-btn admin-btn--danger' : 'admin-btn'}
      onClick={() => setMode(m)}
    >
      {label}
    </button>
  );

  let buttons: ComponentChildren = null;
  let panel: ComponentChildren = null;
  switch (b.status) {
    case 'confirmed':
      buttons = (
        <>
          {btn('delivered', del.button)}
          {btn('cancel', 'Cancel booking', true)}
        </>
      );
      break;
    case 'delivered':
      buttons = (
        <>
          {btn('collected', col.button)}
          {btn('cancel', 'Cancel booking', true)}
        </>
      );
      break;
    case 'pending_review':
      buttons = (
        <>
          {b.cardSaved && btn('approve', `Approve and charge ${dep}`)}
          {btn('decline', 'Decline', true)}
        </>
      );
      if (!b.cardSaved)
        panel = (
          <p class="due">No card is saved yet, so this can't be approved.</p>
        );
      break;
    case 'awaiting_payment':
      buttons = (
        <>
          {btn('newlink', 'Make a new pay link')}
          {btn('cancel', 'Cancel booking', true)}
        </>
      );
      break;
    case 'cancelled':
      if (b.refundFailed) buttons = btn('refund', 'Retry deposit refund');
      break;
  }
  if (b.status === 'awaiting_payment' && b.payLink)
    panel = <PayLink b={b} link={b.payLink} />;
  if (!buttons && !panel) return null;

  if (mode === 'delivered')
    panel = (
      <Confirm
        question={`${del.button}?`}
        yes={del.yes}
        busy={busy}
        onYes={() =>
          run(
            () => adminApi.delivered(b.id, b.revision),
            (r) => del.done + balanceNote(r),
          )
        }
        onNo={back}
      />
    );
  else if (mode === 'collected')
    panel = (
      <CountForm
        out={b.countsOut ?? b.packs}
        yes={col.yes}
        busy={busy}
        onSubmit={(c) =>
          run(() => adminApi.collected(b.id, c), collectedMessage(b.selfReturn))
        }
        onCancel={back}
      />
    );
  else if (mode === 'approve' || mode === 'newlink')
    panel = (
      <Confirm
        question={
          mode === 'approve'
            ? `Charge the saved card ${dep}?`
            : 'Make a new pay link? The old link stops working.'
        }
        yes={mode === 'approve' ? `Yes, charge ${dep}` : 'Yes, make a new link'}
        busy={busy}
        onYes={() => run(() => adminApi.approve(b.id), payMessage)}
        onNo={back}
      />
    );
  else if (mode === 'decline')
    panel = (
      <Confirm
        question="Decline this booking?"
        yes="Yes, decline"
        danger
        busy={busy}
        onYes={() =>
          run(
            () => adminApi.decline(b.id, reason.trim()),
            () => 'Declined.',
          )
        }
        onNo={back}
      >
        <div class="bf-field bf">
          <label for="decline-reason">
            Reason <span class="bf-hint">(optional)</span>
          </label>
          <input
            id="decline-reason"
            type="text"
            maxLength={500}
            value={reason}
            onInput={(e) => setReason((e.target as HTMLInputElement).value)}
          />
        </div>
      </Confirm>
    );
  else if (mode === 'cancel')
    panel = (
      <CancelForm
        b={b}
        busy={busy}
        onCancel={back}
        onSubmit={(refund, why) =>
          run(
            () => adminApi.cancel(b.id, refund, why),
            (r) =>
              r.balanceRefundFailed
                ? 'Cancelled, but the balance refund failed. Retry it in the Balance card.'
                : r.refundFailed
                  ? 'Cancelled, but the refund failed. Retry below.'
                  : r.refunded
                    ? 'Cancelled. Refund sent.'
                    : b.depositPaid
                      ? 'Cancelled. Deposit kept.'
                      : 'Cancelled. Nothing was charged.',
          )
        }
      />
    );
  else if (mode === 'refund')
    panel = (
      <Confirm
        question={`Retry the ${dep} refund?`}
        yes="Yes, retry the refund"
        busy={busy}
        onYes={() =>
          run(
            () => adminApi.refund(b.id),
            (r) =>
              r.refundFailed
                ? 'The refund failed again. Try again later.'
                : 'Refund sent.',
          )
        }
        onNo={back}
      />
    );

  return (
    <section class="admin-card" aria-label="Actions">
      <h2 class="admin-window">Actions</h2>
      {mode === null && buttons && <div class="admin-actions">{buttons}</div>}
      {panel}
    </section>
  );
}

// The quick button on a day-view stop card, for the stop whose status it moves on. Collected opens the counts.
export function quickKind(
  kind: string,
  status: string,
): 'delivered' | 'collected' | null {
  if (
    (kind === 'dropoff' || kind === 'handoff_pickup') &&
    status === 'confirmed'
  )
    return 'delivered';
  if ((kind === 'pickup' || kind === 'self_return') && status === 'delivered')
    return 'collected';
  return null;
}

export function QuickAction(props: {
  bookingId: string;
  revision: number;
  kind: string;
  status: string;
  name: string;
  packs: Counts;
  busy: boolean;
  run: (
    call: () => Promise<ActionResult>,
    message: (r: ActionResult) => string,
  ) => void;
}) {
  const [open, setOpen] = useState(false);
  const q = quickKind(props.kind, props.status);
  if (!q) return null;
  const self = props.kind === 'handoff_pickup' || props.kind === 'self_return';
  const del = deliveredWords(self);
  const col = collectedWords(self);
  const label =
    q === 'delivered'
      ? self
        ? 'Handed over'
        : 'Delivered'
      : self
        ? 'Returned'
        : 'Collected';
  const who = `${props.name}: `;
  if (!open)
    return (
      <button
        type="button"
        class="admin-btn"
        aria-label={`${label} for ${props.name}`}
        onClick={() => setOpen(true)}
      >
        {label}
      </button>
    );
  if (q === 'delivered')
    return (
      <Confirm
        question={`${del.button}?`}
        yes={del.yes}
        busy={props.busy}
        onYes={() =>
          props.run(
            () => adminApi.delivered(props.bookingId, props.revision),
            (r) => who + del.done + balanceNote(r),
          )
        }
        onNo={() => setOpen(false)}
      />
    );
  return (
    <CountForm
      out={props.packs}
      yes={col.yes}
      busy={props.busy}
      onSubmit={(c) =>
        props.run(
          () => adminApi.collected(props.bookingId, c),
          (r) => who + collectedMessage(self)(r),
        )
      }
      onCancel={() => setOpen(false)}
    />
  );
}
