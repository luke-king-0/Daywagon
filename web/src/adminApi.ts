// The admin API (/api/admin/*). Same-origin calls carry the HttpOnly session cookie on their own.

export class AdminError extends Error {
  constructor(
    public status: number,
    public code: string,
  ) {
    super(`admin request failed: ${status}`);
  }
}

async function call<T>(
  method: string,
  path: string,
  body?: unknown,
): Promise<T> {
  const init: RequestInit = { method, credentials: 'same-origin' };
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
    throw new AdminError(res.status, code);
  }
  return (await res.json()) as T;
}

export interface Challenge {
  challenge_id: string;
  options: unknown;
}

export interface Me {
  method: string;
  expires_at: string;
  devices: number;
  recovery_codes_remaining: number;
}

export interface Device {
  id: string;
  created_at: string;
  last_used_at: string | null;
}

export type StopKind = 'dropoff' | 'handoff_pickup' | 'pickup' | 'self_return';

export interface Stop {
  bookingId: string;
  kind: StopKind;
  windowId: string;
  windowLabel: string;
  status: string;
  customerName: string;
  customerPhone: string;
  address?: { label: string; lat: number; lng: number };
  packs: { bigTotes: number; smallTotes: number; dollies: number };
  handoffLabel?: string;
}

export interface DayCounts {
  date: string;
  dropoff: number;
  handoff_pickup: number;
  pickup: number;
  self_return: number;
  total: number;
  needsAttention: number;
}

export interface Place {
  label: string;
  lat: number;
  lng: number;
}

export interface BookingDetail {
  id: string;
  status: string;
  mode: string;
  plan: string;
  dropoffDate: string;
  dropoffWindowLabel: string;
  pickupDate: string;
  pickupWindowLabel: string;
  contact: { name: string; phone: string; email: string };
  notes: string;
  dropoff?: Place;
  pickup?: Place;
  selfPickup: boolean;
  selfReturn: boolean;
  handoff?: { label: string; address: string; instructions: string };
  packs: Stop['packs'];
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
  hasSession: boolean;
  createdAt: string;
}

export const adminApi = {
  me: () => call<Me>('GET', '/me'),
  enrolBegin: (token: string) =>
    call<Challenge>('POST', '/enrol/begin', { token }),
  enrolFinish: (token: string, challengeId: string, credential: unknown) =>
    call<{ status: string; recovery_codes?: string[] }>(
      'POST',
      '/enrol/finish',
      { token, challenge_id: challengeId, credential },
    ),
  loginBegin: () => call<Challenge>('POST', '/login/begin'),
  loginFinish: (challengeId: string, credential: unknown) =>
    call<{ status: string }>('POST', '/login/finish', {
      challenge_id: challengeId,
      credential,
    }),
  loginRecovery: (code: string) =>
    call<{ status: string; recovery_codes_remaining: number }>(
      'POST',
      '/login/recovery',
      { code },
    ),
  logout: () => call<{ status: string }>('POST', '/logout'),
  invite: () =>
    call<{ link: string; expires_at: string }>('POST', '/devices/invite'),
  regenerate: () =>
    call<{ recovery_codes: string[] }>('POST', '/recovery-codes/regenerate'),
  devices: () => call<{ devices: Device[] }>('GET', '/devices'),
  removeDevice: (id: string) =>
    call<{ status: string }>('DELETE', `/devices/${encodeURIComponent(id)}`),
  upcoming: (days = 14) =>
    call<{ from: string; to: string; days: DayCounts[] }>(
      'GET',
      `/upcoming?days=${days}`,
    ),
  day: (date: string) =>
    call<{ date: string; stops: Stop[] }>(
      'GET',
      `/day?date=${encodeURIComponent(date)}`,
    ),
  booking: (id: string) =>
    call<BookingDetail>('GET', `/bookings/${encodeURIComponent(id)}`),
};

// The enrol token inside an invite link ("<origin>/#/admin/enrol?token=…").
export function tokenFromLink(link: string): string {
  const hash = link.slice(link.indexOf('#'));
  return new URLSearchParams(hash.split('?')[1] ?? '').get('token') ?? '';
}
