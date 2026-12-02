import { useState } from 'preact/hooks';
import {
  AdminError,
  adminApi,
  type Block,
  type BlockAdded,
  type Stop,
} from './adminApi';
import { LoadState, Title, useAdminData } from './AdminParts';
import { formatLongDay, todayInNewYork } from '../shared/dates';
import { KIND_LABEL } from './AdminViews';

const blockKey = (b: Block) => b.date + '#' + (b.windowId ?? '');
const blockLabel = (b: Block) =>
  [formatLongDay(b.date), b.windowLabel || b.windowId]
    .filter(Boolean)
    .join(', ');

function blockError(e: unknown): string {
  if (e instanceof AdminError) {
    if (e.status === 400 && e.code === 'invalid_date')
      return 'Pick today or a later date.';
    if (e.status === 400 && e.code === 'invalid_window')
      return 'Pick a time window offered on that date, or choose Whole day.';
    if (e.status === 400 && e.code === 'invalid_reason')
      return 'That reason is too long.';
    if (e.status === 503)
      return "Blocked dates aren't available right now. Try again.";
  }
  return "Couldn't reach the server. Try again.";
}

const DONE_STATUSES = new Set(['collected', 'cancelled', 'declined']);

function StopsWarning(props: { added: BlockAdded }) {
  const { added } = props;
  const stops: Stop[] = (added.existingStops ?? []).filter(
    (s) => !DONE_STATUSES.has(s.status),
  );
  if (added.stopsUnavailable)
    return (
      <p class="admin-warn" role="alert">
        Couldn't load that day's stops; check the day view.{' '}
        <a href={`#/admin/day/${added.block.date}`}>Open the day</a>
      </p>
    );
  if (stops.length === 0) return null;
  return (
    <div class="admin-warn" role="alert">
      <p>
        {stops.length === 1
          ? "You have 1 stop that day. It's still booked. Cancel it from the booking if needed."
          : `You have ${stops.length} stops that day. They're still booked. Cancel them from the booking if needed.`}
      </p>
      <ul>
        {stops.map((s) => (
          <li key={`${s.bookingId}-${s.kind}`}>
            <a href={`#/admin/booking/${s.bookingId}`}>
              {s.customerName}, {KIND_LABEL[s.kind] ?? s.kind}
            </a>
          </li>
        ))}
      </ul>
    </div>
  );
}

export function AdminBlocks(props: { onExpired: () => void }) {
  const state = useAdminData(() => adminApi.blocks(), [], props.onExpired);
  const [date, setDate] = useState('');
  const [windowId, setWindowId] = useState('');
  const day = useAdminData(
    () => (date ? adminApi.day(date) : Promise.resolve(null)),
    [date],
    props.onExpired,
  );
  const [reason, setReason] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [added, setAdded] = useState<BlockAdded | null>(null);
  const [removing, setRemoving] = useState('');
  const today = todayInNewYork();

  // A 401 ends the session; anything else becomes the message.
  async function attempt(fn: () => Promise<void>) {
    setBusy(true);
    setError('');
    try {
      await fn();
    } catch (e) {
      if (e instanceof AdminError && e.status === 401) props.onExpired();
      else setError(blockError(e));
    } finally {
      setBusy(false);
    }
  }

  function add(ev: Event) {
    ev.preventDefault();
    if (!date || date < today) {
      setError('Pick today or a later date.');
      return;
    }
    setAdded(null);
    return attempt(async () => {
      const res = await adminApi.addBlock(date, reason.trim(), windowId);
      setAdded(res);
      setDate('');
      setWindowId('');
      setReason('');
      state.reload();
    });
  }

  function remove(b: Block) {
    setAdded(null);
    return attempt(async () => {
      await adminApi.removeBlock(b.date, b.windowId);
      setRemoving('');
      state.reload();
    });
  }

  return (
    <div class="step-panel">
      <div class="step-nav">
        <a class="step-back" href="#/admin">
          ← All days
        </a>
      </div>
      <Title>Blocked dates</Title>
      <p class="due">
        A blocked day takes no new bookings. Bookings already made stay.
      </p>
      <form class="admin-card bf" aria-label="Add a block" onSubmit={add}>
        <h2 class="admin-window">Add a block</h2>
        <div class="bf-field">
          <label for="block-date">Date</label>
          <input
            id="block-date"
            type="date"
            min={today}
            required
            value={date}
            onInput={(e) => {
              setDate((e.target as HTMLInputElement).value);
              setWindowId('');
            }}
          />
        </div>
        <div class="bf-field">
          <label for="block-window">Time window</label>
          <select
            id="block-window"
            value={windowId}
            onChange={(e) => setWindowId(e.currentTarget.value)}
          >
            <option value="">Whole day</option>
            {day.data?.date === date &&
              day.data.windows?.map((w) => (
                <option key={w.id} value={w.id}>
                  {w.label}
                </option>
              ))}
          </select>
          {day.failed && (
            <button type="button" onClick={day.reload}>
              Retry loading windows
            </button>
          )}
        </div>
        <div class="bf-field">
          <label for="block-reason">
            Reason <span class="bf-hint">(optional)</span>
          </label>
          <input
            id="block-reason"
            type="text"
            maxLength={500}
            value={reason}
            onInput={(e) => setReason((e.target as HTMLInputElement).value)}
          />
        </div>
        <button type="submit" class="cta" disabled={busy}>
          Add block
        </button>
      </form>
      {error && (
        <p class="hint error" role="alert">
          {error}
        </p>
      )}
      {added && (
        <>
          <p class="hint ok admin-notice" role="status">
            Blocked {blockLabel(added.block)}.
          </p>
          <StopsWarning added={added} />
        </>
      )}
      <h2 class="admin-window">Next 90 days</h2>
      <LoadState state={state}>
        {state.data && state.data.blocks.length === 0 ? (
          <p class="due">No blocked dates.</p>
        ) : (
          <ul class="admin-list">
            {state.data?.blocks.map((b) => (
              <li key={blockKey(b)} class="admin-card">
                <strong>{blockLabel(b)}</strong>
                {b.reason && <span class="admin-reason">{b.reason}</span>}
                {removing === blockKey(b) ? (
                  <div
                    class="admin-confirm"
                    role="group"
                    aria-label={`Remove the block on ${blockLabel(b)}`}
                  >
                    <div class="admin-actions">
                      <button
                        type="button"
                        class="admin-btn admin-btn--danger"
                        disabled={busy}
                        onClick={() => remove(b)}
                      >
                        Yes, remove block
                      </button>
                      <button
                        type="button"
                        class="link-button"
                        disabled={busy}
                        onClick={() => setRemoving('')}
                      >
                        Not yet
                      </button>
                    </div>
                  </div>
                ) : (
                  <button
                    type="button"
                    class="admin-btn"
                    aria-label={`Remove block on ${blockLabel(b)}`}
                    onClick={() => setRemoving(blockKey(b))}
                  >
                    Remove
                  </button>
                )}
              </li>
            ))}
          </ul>
        )}
      </LoadState>
    </div>
  );
}
