export interface Health {
  status: string;
  version: string;
}

export async function getHealth(): Promise<Health> {
  const res = await fetch('/api/health');
  if (!res.ok) throw new Error(`health check failed: ${res.status}`);
  return (await res.json()) as Health;
}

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

async function getJSON<T>(url: string, signal?: AbortSignal): Promise<T> {
  const res = await fetch(url, { signal });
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

export function resolvePlace(id: string): Promise<Place> {
  return getJSON<Place>(`/api/places/${encodeURIComponent(id)}`);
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
    signal,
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
