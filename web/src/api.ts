// ApiError carries the HTTP status so callers can tell 404 from an outage.
export class ApiError extends Error {
  constructor(public status: number) {
    super(`request failed: ${status}`);
  }
}

export interface MapConfig {
  styleUrl: string;
  stage: string;
  hub: { lat: number; lng: number };
}

export interface Suggestion {
  placeId: string;
  label: string;
}

export interface Place extends Suggestion {
  lat: number;
  lng: number;
}

const REQUEST_TIMEOUT_MS = 10_000;

// The caller's signal plus a timeout, so a hung request ends in the caller's error state.
function withTimeout(signal?: AbortSignal): AbortSignal {
  if (
    typeof AbortSignal.any === 'function' &&
    typeof AbortSignal.timeout === 'function'
  ) {
    const timeout = AbortSignal.timeout(REQUEST_TIMEOUT_MS);
    return signal ? AbortSignal.any([signal, timeout]) : timeout;
  }
  const ctrl = new AbortController();
  const timer = setTimeout(() => ctrl.abort(), REQUEST_TIMEOUT_MS);
  const stop = () => {
    clearTimeout(timer);
    ctrl.abort();
  };
  if (signal?.aborted) stop();
  else signal?.addEventListener('abort', stop, { once: true });
  return ctrl.signal;
}

async function getJSON<T>(url: string, signal?: AbortSignal): Promise<T> {
  const res = await fetch(url, { signal: withTimeout(signal) });
  if (!res.ok) throw new ApiError(res.status);
  return (await res.json()) as T;
}

export function getMapConfig(): Promise<MapConfig> {
  return getJSON<MapConfig>('/api/map-config');
}

export async function suggestPlaces(
  q: string,
  signal?: AbortSignal,
): Promise<Suggestion[]> {
  const body = await getJSON<{ suggestions: Suggestion[] }>(
    `/api/places/suggest?q=${encodeURIComponent(q)}`,
    signal,
  );
  return body.suggestions;
}

export function resolvePlace(id: string, signal?: AbortSignal): Promise<Place> {
  return getJSON<Place>(`/api/places/${encodeURIComponent(id)}`, signal);
}

export interface PricingPlan {
  code: string;
  name: string;
  extraCents: number;
  // The most days between drop-off and pickup on this plan.
  days: number;
}

export interface PricingAddOn {
  key: 'bigTotes' | 'smallTotes' | 'dollies';
  qty: number;
  priceCents: number;
  max: number;
}

// The price list the API quotes from, so the page never restates the numbers.
export interface Pricing {
  freeRoadMiles: number;
  perMileCents: number;
  reviewRoadMiles: number;
  baseCents: number;
  selfReturnDiscountCents: number;
  depositCents: number;
  plans: PricingPlan[];
  addOns: PricingAddOn[];
  version: string;
}

export function getPricing(): Promise<Pricing> {
  return getJSON<Pricing>('/api/pricing');
}

export interface LatLng {
  lat: number;
  lng: number;
}

export interface QuoteRequest {
  dropoff: LatLng;
  pickup?: LatLng;
  selfReturn: boolean;
  plan: '1w' | '2w';
  addOns: { bigTotes: number; smallTotes: number; dollies: number };
}

export interface QuoteLine {
  code: string;
  label: string;
  amountCents: number;
  why: string;
}

export interface QuoteTrip {
  kind: 'dropoff' | 'pickup';
  roadMiles: number;
  billedMiles: number;
  billableMiles: number;
  feeCents: number;
  needsReview: boolean;
  freePath: [number, number][];
  paidPath: [number, number][];
}

export interface Quote {
  lines: QuoteLine[];
  trips: QuoteTrip[];
  subtotalCents: number;
  taxCents: number;
  totalCents: number;
  depositCents: number;
  dueLaterCents: number;
  needsReview: boolean;
  pricingVersion: string;
}

// RequestError carries the API's snake_case error code (e.g. route_unavailable). The code is '' when the body had none.
export class RequestError extends ApiError {
  constructor(
    status: number,
    public code: string,
  ) {
    super(status);
  }
}

// Reads the API's {"error": code} body into a RequestError.
async function failure(res: Response): Promise<RequestError> {
  let code = '';
  try {
    code = ((await res.json()) as { error?: string }).error ?? '';
  } catch {
    // a non-JSON error body (e.g. a gateway 502) leaves the code empty
  }
  return new RequestError(res.status, code);
}

