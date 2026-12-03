import {
  ApiError,
  MONEY_TIMEOUT_MS,
  withTimeout,
  type ItemCounts,
} from '../api';

// The admin API (/api/admin/*). Same-origin calls carry the HttpOnly session cookie on their own.

export class AdminError extends ApiError {
  // where is the method and path only: never a body, a token or a query.
  constructor(
    status: number,
    public code: string,
    where = '',
  ) {
    super(status);
    this.message = `admin request${where ? ` ${where}` : ''} failed: ${status}`;
  }
}

async function call<T>(
  method: string,
  path: string,
  body?: unknown,
  timeoutMs?: number,
): Promise<T> {
  const init: RequestInit = {
    method,
    credentials: 'same-origin',
    signal: withTimeout(undefined, timeoutMs),
  };
  if (method !== 'GET') {
    // The server only takes JSON on state-changing calls, even when there is nothing to send.
    init.headers = { 'Content-Type': 'application/json' };
    init.body = JSON.stringify(body ?? {});
  }
  const res = await fetch(`/api/admin${path}`, init);
  if (!res.ok) {
    let code = '';
    try {
      code = ((await res.json()) as { error?: string }).error ?? '';
    } catch {
      // a non-JSON error body leaves the code empty
    }
    throw new AdminError(res.status, code, `${method} ${path.split('?')[0]}`);
  }
  if (res.status === 204) return undefined as T;
  return (await res.json()) as T;
}

export interface Challenge {
  challengeId: string;
  options: unknown;
}

export interface Me {
  method: string;
  expiresAt: string;
  devices: number;
  recoveryCodesRemaining: number;
}

export interface Device {
  id: string;
  createdAt: string;
  lastUsedAt: string | null;
  current?: boolean;
}

// "pickup" is the owner collecting the kit (Collection); "handoff_pickup" is the customer collecting it at the handoff
// spot; "handoff_return" is a timed party return appointment at the handoff spot. See stock.Trip in the Go API.
export type StopKind =
  'dropoff' | 'handoff_pickup' | 'pickup' | 'handoff_return' | 'self_return';

export interface Stop {
  startMinute?: number;
  endMinute?: number;
  bookingId: string;
  revision: number;
  kind: StopKind;
  windowId: string;
  windowLabel: string;
  status: string;
  customerName: string;
  customerPhone: string;
  address?: { label: string; lat: number; lng: number };
  packs: ItemCounts;
  // "party" on a party rental, which has items (chairs, tables6, coolers) and no tote packs.
  product?: string;
  items?: Record<string, number>;
  // Recorded outbound counts once delivered; collection quick actions use this as the baseline.
  countsOut?: Counts;
  shortDelivery?: boolean;
  handoffLabel?: string;
  // The balance state of a confirmed or delivered booking with a balance: due, charging, paid, failed or action_required.
  balanceStatus?: string;
}

export interface DayCounts {
  date: string;
  dropoff: number;
  handoffPickup: number;
  pickup: number;
  selfReturn: number;
  total: number;
  needsAttention: number;
}

export interface AdminPlace {
  label: string;
  lat: number;
  lng: number;
}

export interface BookingDetail {
  cancelFreeHours?: number;
  id: string;
  revision: number;
  status: string;
  mode: string;
  plan: string;
  dropoffDate: string;
  dropoffWindowLabel: string;
  pickupDate: string;
  pickupWindowLabel: string;
  contact: { name: string; phone: string; email: string };
  notes: string;
  dropoff?: AdminPlace;
  pickup?: AdminPlace;
  selfPickup: boolean;
  selfReturn: boolean;
  handoff?: { label: string; address: string; instructions: string };
  packs: ItemCounts;
  product?: string;
  items?: Record<string, number>;
  quote: {
    lines: { code: string; label: string; amountCents: number; why: string }[];
    subtotalCents: number;
    taxCents: number;
    totalCents: number;
    depositCents: number;
    dueLaterCents: number;
    needsReview: boolean;
  };
  depositCents: number;
  dueLaterCents: number;
  cardSaved: boolean;
  hasSavedCard?: boolean;
  hasSession: boolean;
  createdAt: string;
  // countsOut, countsReturned and missingItems are set once the kit is collected.
  countsOut?: Counts;
  countsReturned?: Counts;
  missingItems: boolean;
  shortDelivery?: boolean;
  // Admin actions in chronological order.
  history: HistoryEntry[];
  // Payment state. Stripe ids are never returned directly; duplicate-payment history entries include the PaymentIntent id in details.reason.
  depositPaid: boolean;
  depositPaidAt?: string;
  payLink?: string;
  refunded: boolean;
  refundedAt?: string;
  refundFailed: boolean;
  refundPending?: boolean;
  // The customer's manage link (/?manage=<token>), relative to the site.
  managePath?: string;
  balance: BalanceInfo;
  extras: ExtraCharge[];
}

