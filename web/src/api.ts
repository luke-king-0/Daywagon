import { getSource, type Source } from './source';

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
export function withTimeout(
  signal?: AbortSignal,
  ms = REQUEST_TIMEOUT_MS,
): AbortSignal {
  if (
    typeof AbortSignal.any === 'function' &&
    typeof AbortSignal.timeout === 'function'
  ) {
    const timeout = AbortSignal.timeout(ms);
    return signal ? AbortSignal.any([signal, timeout]) : timeout;
  }
  const ctrl = new AbortController();
  const timer = setTimeout(() => ctrl.abort(), ms);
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

// A party rental item the API sells, keyed by its SKU (chairs, tables6, coolers).
export interface PartyItemPricing {
  label: string;
  priceCents: number;
  max: number;
}

// What a party rental costs. Absent from an older API, which has no party rentals.
export interface PartyPricing {
  items: Record<string, PartyItemPricing>;
  // The least a delivered party order may cost in items.
  minOrderCents: number;
  pickupMinimumCents: number;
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
  owned?: Record<string, number>;
  cancelFreeHours?: { moving: number; party: number };
  deliveryZones: {
    maxRoadMiles: number;
    legCents: number;
    standardPairCents: number;
    flexPairCents: number;
  }[];
  perMileCents: number;
  reviewRoadMiles: number;
  baseCents: number;
  // True only when the API can book self-pickup. The site offers it only then.
  selfPickupAvailable: boolean;
  // The handoff spot's customer-facing name, sent only while self-pickup is available.
  handoffLabel?: string;
  depositCents: number;
  plans: PricingPlan[];
  addOns: PricingAddOn[];
  party?: PartyPricing;
  version: string;
  // The draft of the rental terms a booking must agree to.
  termsVersion: string;
}

export async function getPricing(): Promise<Pricing> {
  const pricing = await getJSON<Pricing>('/api/pricing');
  if (!Array.isArray(pricing.deliveryZones) || !pricing.deliveryZones.length) {
    throw new Error('Delivery zone pricing is unavailable');
  }
  return pricing;
}

export interface LatLng {
  lat: number;
  lng: number;
}

// How many of each rentable item. Under the API key "packs" it counts items, kit included; under "addOns" it counts
// add-on packs only (Go: itemCountsJSON).
export interface ItemCounts {
  bigTotes: number;
  smallTotes: number;
  dollies: number;
}

// Party rental counts by SKU (chairs, tables6, coolers).
export type PartyItems = Record<string, number>;

export interface QuoteRequest {
  // 'party' for a party rental; omitted for moving totes.
  product?: 'party';
  // Party only: how many of each SKU.
  items?: PartyItems;
  // Omitted with selfPickup: no delivery trip, so no drop-off address. A party has this one address only.
  dropoff?: LatLng;
  dropoffPlaceId?: string;
  pickup?: LatLng;
  // A party sends the same value for both self flags.
  selfReturn: boolean;
  selfPickup?: boolean;
  plan: '4d' | '1w' | '2w' | 'party-weekend';
  addOns: ItemCounts;
  source?: Source;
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
  zoneMaxRoadMiles: number;
  path: [number, number][];
}

const QUOTE_PRICING_MODEL = 'visit-zones';

export interface Quote {
  pricingModel: string;
  lines: QuoteLine[];
  trips: QuoteTrip[];
  subtotalCents: number;
  taxCents: number;
  tax?: object;
  totalCents: number;
  depositCents: number;
  dueLaterCents: number;
  needsReview: boolean;
  pricingVersion: string;
}

export type RevisedPrice = Pick<
  Quote,
  | 'lines'
  | 'subtotalCents'
  | 'taxCents'
  | 'tax'
  | 'totalCents'
  | 'depositCents'
  | 'dueLaterCents'
  | 'needsReview'
  | 'pricingVersion'
>;

// RequestError carries the API's snake_case error code (e.g. route_unavailable). The code is '' when the body had none.
export class RequestError extends ApiError {
  constructor(
    status: number,
    public code: string,
    public revisedPrice?: RevisedPrice,
  ) {
    super(status);
  }
}

// Reads the API's {"error": code} body into a RequestError.
async function failure(res: Response): Promise<RequestError> {
  try {
    const body = (await res.json()) as { error?: string; quote?: RevisedPrice };
    return new RequestError(
      res.status,
      body.error ?? '',
      body.error === 'total_changed' ? body.quote : undefined,
    );
  } catch {
    // a non-JSON error body (e.g. a gateway 502) leaves the code empty
  }
  return new RequestError(res.status, '');
}

async function postJSON<T>(
  url: string,
  body: unknown,
  signal?: AbortSignal,
  timeoutMs = REQUEST_TIMEOUT_MS,
): Promise<T> {
  const res = await fetch(url, {
    method: 'POST',
    credentials: 'same-origin',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
    signal: withTimeout(signal, timeoutMs),
  });
  if (!res.ok) throw await failure(res);
  return (await res.json()) as T;
}

// Adds the session's first-touch source, when there is one.
function withSource<T extends { source?: Source }>(req: T): T {
  const source = getSource();
  return source ? { ...req, source } : req;
}

export async function quote(
  req: QuoteRequest,
  signal?: AbortSignal,
): Promise<Quote> {
  const result = await postJSON<Quote>(
    '/api/quote',
    {
      ...withSource(req),
      pricingModel: QUOTE_PRICING_MODEL,
    },
    signal,
  );
  if (result.pricingModel !== QUOTE_PRICING_MODEL) {
    throw new RequestError(409, 'pricing_changed');
  }
  return result;
}

export interface AvailabilityWindow {
  endMinute?: number;
  id: string;
  label: string;
  // Omitted in older fixtures: treat undefined as available.
  available?: boolean;
  reason?: 'full' | 'blocked';
}

// One calendar day. date is a plain YYYY-MM-DD. A booking D to P is feasible when fits holds on D..P-1 and
// pickupFits holds on P and staffed stops have an open window. Self-return needs no crew window.
export interface AvailabilityDay {
  pickupShortages?: Record<string, number>;
  shortages?: Record<string, number>;
  date: string;
  windows: AvailabilityWindow[];
  // Only with selfPickup: the normal delivery windows, used for the collection day, while windows are then the
  // handoff windows. Absent (or empty) means none that day.
  deliveryWindows?: AvailabilityWindow[];
  returnWindows?: AvailabilityWindow[];
  available: boolean;
  fits: boolean;
  pickupFits: boolean;
  // The owner closed this day. The API always sends it; it stays optional only so test fixtures can omit it.
  blocked?: boolean;
  // A day with windows and no open arrival time, excluding days closed entirely by blocks.
  full?: boolean;
}

export async function getAvailability(
  from: string,
  to: string,
  addOns: ItemCounts,
  signal?: AbortSignal,
  // With selfPickup, each day's windows are the handoff appointment windows and deliveryWindows the normal ones.
  selfPickup = false,
  manageToken?: string,
  // A party rental asks by SKU counts instead of tote packs.
  party?: PartyItems,
): Promise<AvailabilityDay[]> {
  const qs = new URLSearchParams({ from, to });
  if (party) {
    qs.set('product', 'party');
    for (const [sku, n] of Object.entries(party)) qs.set(sku, String(n));
  } else {
    qs.set('bigTotes', String(addOns.bigTotes));
    qs.set('smallTotes', String(addOns.smallTotes));
    qs.set('dollies', String(addOns.dollies));
  }
  if (selfPickup) qs.set('selfPickup', 'true');
  const body = await getJSON<{ days: AvailabilityDay[] }>(
    `${manageToken ? manageUrl(manageToken) + '/availability' : '/api/availability'}?${qs}`,
    signal,
  );
  return body.days;
}

// dropoff/pickup are the original names for what customers see as Delivery and Collection. With selfPickup, dropoff*
// is the handoff appointment. See stock.Trip in the Go API.
export interface HoldRequest {
  // Party only. A party hold also needs the party's own date.
  product?: 'party';
  items?: PartyItems;
  partyDate?: string;
  dropoffDate: string;
  dropoffWindow: string;
  pickupDate: string;
  pickupWindow: string;
  plan: QuoteRequest['plan'];
  selfReturn: boolean;
  // Sent only when true, so a doorstep request is unchanged. dropoffWindow is then a handoff window.
  selfPickup?: boolean;
  addOns: ItemCounts;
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

// A 409 (sold_out, window_full, date_blocked) or 503 (hold_busy, hold_unavailable) rejects with a RequestError carrying that status and code.
export function createHold(
  req: HoldRequest,
  signal?: AbortSignal,
): Promise<Hold> {
  return postJSON<Hold>('/api/holds', req, signal);
}

export interface BookingRequest {
  acceptedTotalCents?: number;
  product?: 'party';
  items?: PartyItems;
  // A UUID v4 for this booking attempt, kept across retries of the same request. The server replays a booking only
  // for the same id and the same request.
  submissionId: string;
  holdId: string;
  plan: QuoteRequest['plan'];
  selfReturn: boolean;
  selfPickup?: boolean;
  addOns: ItemCounts;
  // Absent with selfPickup.
  dropoff?: { placeId: string };
  pickup?: { placeId: string };
  contact: { name: string; phone: string; email: string };
  notes?: string;
  dropoffDate: string;
  dropoffWindow: string;
  pickupDate: string;
  pickupWindow: string;
  agreedTerms: boolean;
  termsVersion: string;
  source?: Source;
  // Honeypot: only a bot fills it.
  website?: string;
}

export interface BookingCreated {
  bookingId: string;
  checkoutUrl: string;
}

// A failure rejects with a RequestError: 400 invalid_contact, invalid_hold, invalid_location or terms_not_accepted,
// 409 hold_expired, hold_mismatch, hold_in_use, date_blocked or terms_changed, 400 invalid_submission, 502 or 503 payments_unavailable, 503 hold_unavailable or
// booking_unavailable, plus the quote error codes. A repeat of the same attempt and request returns 200: the Checkout page of a booking waiting on payment, or the
// confirmation page of one already paid.
export function createBooking(
  req: BookingRequest,
  signal?: AbortSignal,
): Promise<BookingCreated> {
  return postJSON<BookingCreated>('/api/bookings', withSource(req), signal);
}

export type BookingStatus =
  | 'pending_payment'
  | 'pending_review'
  | 'confirmed'
  | 'expired'
  | 'failed'
  | 'needs_attention'
  | 'delivered'
  | 'collected'
  | 'declined'
  | 'awaiting_payment'
  | 'cancelled';

// dropoff/pickup are Delivery/Collection (see HoldRequest).
export interface Booking {
  reference?: string;
  dropAddress?: string;
  collectionAddress?: string;
  deliverySlot?: { start: string; end: string };
  collectionSlot?: { start: string; end: string };
  packs?: Record<string, number>;
  paidCents?: number;
  cardSaved?: boolean;
  status: BookingStatus;
  dropoffDate: string;
  dropoffWindow: string;
  // The calendar's label for the window, such as "Sat 8–11 AM".
  dropoffWindowLabel: string;
  pickupDate: string;
  pickupWindow: string;
  pickupWindowLabel: string;
  depositCents: number;
  // The total and the remaining balance. Absent from an older API.
  totalCents?: number;
  balanceCents?: number;
  balanceStatus?: string;
  refund?: ManageBooking['refund'];
  balanceRefundStatus?: string;
  balanceRefundCents?: number;
  // When a free cancel or date change ends (ISO, New York time). Absent from an older API.
  cancelDeadline?: string;
  // Self-pickup bookings only: the dropoff* fields are then the pickup appointment.
  selfPickup?: boolean;
  // True when the customer returns the kit, so the pickup date is a return-by day.
  selfReturn?: boolean;
  handoffLabel?: string;
  handoffAddress?: string;
  handoffInstructions?: string;
  // Cancelled only: the deposit was refunded or is being refunded.
  refunded?: boolean;
  // "party" on a party rental, with its items (chairs, tables6, coolers). Absent on a tote rental.
  product?: string;
  items?: Record<string, number>;
  partyDate?: string;
}

export function openReceipt(id: string): Promise<{ token: string }> {
  return postJSON('/api/bookings/' + encodeURIComponent(id) + '/open', {});
}

export async function getBooking(
  id: string,
  signal?: AbortSignal,
): Promise<Booking> {
  const res = await fetch(`/api/bookings/${encodeURIComponent(id)}`, {
    credentials: 'same-origin',
    signal: withTimeout(signal),
  });
  if (!res.ok) throw await failure(res);
  return (await res.json()) as Booking;
}

// What the customer's manage link shows. The server sends no email, phone, coordinates or Stripe ids.
export interface ManageBooking {
  reference?: string;
  deliverySlot?: Booking['deliverySlot'];
  collectionSlot?: Booking['collectionSlot'];
  totalCents?: number;
  paidCents?: number;
  remainingCents?: number;
  product?: 'party';
  items?: PartyItems;
  partyDate?: string;
  firstName: string;
  status: BookingStatus;
  plan: string;
  dropoffDate: string;
  dropoffWindow: string;
  dropoffWindowLabel: string;
  pickupDate: string;
  pickupWindow: string;
  pickupWindowLabel: string;
  // Item counts the booking holds (the kit plus its add-on packs), not add-on pack counts.
  packs: ItemCounts;
  // The add-on pack counts, as availability and holds take them.
  addOns: ItemCounts;
  // The days this booking's stock holds (buffer day included): open to the booking itself when it moves.
  heldDays: string[];
  dropoffLabel?: string;
  pickupLabel?: string;
  selfPickup: boolean;
  selfReturn: boolean;
  handoff?: { label: string; address: string; instructions: string };
  depositCents: number;
  depositPaid: boolean;
  depositPayLink?: string;
  dueLaterCents: number;
  reschedulesUsed: number;
  reschedulesLeft: number;
  canReschedule: boolean;
  canCancel: boolean;
  // What a cancel right now refunds, and the policy in words.
  cancelRefundCents: number;
  cancelPolicyText: string;
  // The hours before drop-off that the free-change and full-refund cutoff sits at.
  cancelFreeHours?: number;
  // The cutoff as a moment (ISO, New York time). Absent from an older API.
  cancelDeadline?: string;
  // Cancelled bookings with a paid deposit: how the deposit ended. cents were refunded (or are being refunded), kept
  // is true when the late-cancel policy kept it, failed when the automatic refund didn't go through.
  refund?: { cents: number; kept: boolean; failed: boolean; pending?: boolean };
  // The balance (total minus deposit) and where it stands: none, due, charging, paid, failed or action_required. The
  // status is empty until the booking is confirmed. canPayBalance is true when the customer may pay it now.
  balanceCents: number;
  balanceStatus: string;
  balanceRefundStatus?: string;
  canPayBalance: boolean;
}

export interface RescheduleRequest {
  partyDate?: string;
  dropoffDate: string;
  dropoffWindow: string;
  pickupDate: string;
  pickupWindow: string;
}

export interface ManageCancelled {
  balanceRefundFailed?: boolean;
  status: 'cancelled';
  refundCents: number;
  message: string;
  refundFailed?: boolean;
  refundPending?: boolean;
}

// The full manage link the customer saves or the owner texts: this site's origin plus the server's relative path.
export const absoluteManageUrl = (path: string) =>
  window.location.origin + path;

const manageUrl = (token: string) => `/api/manage/${encodeURIComponent(token)}`;

export interface ReservationChallenge {
  challengeId: string;
  expiresIn: number;
  resendAfter: number;
  simulated?: boolean;
}

export interface ReservationDirectoryEntry {
  date: string;
  product: string;
  token: string;
}

export async function getReservationDirectory(
  signal?: AbortSignal,
): Promise<ReservationDirectoryEntry[]> {
  const res = await fetch('/api/reservations/results', {
    signal: withTimeout(signal),
  });
  if (!res.ok) throw await failure(res);
  return (await res.json()) as ReservationDirectoryEntry[];
}

const verificationURL = (token?: string) =>
  token ? manageUrl(token) : '/api/reservations';

export function sendReservationCode(
  token: string | undefined,
  phone: string,
): Promise<ReservationChallenge> {
  return postJSON(`${verificationURL(token)}/send-code`, { phone });
}

async function reservationPost(url: string, body: unknown): Promise<void> {
  const res = await fetch(url, {
    method: 'POST',
    credentials: 'same-origin',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
    signal: withTimeout(),
  });
  if (!res.ok) throw await failure(res);
}

const bookingHoldVerificationURL = (holdId: string) =>
  `/api/bookings/holds/${encodeURIComponent(holdId)}`;

export function sendBookingHoldCode(
  holdId: string,
  phone: string,
): Promise<ReservationChallenge> {
  return postJSON(`${bookingHoldVerificationURL(holdId)}/send-code`, {
    phone,
  });
}

export function verifyBookingHoldCode(
  holdId: string,
  phone: string,
  challengeId: string,
  code: string,
): Promise<void> {
  return reservationPost(`${bookingHoldVerificationURL(holdId)}/verify-code`, {
    phone,
    challengeId,
    code,
  });
}

export function verifyReservationCode(
  token: string | undefined,
  phone: string,
  challengeId: string,
  code: string,
): Promise<void> {
  return reservationPost(`${verificationURL(token)}/verify-code`, {
    phone,
    challengeId,
    code,
  });
}

export function openDirectoryReservation(token: string): Promise<void> {
  return reservationPost('/api/reservations/open', { token });
}

export function signOutDirectory(): Promise<void> {
  return reservationPost('/api/reservations/logout', {});
}

export function signOutReservation(token: string): Promise<void> {
  return reservationPost(`${manageUrl(token)}/logout`, {});
}

// The link only names the reservation. The server checks the same-origin session cookie for all manage calls.
export async function getManage(
  token: string,
  signal?: AbortSignal,
): Promise<ManageBooking> {
  const res = await fetch(manageUrl(token), { signal: withTimeout(signal) });
  if (!res.ok) throw await failure(res);
  return (await res.json()) as ManageBooking;
}

// The server moves stock in steps, so it gets the money-call wait (its own limit is 20 s, the Lambda's 25 s).
export const MONEY_TIMEOUT_MS = 28_000;

// Moves the booking's dates; answers the refreshed view. 409 sold_out, date_blocked, too_late, too_many_changes,
// wrong_status or trip_changed, 400 no_change, plus the hold validation codes.
export function rescheduleManage(
  token: string,
  trip: RescheduleRequest,
  signal?: AbortSignal,
): Promise<ManageBooking> {
  return postJSON<ManageBooking>(
    `${manageUrl(token)}/reschedule`,
    trip,
    signal,
    MONEY_TIMEOUT_MS,
  );
}

// Cancels under the refund rule, which can refund the deposit, so it waits like the admin money calls. 503
// payments_unavailable changes nothing; 409 wrong_status.
export function cancelManage(
  token: string,
  signal?: AbortSignal,
): Promise<ManageCancelled> {
  return postJSON<ManageCancelled>(
    `${manageUrl(token)}/cancel`,
    { confirm: true },
    signal,
    MONEY_TIMEOUT_MS,
  );
}

export interface BalancePayment {
  clientSecret: string;
  publishableKey: string;
  status: 'requires_payment_method' | 'requires_action';
  fake: boolean;
}

export function payBalanceManage(
  token: string,
  signal?: AbortSignal,
): Promise<BalancePayment> {
  return postJSON<BalancePayment>(
    `${manageUrl(token)}/pay-balance`,
    {},
    signal,
    MONEY_TIMEOUT_MS,
  );
}

export function confirmFakeBalance(token: string): Promise<{ status: string }> {
  return postJSON(
    `${manageUrl(token)}/pay-balance/fake`,
    {},
    undefined,
    MONEY_TIMEOUT_MS,
  );
}

export type FunnelEvent =
  | 'page_view'
  | 'quote_shown'
  | 'dates_opened'
  | 'hold_created'
  | 'booking_form_opened'
  | 'checkout_started'
  | 'booking_confirmed_view';

const fired = new Set<string>();

// Counts a funnel step. Fire and forget: never awaited, failures swallowed, and each step at most once per page load
// (per product, so moving and party funnel steps are tracked separately).
export function track(name: FunnelEvent, product?: 'moving' | 'party'): void {
  const key = product === 'party' ? `party:${name}` : name;
  if (fired.has(key)) return;
  fired.add(key);
  const payload = product === 'party' ? { name, product } : { name };
  try {
    Promise.resolve(
      fetch('/api/events', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
        keepalive: true,
      }),
    ).catch(() => {});
  } catch {
    // a missing or throwing fetch must not reach the UI
  }
}

// For tests: let every step fire again.
export function resetTracking(): void {
  fired.clear();
}

export interface WaitlistRequest {
  email: string;
  product: 'seating';
  eventMonth?: string;
  guests?: number;
  // Free text, up to 300 characters.
  notes?: string;
  // Honeypot: only a bot fills it.
  website?: string;
}

// A failure rejects with a RequestError: 400 invalid_waitlist or 503 waitlist_unavailable.
export async function joinWaitlist(
  req: WaitlistRequest,
  signal?: AbortSignal,
): Promise<void> {
  await postJSON<unknown>('/api/waitlist', req, signal);
}