async function postJSON<T>(
  url: string,
  body: unknown,
  signal?: AbortSignal,
): Promise<T> {
  const res = await fetch(url, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
    signal: withTimeout(signal),
  });
  if (!res.ok) throw await failure(res);
  return (await res.json()) as T;
}

export function quote(req: QuoteRequest, signal?: AbortSignal): Promise<Quote> {
  return postJSON<Quote>('/api/quote', req, signal);
}

export interface AvailabilityWindow {
  id: string;
  label: string;
}

// One calendar day. date is a plain YYYY-MM-DD. A booking D to P is feasible when fits holds on D..P-1 and
// pickupFits holds on P.
export interface AvailabilityDay {
  date: string;
  windows: AvailabilityWindow[];
  available: boolean;
  fits: boolean;
  pickupFits: boolean;
}

export async function getAvailability(
  from: string,
  to: string,
  addOns: QuoteRequest['addOns'],
  signal?: AbortSignal,
): Promise<AvailabilityDay[]> {
  const qs = new URLSearchParams({
    from,
    to,
    bigTotes: String(addOns.bigTotes),
    smallTotes: String(addOns.smallTotes),
    dollies: String(addOns.dollies),
  });
  const body = await getJSON<{ days: AvailabilityDay[] }>(
    `/api/availability?${qs}`,
    signal,
  );
  return body.days;
}

export interface HoldRequest {
  dropoffDate: string;
  dropoffWindow: string;
  pickupDate: string;
  pickupWindow: string;
  plan: QuoteRequest['plan'];
  selfReturn: boolean;
  addOns: QuoteRequest['addOns'];
}

export interface Hold {
  holdId: string;
  expiresAt: string;
}

// Gives a hold's stock back. The server answers 204 for a released, expired or unknown hold too. keepalive lets the
// request finish while the page unloads.
export async function releaseHold(id: string): Promise<void> {
  const res = await fetch(`/api/holds/${encodeURIComponent(id)}`, {
    method: 'DELETE',
    keepalive: true,
    signal: withTimeout(),
  });
  if (!res.ok) throw await failure(res);
}

// A 409 (sold_out) or 503 (hold_busy, hold_unavailable) rejects with a RequestError carrying that status and code.
export function createHold(
  req: HoldRequest,
  signal?: AbortSignal,
): Promise<Hold> {
  return postJSON<Hold>('/api/holds', req, signal);
}

export interface BookingRequest {
  holdId: string;
  plan: QuoteRequest['plan'];
  selfReturn: boolean;
  addOns: QuoteRequest['addOns'];
  dropoff: { placeId: string };
  pickup?: { placeId: string };
  contact: { name: string; phone: string; email: string };
  notes?: string;
  dropoffDate: string;
  dropoffWindow: string;
  pickupDate: string;
  pickupWindow: string;
}

export interface BookingCreated {
  bookingId: string;
  checkoutUrl: string;
}

// A failure rejects with a RequestError: 400 invalid_contact, invalid_hold or invalid_location, 409 hold_expired or
// hold_mismatch, 502 or 503 payments_unavailable, 503 hold_unavailable or booking_unavailable, plus the quote error
// codes. A repeat request for a booking already waiting on payment returns 200 with the same body.
export function createBooking(
  req: BookingRequest,
  signal?: AbortSignal,
): Promise<BookingCreated> {
  return postJSON<BookingCreated>('/api/bookings', req, signal);
}

export type BookingStatus =
  | 'pending_payment'
  | 'pending_review'
  | 'confirmed'
  | 'expired'
  | 'failed'
  | 'needs_attention';

export interface Booking {
  status: BookingStatus;
  dropoffDate: string;
  dropoffWindow: string;
  // The calendar's label for the window, such as "Sat 8–11 AM".
  dropoffWindowLabel: string;
  pickupDate: string;
  pickupWindow: string;
  pickupWindowLabel: string;
  depositCents: number;
}

export function getBooking(id: string, signal?: AbortSignal): Promise<Booking> {
  return getJSON<Booking>(`/api/bookings/${encodeURIComponent(id)}`, signal);
}