export interface BalanceInfo {
  cents: number;
  // none, due, charging, paid, failed or action_required.
  status: string;
  attempts: number;
  maxAttempts: number;
  errorKind?: string;
  paidAt?: string;
  refunded: boolean;
  refundStatus?: string;
  // True when "Charge balance now" would make an attempt.
  canCharge: boolean;
  // True when a short delivery's paused original balance can be marked settled.
  canSettle?: boolean;
}

export type ExtraKind = 'extension' | 'late' | 'damage' | 'adjustment';

export interface ExtraCharge {
  id: string;
  kind: ExtraKind;
  amountCents: number;
  // charging, paid, failed or action_required.
  status: string;
  errorKind?: string;
  note?: string;
  createdAt: string;
}

// A count per item, keyed by item: bigTotes, smallTotes and dollies, or chairs, tables6 and coolers.
export type Counts = Record<string, number>;

export interface TripDates {
  dropoffDate: string;
  dropoffWindow: string;
  pickupDate: string;
  pickupWindow: string;
}

export interface HistoryEntry {
  action: string;
  at: string;
  details: {
    counts?: Counts;
    refund?: boolean;
    reason?: string;
    charged?: number;
    refunded?: number;
    // A customer reschedule's old and new dates, and a customer cancel's refund.
    from?: TripDates;
    to?: TripDates;
    refundCents?: number;
  };
}

export interface Block {
  windowId?: string;
  windowLabel?: string;
  date: string;
  reason: string;
  createdAt: string;
}

export interface BlockAdded {
  block: Block;
  existingStops: Stop[] | null;
  stopsUnavailable?: boolean;
}

export interface ActionResult {
  id: string;
  status: string;
  charged?: number;
  payLink?: string;
  refunded?: boolean;
  refundFailed?: boolean;
  refundPending?: boolean;
  balanceRefundFailed?: boolean;
  balanceRefundStatus?: string;
  missingItems?: boolean;
  // True when a party delivery left fewer items than were ordered.
  shortDelivery?: boolean;
  // How charging the balance ended on a delivered mark or "Charge balance now": paid, failed, action_required,
  // ambiguous (no answer from Stripe) or none.
  balance?: string;
}

