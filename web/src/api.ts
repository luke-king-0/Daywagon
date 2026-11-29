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

// QuoteError carries the API's snake_case error code (e.g. route_unavailable). The code is '' when the body had none.
export class QuoteError extends ApiError {
  constructor(
    status: number,
    public code: string,
  ) {
    super(status);
  }
}

export async function quote(
  req: QuoteRequest,
  signal?: AbortSignal,
): Promise<Quote> {
  const res = await fetch('/api/quote', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
    signal: withTimeout(signal),
  });
  if (!res.ok) {
    let code = '';
    try {
      code = ((await res.json()) as { error?: string }).error ?? '';
    } catch {
      // a non-JSON error body (e.g. a gateway 502) leaves the code empty
    }
    throw new QuoteError(res.status, code);
  }
  return (await res.json()) as Quote;
}
