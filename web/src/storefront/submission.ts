// One booking attempt has one submission id. The server honors a retry only when it carries the same id and the same
// request, so the id is kept across retries of an unchanged request and a new one is made when the request changes.
// It is cleared when the booking completes or the attempt is abandoned.
//
// sessionStorage keeps only the id and a SHA-256 digest of the normalized request, never the customer's name, phone,
// email or notes, so a reload keeps the id. When storage is unavailable (private browsing, blocked site data) the same
// pair is kept in memory, so a retry in the same page still reuses its id.
const KEY = 'readyborrow.submission';

interface Saved {
  digest: string;
  id: string;
}

let memory: Saved | null = null;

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

const K = new Uint32Array([
  0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1,
  0x923f82a4, 0xab1c5ed5, 0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3,
  0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174, 0xe49b69c1, 0xefbe4786,
  0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
  0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147,
  0x06ca6351, 0x14292967, 0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13,
  0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85, 0xa2bfe8a1, 0xa81a664b,
  0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
  0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a,
  0x5b9cca4f, 0x682e6ff3, 0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208,
  0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2,
]);

// A synchronous SHA-256 of the UTF-8 text, as hex. Web Crypto's digest is async, and the submit path is not.
export function sha256Hex(text: string): string {
  const data = new TextEncoder().encode(text);
  const padded = new Uint8Array(((data.length + 9 + 63) >> 6) << 6);
  padded.set(data);
  padded[data.length] = 0x80;
  const view = new DataView(padded.buffer);
  view.setUint32(padded.length - 8, Math.floor((data.length * 8) / 2 ** 32));
  view.setUint32(padded.length - 4, (data.length * 8) >>> 0);
  const h = new Uint32Array([
    0x6a09e667, 0xbb67ae85, 0x3c6ef372, 0xa54ff53a, 0x510e527f, 0x9b05688c,
    0x1f83d9ab, 0x5be0cd19,
  ]);
  const w = new Uint32Array(64);
  const rotr = (x: number, n: number) => (x >>> n) | (x << (32 - n));
  for (let off = 0; off < padded.length; off += 64) {
    for (let i = 0; i < 16; i++) w[i] = view.getUint32(off + i * 4);
    for (let i = 16; i < 64; i++) {
      const s0 =
        rotr(w[i - 15]!, 7) ^ rotr(w[i - 15]!, 18) ^ (w[i - 15]! >>> 3);
      const s1 = rotr(w[i - 2]!, 17) ^ rotr(w[i - 2]!, 19) ^ (w[i - 2]! >>> 10);
      w[i] = (w[i - 16]! + s0 + w[i - 7]! + s1) >>> 0;
    }
    let a = h[0]!,
      b = h[1]!,
      c = h[2]!,
      d = h[3]!,
      e = h[4]!,
      f = h[5]!,
      g = h[6]!,
      hh = h[7]!;
    for (let i = 0; i < 64; i++) {
      const t1 =
        (hh +
          (rotr(e, 6) ^ rotr(e, 11) ^ rotr(e, 25)) +
          ((e & f) ^ (~e & g)) +
          K[i]! +
          w[i]!) >>>
        0;
      const t2 =
        ((rotr(a, 2) ^ rotr(a, 13) ^ rotr(a, 22)) +
          ((a & b) ^ (a & c) ^ (b & c))) >>>
        0;
      hh = g;
      g = f;
      f = e;
      e = (d + t1) >>> 0;
      d = c;
      c = b;
      b = a;
      a = (t1 + t2) >>> 0;
    }
    [a, b, c, d, e, f, g, hh].forEach((v, i) => {
      h[i] = (h[i]! + v) >>> 0;
    });
  }
  return Array.from(h, (x) => x.toString(16).padStart(8, '0')).join('');
}

// What makes two booking requests the same customer intent, as the server fingerprints them: the contact normalized
// (trimmed, the phone as 10 digits, the email lowercased), and no dates, since the hold id fixes them and the server
// ignores how they are spelled.
export interface AttemptRequest {
  acceptedTotalCents?: number;
  holdId: string;
  plan: string;
  selfReturn: boolean;
  selfPickup?: boolean;
  addOns: { bigTotes: number; smallTotes: number; dollies: number };
  dropoff?: { placeId: string };
  pickup?: { placeId: string };
  contact: { name: string; phone: string; email: string };
  notes?: string;
  termsVersion: string;
}

export function requestDigest(r: AttemptRequest): string {
  let phone = r.contact.phone.replace(/\D/g, '');
  if (phone.length === 11 && phone.startsWith('1')) phone = phone.slice(1);
  const selfPickup = r.selfPickup === true;
  const canonical = [
    r.holdId,
    r.plan,
    r.addOns.bigTotes,
    r.addOns.smallTotes,
    r.addOns.dollies,
    selfPickup,
    r.selfReturn,
    selfPickup ? '' : (r.dropoff?.placeId ?? ''),
    r.selfReturn ? '' : (r.pickup?.placeId ?? ''),
    r.contact.name.trim(),
    phone,
    r.contact.email.trim().toLowerCase(),
    (r.notes ?? '').trim(),
    r.termsVersion,
  ];
  if (r.acceptedTotalCents !== undefined) canonical.push(r.acceptedTotalCents);
  return sha256Hex(JSON.stringify(canonical));
}

function store(saved: Saved): void {
  memory = saved;
  try {
    window.sessionStorage.setItem(KEY, JSON.stringify(saved));
  } catch {
    // The in-memory copy above keeps the id for retries in this page.
  }
}

// An entry written before the digest existed is {key, id}, where key is the whole request as JSON: the customer's
// name, phone and email. Read once, it becomes {id, digest}: the id is kept, so a retry of the attempt that was in
// flight still reaches the server as the same attempt, and the raw contact is overwritten. An entry that cannot be
// turned into a digest is dropped, so the personal data does not stay behind.
function migrateLegacy(key: string, id: string): Saved | null {
  try {
    const saved: Saved = {
      digest: requestDigest(JSON.parse(key) as AttemptRequest),
      id,
    };
    store(saved);
    return saved;
  } catch {
    try {
      window.sessionStorage.removeItem(KEY);
    } catch {
      // Storage can be unavailable in private browsing.
    }
    return null;
  }
}

function read(): Saved | null {
  try {
    const raw = window.sessionStorage.getItem(KEY);
    if (raw) {
      const v = JSON.parse(raw) as Partial<Saved> & { key?: unknown };
      if (typeof v.digest === 'string' && typeof v.id === 'string')
        return { digest: v.digest, id: v.id };
      if (typeof v.key === 'string' && typeof v.id === 'string')
        return migrateLegacy(v.key, v.id);
      window.sessionStorage.removeItem(KEY);
    }
  } catch {
    // Storage is unavailable or holds something else: fall back to memory.
  }
  return memory;
}

// The submission id for this request: the same intent gives the same id, any change gives a new one.
export function submissionIdFor(request: AttemptRequest): string {
  const digest = requestDigest(request);
  const saved = read();
  if (saved && saved.digest === digest) return saved.id;
  const next: Saved = { digest, id: uuidV4() };
  store(next);
  return next.id;
}

export function clearSubmission(): void {
  memory = null;
  try {
    window.sessionStorage.removeItem(KEY);
  } catch {
    // Storage can be unavailable in private browsing.
  }
}