export const adminApi = {
  me: () => call<Me>('GET', '/me'),
  enrolBegin: (token: string) =>
    call<Challenge>('POST', '/enrol/begin', { token }),
  enrolFinish: (token: string, challengeId: string, credential: unknown) =>
    call<{ status: string; recoveryCodes?: string[] }>(
      'POST',
      '/enrol/finish',
      { token, challengeId, credential },
    ),
  loginBegin: () => call<Challenge>('POST', '/login/begin'),
  loginFinish: (challengeId: string, credential: unknown) =>
    call<{ status: string }>('POST', '/login/finish', {
      challengeId,
      credential,
    }),
  loginRecovery: (code: string) =>
    call<{ status: string; recoveryCodesRemaining: number }>(
      'POST',
      '/login/recovery',
      { code },
    ),
  logout: () => call<{ status: string }>('POST', '/logout'),
  invite: () =>
    call<{ link: string; expiresAt: string }>('POST', '/devices/invite'),
  regenerate: () =>
    call<{ recoveryCodes: string[] }>('POST', '/recovery-codes/regenerate'),
  devices: () => call<{ devices: Device[] }>('GET', '/devices'),
  removeDevice: (id: string) =>
    call<{ status: string }>('DELETE', `/devices/${encodeURIComponent(id)}`),
  handoffReminders: () =>
    call<{
      reminders: {
        bookingId: string;
        date: string;
        customerName: string;
        selfPickup: boolean;
      }[];
    }>('GET', '/handoff-reminders'),
  upcoming: (days = 14, from?: string) => {
    const q = new URLSearchParams({ days: String(days) });
    if (from) q.set('from', from);
    return call<{ from: string; to: string; days: DayCounts[] }>(
      'GET',
      `/upcoming?${q.toString()}`,
    );
  },
  week: (from: string) =>
    call<{ date: string; stops: Stop[] }[]>(
      'GET',
      `/week?from=${encodeURIComponent(from)}`,
    ),
  day: (date: string) =>
    call<{
      date: string;
      windows?: { id: string; label: string }[];
      stops: Stop[];
    }>('GET', `/day?date=${encodeURIComponent(date)}`),
  booking: (id: string) =>
    call<BookingDetail>('GET', `/bookings/${encodeURIComponent(id)}`),
  // A party booking sends the count of each item left at the door.
  delivered: (id: string, revision: number, items?: Counts) =>
    act(id, 'delivered', items ? { revision, items } : { revision }),
  collected: (id: string, counts: Counts) => act(id, 'collected', counts),
  decline: (id: string, reason?: string) =>
    act(id, 'decline', reason ? { reason } : {}),
  approve: (id: string) => act(id, 'approve'),
  cancel: (id: string, refund: boolean, reason?: string) =>
    act(id, 'cancel', reason ? { refund, reason } : { refund }),
  refund: (id: string) => act(id, 'refund'),
  refundBalance: (id: string) => act(id, 'refund-balance'),
  chargeBalance: (id: string) => act(id, 'charge-balance'),
  settleBalance: (id: string) => act(id, 'settle-balance'),
  addCharge: (
    id: string,
    charge: {
      submissionId: string;
      kind: ExtraKind;
      amountCents: number;
      note?: string;
    },
  ) =>
    call<ExtraCharge>(
      'POST',
      `/bookings/${encodeURIComponent(id)}/charges`,
      charge,
      MONEY_TIMEOUT_MS,
    ),
  blocks: (from?: string, to?: string) => {
    const q = new URLSearchParams();
    if (from) q.set('from', from);
    if (to) q.set('to', to);
    const qs = q.toString();
    return call<{ from: string; to: string; blocks: Block[] }>(
      'GET',
      `/blocks${qs ? `?${qs}` : ''}`,
    );
  },
  addBlock: (date: string, reason?: string, windowId?: string) =>
    call<BlockAdded>('POST', '/blocks', {
      date,
      reason: reason || undefined,
      windowId: windowId || undefined,
    }),
  removeBlock: (date: string, windowId?: string) =>
    call<void>(
      'DELETE',
      `/blocks/${encodeURIComponent(date)}${windowId ? `?window=${encodeURIComponent(windowId)}` : ''}`,
    ),
};

// The server gives money calls 20 s and the Lambda stops at 25 s, so the client waits past both (MONEY_TIMEOUT_MS)
// and always sees the server's answer (or its timeout) rather than aborting at the same moment.
const MONEY_VERBS = [
  'approve',
  'cancel',
  'refund',
  'delivered',
  'charge-balance',
  'settle-balance',
  'refund-balance',
];

function act(id: string, verb: string, body?: unknown) {
  return call<ActionResult>(
    'POST',
    `/bookings/${encodeURIComponent(id)}/${verb}`,
    body,
    MONEY_VERBS.includes(verb) ? MONEY_TIMEOUT_MS : undefined,
  );
}

// The enrol token inside an invite link ("<origin>/#/admin/enrol?token=…").
export function tokenFromLink(link: string): string {
  const hash = link.slice(link.indexOf('#'));
  return new URLSearchParams(hash.split('?')[1] ?? '').get('token') ?? '';
}
