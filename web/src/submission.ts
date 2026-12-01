// One booking attempt has one submission id. The server honors a retry only when it carries the same id and the same
// request, so the id is kept across retries of an unchanged request (sessionStorage, so a reload keeps it) and a new
// one is made when the request changes. It is cleared when the booking completes or the attempt is abandoned.
const KEY = 'readyborrow.submission';

interface Saved {
  key: string;
  id: string;
}

function uuidV4(): string {
  const c = globalThis.crypto;
  if (typeof c?.randomUUID === 'function') return c.randomUUID();
  const b = new Uint8Array(16);
  if (c?.getRandomValues) c.getRandomValues(b);
  else for (let i = 0; i < 16; i++) b[i] = Math.floor(Math.random() * 256);
  b[6] = (b[6]! & 0x0f) | 0x40;
  b[8] = (b[8]! & 0x3f) | 0x80;
  const h = Array.from(b, (x) => x.toString(16).padStart(2, '0')).join('');
  return `${h.slice(0, 8)}-${h.slice(8, 12)}-${h.slice(12, 16)}-${h.slice(16, 20)}-${h.slice(20)}`;
}

function read(): Saved | null {
  try {
    const raw = window.sessionStorage.getItem(KEY);
    if (!raw) return null;
    const v = JSON.parse(raw) as Partial<Saved>;
    return typeof v.key === 'string' && typeof v.id === 'string'
      ? { key: v.key, id: v.id }
      : null;
  } catch {
    return null;
  }
}

// The submission id for this request. `request` is whatever identifies the customer's intent: the same value gives
// the same id, any change gives a new one.
export function submissionIdFor(request: unknown): string {
  const key = JSON.stringify(request);
  const saved = read();
  if (saved && saved.key === key) return saved.id;
  const id = uuidV4();
  try {
    window.sessionStorage.setItem(KEY, JSON.stringify({ key, id }));
  } catch {
    // Without storage a retry in the same page still sends one id: the caller holds it only per call, which is the
    // best a private window allows.
  }
  return id;
}

export function clearSubmission(): void {
  try {
    window.sessionStorage.removeItem(KEY);
  } catch {
    // Storage can be unavailable in private browsing.
  }
}
