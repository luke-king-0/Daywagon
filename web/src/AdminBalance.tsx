import { useCallback, useEffect, useRef, useState } from 'preact/hooks';
import {
  AdminError,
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
  adjustment: 'Adjusted balance',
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
    <>
      <dl>
        <div class="admin-row">
          <dt>Balance</dt>
          <dd>{formatMoney(bal.cents)}</dd>
        </div>
        <div class="admin-row">
          <dt>Status</dt>
          <dd>{balanceLabel(bal.status)}</dd>
        </div>
        {bal.attempts > 0 && bal.status !== 'paid' && (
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
        {(bal.refunded || bal.refundStatus) && (
          <div class="admin-row">
            <dt>Balance refund</dt>
            <dd>
              {bal.refunded
                ? 'Refunded'
                : bal.refundStatus === 'failed'
                  ? 'Failed'
                  : 'Pending'}
            </dd>
          </div>
        )}
      </dl>
      {bal.status === 'action_required' && (
        <p class="due">
          Text the customer their manage link below so they can pay the balance.
        </p>
      )}
    </>
  );
}

// The booking's balance and the owner's extra charges: charge the balance now, and add extension, late or damage
// charges to the saved card.
type ExtraSubmission = {
  submissionId: string;
  kind: ExtraKind;
  amountCents: number;
  note?: string;
};

function readPendingExtra(key: string): ExtraSubmission | undefined {
  try {
    const saved = sessionStorage.getItem(key);
    return saved ? (JSON.parse(saved) as ExtraSubmission) : undefined;
  } catch {
    return undefined;
  }
}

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
  const [mode, setMode] = useState<
    'charge' | 'settle' | 'extra' | 'refund' | null
  >(null);
  const storageKey = `readyborrow.extra.${b.id}`;
  const [pending, setPending] = useState<ExtraSubmission | undefined>(() =>
    readPendingExtra(storageKey),
  );
  const pendingRef = useRef(pending);
  const [kind, setKind] = useState<ExtraKind>(pending?.kind ?? 'late');
  const [amount, setAmount] = useState(() =>
    pending ? (pending.amountCents / 100).toFixed(2) : '',
  );
  const [note, setNote] = useState(pending?.note ?? '');
  const [problem, setProblem] = useState('');
  const recovered =
    pending &&
    b.extras.some(
      (extra) =>
        extra.id === pending.submissionId && extra.status !== 'charging',
    );
  const active = recovered ? undefined : pending;
  const remember = useCallback(
    (submission: ExtraSubmission | undefined) => {
      pendingRef.current = submission;
      setPending(submission);
      try {
        if (submission)
          sessionStorage.setItem(storageKey, JSON.stringify(submission));
        else sessionStorage.removeItem(storageKey);
      } catch {
        // The open form still preserves the submission ID.
      }
    },
    [storageKey],
  );
  const resetExtra = useCallback(() => {
    remember(undefined);
    setAmount('');
    setNote('');
    setProblem('');
  }, [remember]);
  useEffect(() => {
    if (recovered) resetExtra();
  }, [recovered, resetExtra]);
  if (!bal) return null;
  const canExtra = ['delivered', 'collected'].includes(b.status);
  const canAdjust = Boolean(b.shortDelivery && bal.status === 'none');
  if (bal.status === 'none' && !canExtra && b.extras.length === 0) return null;

  const submitExtra = () => {
    if (recovered) {
      resetExtra();
      return;
    }
    const cents = parseDollars(amount);
    if (cents === null) {
      setProblem('Enter an amount from $0.01 to $1,000.');
      return;
    }
    setProblem('');
    const submission = pendingRef.current ?? {
      submissionId: crypto.randomUUID(),
      kind,
      amountCents: cents,
      note: note.trim() || undefined,
    };
    remember(submission);
    run(
      async () => {
        try {
          const e = await adminApi.addCharge(b.id, submission);
          if (e.status !== 'charging') {
            resetExtra();
            setMode(null);
          }
          return { id: b.id, status: e.status };
        } catch (err) {
          if (
            err instanceof AdminError &&
            err.status >= 400 &&
            err.status < 500 &&
            err.status !== 408 &&
            err.status !== 429
          ) {
            remember(undefined);
          }
          throw err;
        }
      },
      (r) =>
        r.status === 'paid'
          ? `${EXTRA_LABEL[submission.kind]} charged ${formatMoney(submission.amountCents)}.`
          : r.status === 'charging'
            ? 'The charge is still pending. Check its status here.'
            : `The ${EXTRA_LABEL[submission.kind].toLowerCase()} charge didn't go through. Handle it by phone.`,
    );
  };

  return (
    <section class="admin-card" aria-label="Balance and extra charges">
      <h2 class="admin-window">Balance</h2>
      <BalanceStatusRows bal={bal} />
      {b.status === 'confirmed' &&
        bal.status !== 'paid' &&
        bal.status !== 'none' && (
          <p class="due">
            {b.selfPickup ? 'Mark picked up' : 'Mark delivered'} before
            collecting the balance.
          </p>
        )}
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
          {bal.canSettle && (
            <button
              type="button"
              class="admin-btn"
              disabled={busy}
              onClick={() => setMode('settle')}
            >
              Mark balance settled
            </button>
          )}
          {bal.refundStatus === 'failed' && (
            <button
              type="button"
              class="admin-btn"
              disabled={busy}
              onClick={() => setMode('refund')}
            >
              Retry balance refund
            </button>
          )}
          {canExtra && (
            <button
              type="button"
              class="admin-btn"
              disabled={busy}
              onClick={() => setMode('extra')}
            >
              {active ? 'Check extra charge' : 'Add an extra charge'}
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
      {mode === 'settle' && (
        <Confirm
          question={`Clear the original ${formatMoney(bal.cents)} balance? Once cleared, you can charge an adjusted amount or leave it waived.`}
          yes="Yes, mark settled"
          busy={busy}
          onYes={() => {
            setMode(null);
            run(
              () => adminApi.settleBalance(b.id),
              (r) =>
                r.balance === 'paid'
                  ? 'Balance was already paid.'
                  : 'Original balance marked settled.',
            );
          }}
          onNo={() => setMode(null)}
        />
      )}
      {mode === 'refund' && (
        <Confirm
          question="Retry the balance refund?"
          yes="Retry balance refund"
          busy={busy}
          onNo={() => setMode(null)}
          onYes={() => {
            setMode(null);
            run(
              () => adminApi.refundBalance(b.id),
              (r) =>
                r.balanceRefundStatus === 'refunded'
                  ? 'Balance refunded.'
                  : r.balanceRefundStatus === 'failed'
                    ? 'The balance refund failed. Try again later.'
                    : 'The balance refund is pending.',
            );
          }}
        />
      )}
      {mode === 'extra' && (
        <Confirm
          question="Charge the saved card an extra amount?"
          yes={active ? 'Check charge' : 'Charge now'}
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
              disabled={!!active || busy}
              onChange={(e) =>
                setKind((e.target as HTMLSelectElement).value as ExtraKind)
              }
            >
              <option value="extension">Extension</option>
              <option value="late">Late return</option>
              <option value="damage">Damage</option>
              {canAdjust && (
                <option value="adjustment">Adjusted balance</option>
              )}
            </select>
          </div>
          <div class="bf-field bf">
            <label for="extra-amount">Amount in dollars</label>
            <input
              id="extra-amount"
              type="text"
              inputMode="decimal"
              value={amount}
              disabled={!!active || busy}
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
              disabled={!!active || busy}
              onInput={(e) => setNote((e.target as HTMLInputElement).value)}
            />
          </div>
          {problem && (
            <p class="hint error" role="alert">
              {problem}
            </p>
          )}
          {active && (
            <button
              type="button"
              class="link-button"
              disabled={busy}
              onClick={resetExtra}
            >
              Start over
            </button>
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
