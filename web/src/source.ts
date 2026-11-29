// First-touch attribution for the session: the utm_* values on the landing URL and the referrer's host. Nothing
// personal, and nothing leaves the browser except as the `source` on quotes and bookings.
export interface Source {
  utmSource?: string;
  utmMedium?: string;
  utmCampaign?: string;
  referrer?: string;
}

const KEY = 'rb.source';
const MAX_LEN = 100;

// Kept in memory too, so a browser that blocks storage still sends the first touch for this page load.
let captured: Source | null = null;

function clean(v: string | null | undefined): string | undefined {
  const t = (v ?? '').trim().slice(0, MAX_LEN);
  return t === '' ? undefined : t;
}

function read(): Source | null {
  try {
    const raw = sessionStorage.getItem(KEY);
    return raw ? (JSON.parse(raw) as Source) : null;
  } catch {
    return null;
  }
}

function fromPage(): Source {
  const q = new URLSearchParams(window.location.search);
  let referrer: string | undefined;
  try {
    const host = document.referrer ? new URL(document.referrer).hostname : '';
    if (host && host !== window.location.hostname) referrer = clean(host);
  } catch {
    // an unparsable referrer is dropped
  }
  const s: Source = {
    utmSource: clean(q.get('utm_source')),
    utmMedium: clean(q.get('utm_medium')),
    utmCampaign: clean(q.get('utm_campaign')),
    referrer,
  };
  return Object.fromEntries(
    Object.entries(s).filter(([, v]) => v !== undefined),
  ) as Source;
}

// Records the first touch of the session. Later calls keep it, even when the first touch was direct (empty).
export function captureSource(): void {
  if (captured) return;
  const stored = read();
  if (stored) {
    captured = stored;
    return;
  }
  captured = fromPage();
  try {
    sessionStorage.setItem(KEY, JSON.stringify(captured));
  } catch {
    // storage blocked: the in-memory copy stands
  }
}

// The first touch to send as `source`, or undefined when there was none.
export function getSource(): Source | undefined {
  captureSource();
  return captured && Object.keys(captured).length > 0 ? captured : undefined;
}

// For tests: forget the in-memory copy.
export function resetSource(): void {
  captured = null;
}
