import { useState } from 'preact/hooks';
import {
  adminApi,
  type ActionResult,
  type BalanceInfo,
  type BookingDetail,
  type ExtraKind,
} from './adminApi';
import { Confirm, balanceNote } from './AdminActions';
import { formatMoney } from './money';

const BALANCE_LABEL: Record<string, string> = {
  none: 'Nothing due',
  due: 'Due',
  charging: 'Charging (no answer yet)',
  paid: 'Paid',
  failed: 'Card declined',
  action_required: 'Card needs the customer',
};

export const balanceLabel = (status: string) =>
  BALANCE_LABEL[status] ?? status.replace(/_/g, ' ');

const EXTRA_LABEL: Record<ExtraKind, string> = {
  extension: 'Extension',
  late: 'Late return',
  damage: 'Damage',
};

const EXTRA_STATUS: Record<string, string> = {
  charging: 'No answer yet. Check Stripe before charging again',
  paid: 'Paid',
  failed: 'Declined. Handle by phone',
  action_required: 'Needs the customer. Handle by phone',
};

// Dollars typed by the owner to whole cents, or null when it is not a positive amount of at most 1,000 dollars.
export function parseDollars(text: string): number | null {
  const m = /^\s*\$?(\d{1,4})(?:\.(\d{1,2}))?\s*$/.exec(text);
  if (!m) return null;
  const cents = Number(m[1]) * 100 + Number((m[2] ?? '').padEnd(2, '0') || 0);
  return cents >= 1 && cents <= 100000 ? cents : null;
}

function BalanceStatusRows({ bal }: { bal: BalanceInfo }) {
  return (
    <dl>
      <div class="admin-row">
        <dt>Balance</dt>
        <dd>{formatMoney(bal.cents)}</dd>
      </div>
      <div class="admin-row">
        <dt>Status</dt>
        <dd>{balanceLabel(bal.status)}</dd>
      </div>
      {bal.attempts > 0 && (
        <div class="admin-row">
          <dt>Attempts</dt>
          <dd>
            {bal.attempts} of {bal.maxAttempts} automatic
          </dd>
        </div>
      )}
      {bal.errorKind && bal.status !== 'paid' && (
        <div class="admin-row">
          <dt>Last error</dt>
          <dd>{bal.errorKind.replace(/_/g, ' ')}</dd>
        </div>
      )}
      {bal.refunded && (
        <div class="admin-row">
          <dt>Refunded</dt>
          <dd>Yes</dd>
        </div>
      )}
    </dl>
  );
}

// The booking's balance and the owner's extra charges: charge the balance now, and add extension, late or damage
// charges to the saved card.
export function BalanceCard(props: {
  b: BookingDetail;
  busy: boolean;
  run: (
    call: () => Promise<ActionResult>,
    message: (r: ActionResult) => string,
  ) => void;
}) {
  const { b, busy, run } = props;
  const bal = b.balance;
  const [mode, setMode] = useState<'charge' | 'extra' | null>(null);
  const [kind, setKind] = useState<ExtraKind>('late');
  const [amount, setAmount] = useState('');
  const [note, setNote] = useState('');
  const [problem, setProblem] = useState('');
  if (!bal) return null;
  const canExtra = ['confirmed', 'delivered', 'collected'].includes(b.status);
  if (bal.status === 'none' && !canExtra && b.extras.length === 0) return null;

  const submitExtra = () => {
    const cents = parseDollars(amount);
    if (cents === null) {
      setProblem('Enter an amount from $0.01 to $1,000.');
      return;
    }
    setProblem('');
    run(
      async () => {
        const e = await adminApi.addCharge(b.id, {
          kind,
          amountCents: cents,
          note: note.trim() || undefined,
        });
        // Adapt the reply to the shared notice shape.
        return { id: b.id, status: e.status };
      },
      (r) =>
        r.status === 'paid'
          ? `${EXTRA_LABEL[kind]} charged ${formatMoney(cents)}.`
          : r.status === 'charging'
            ? 'No answer from Stripe yet. Check it before charging again.'
            : `The ${EXTRA_LABEL[kind].toLowerCase()} charge didn't go through. Handle it by phone.`,
    );
    setMode(null);
    setAmount('');
    setNote('');
  };

  return (
    <section class="admin-card" aria-label="Balance and extra charges">
      <h2 class="admin-window">Balance</h2>
      <BalanceStatusRows bal={bal} />
      {mode === null && (
        <div class="admin-actions">
          {bal.canCharge && (
            <button
              type="button"
              class="admin-btn"
              disabled={busy}
              onClick={() => setMode('charge')}
            >
              Charge balance now
            </button>
          )}
          {canExtra && (
            <button
              type="button"
              class="admin-btn"
              disabled={busy}
              onClick={() => setMode('extra')}
            >
              Add an extra charge
            </button>
          )}
        </div>
      )}
      {mode === 'charge' && (
        <Confirm
          question={`Charge the saved card ${formatMoney(bal.cents)} now?`}
          yes={`Yes, charge ${formatMoney(bal.cents)}`}
          busy={busy}
          onYes={() => {
            setMode(null);
            run(
              () => adminApi.chargeBalance(b.id),
              (r) =>
                r.balance === 'paid'
                  ? 'Balance charged.'
                  : `Balance not charged.${balanceNote(r)}`,
            );
          }}
          onNo={() => setMode(null)}
        />
      )}
      {mode === 'extra' && (
        <Confirm
          question="Charge the saved card an extra amount?"
          yes="Charge now"
          busy={busy}
          onYes={submitExtra}
          onNo={() => {
            setMode(null);
            setProblem('');
          }}
        >
          <div class="bf-field bf">
            <label for="extra-kind">What for</label>
            <select
              id="extra-kind"
              value={kind}
              onChange={(e) =>
                setKind((e.target as HTMLSelectElement).value as ExtraKind)
              }
            >
              <option value="extension">Extension</option>
              <option value="late">Late return</option>
              <option value="damage">Damage</option>
            </select>
          </div>
          <div class="bf-field bf">
            <label for="extra-amount">Amount in dollars</label>
            <input
              id="extra-amount"
              type="text"
              inputMode="decimal"
              value={amount}
              onInput={(e) => setAmount((e.target as HTMLInputElement).value)}
            />
          </div>
          <div class="bf-field bf">
            <label for="extra-note">
              Note <span class="bf-hint">(optional, only you see it)</span>
            </label>
            <input
              id="extra-note"
              type="text"
              maxLength={200}
              value={note}
              onInput={(e) => setNote((e.target as HTMLInputElement).value)}
            />
          </div>
          {problem && (
            <p class="hint error" role="alert">
              {problem}
            </p>
          )}
        </Confirm>
      )}
      {b.extras.length > 0 && (
        <>
          <h3 class="admin-window">Extra charges</h3>
          <ul class="admin-lines">
            {b.extras.map((e) => (
              <li key={e.id}>
                <span>
                  {EXTRA_LABEL[e.kind] ?? e.kind}
                  {e.note ? `: ${e.note}` : ''}
                  <br />
                  <span class="due">{EXTRA_STATUS[e.status] ?? e.status}</span>
                </span>
                <span>{formatMoney(e.amountCents)}</span>
              </li>
            ))}
          </ul>
        </>
      )}
    </section>
  );
}
