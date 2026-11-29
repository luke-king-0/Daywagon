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
