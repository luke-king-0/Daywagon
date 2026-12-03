import { addDays } from '../shared/dates';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/preact';
import { App } from '../App';
import { ApiError, resetTracking } from '../api';
import { AdminError, tokenFromLink } from './adminApi';
import { parseRoute } from './Admin';
import { RecoveryCodes } from './AdminParts';
import { CopyButton } from '../shared/CopyButton';
import { groupStops } from './AdminViews';

const stops = vi.hoisted(() => ({
  setStops: vi.fn(),
  destroy: vi.fn(),
  createStopsMap: vi.fn(),
}));
vi.mock('../shared/map', () => ({
  createMap: () => ({ setTrips() {}, fitToContent() {}, destroy() {} }),
  createStopsMap: (...args: unknown[]) => {
    stops.createStopsMap(...args);
    return { setStops: stops.setStops, destroy: stops.destroy };
  },
}));

type Handler = (body: Record<string, unknown>, url?: URL) => Response;
const json =
  (body: unknown, status = 200): Handler =>
  () =>
    new Response(JSON.stringify(body), { status });

interface Call {
  signal?: AbortSignal | null;
  key: string;
  body: Record<string, unknown>;
  headers: Record<string, string>;
}

// Routes are "METHOD /path" (no query string). Unmatched calls answer 503 so a missing stub is loud.
function stub(routes: Record<string, Handler>) {
  const calls: Call[] = [];
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), 'http://localhost');
      const key = `${init?.method ?? 'GET'} ${url.pathname}`;
      const body = init?.body ? JSON.parse(String(init.body)) : {};
      calls.push({
        signal: init?.signal,
        key: key + url.search,
        body,
        headers: (init?.headers ?? {}) as Record<string, string>,
      });
      return (routes[key] ?? json({ error: 'unstubbed' }, 503))(body, url);
    }),
  );
  return calls;
}

const CHALLENGE = {
  challengeId: 'c1',
  options: {
    publicKey: {
      challenge: 'AQID',
      rp: { name: 'RB' },
      user: { id: 'BAU', name: 'owner', displayName: 'Owner' },
      pubKeyCredParams: [],
    },
  },
};

const fakeCredential = (assertion = false) => ({
  id: 'cred-1',
  rawId: new Uint8Array([1, 2, 3]).buffer,
  type: 'public-key',
  getClientExtensionResults: () => ({}),
  response: assertion
    ? {
        clientDataJSON: new Uint8Array([1]).buffer,
        authenticatorData: new Uint8Array([2]).buffer,
        signature: new Uint8Array([3]).buffer,
      }
    : {
        clientDataJSON: new Uint8Array([1]).buffer,
        attestationObject: new Uint8Array([2]).buffer,
        getTransports: () => ['internal'],
      },
});

function stubCredentials(create = vi.fn(), get = vi.fn()) {
  create.mockResolvedValue(fakeCredential());
  get.mockResolvedValue(fakeCredential(true));
  Object.defineProperty(navigator, 'credentials', {
    value: { create, get },
    configurable: true,
  });
  return { create, get };
}

const DAYS = Array.from({ length: 14 }, (_, i) => ({
  date: `2026-12-${String(5 + i).padStart(2, '0')}`,
  dropoff: 0,
  handoffPickup: 0,
  pickup: 0,
  selfReturn: 0,
  total: 0,
  needsAttention: 0,
}));
DAYS[0] = { ...DAYS[0], dropoff: 2, pickup: 1, total: 3, needsAttention: 1 };

const ME = {
  method: 'passkey',
  expiresAt: '2026-12-05T00:00:00Z',
  devices: 1,
  recoveryCodesRemaining: 10,
};

const signedIn = (extra: Record<string, Handler> = {}) => ({
  'GET /api/admin/me': json(ME),
  'GET /api/admin/handoff-reminders': json({ reminders: [] }),
  'GET /api/admin/upcoming': json({
    from: '2026-12-05',
    to: '2026-12-18',
    days: DAYS,
  }),
  ...extra,
});

const signedOut = (extra: Record<string, Handler> = {}) => ({
  ...signedIn(),
  'GET /api/admin/me': json({ error: 'unauthorized' }, 401),
  ...extra,
});

function open(hash: string) {
  window.history.replaceState(null, '', `/${hash}`);
  return render(<App />);
}

beforeEach(() => {
  resetTracking();
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.clearAllMocks();
  window.history.replaceState(null, '', '/');
});

describe('admin shell', () => {
  it('fires no funnel events and sets noindex only while on admin', async () => {
    const calls = stub(signedIn());
    const view = open('#/admin');
    await screen.findByRole('heading', { name: 'Next 14 days' });
    expect(document.head.querySelector('meta[name="robots"]')).toHaveProperty(
      'content',
      'noindex',
    );
    expect(calls.some((c) => c.key.includes('/api/events'))).toBe(false);
    view.unmount();
    await waitFor(() =>
      expect(document.head.querySelector('meta[name="robots"]')).toBeNull(),
    );
  });

  it('leaves the public site alone', async () => {
    const calls = stub({});
    open('');
    await waitFor(() =>
      expect(calls.some((c) => c.key === 'POST /api/events')).toBe(true),
    );
    expect(document.head.querySelector('meta[name="robots"]')).toBeNull();
  });

  it('says so when admin is not set up', async () => {
    stub({ 'GET /api/admin/me': json({ error: 'admin_unavailable' }, 503) });
    open('#/admin');
    expect(await screen.findByRole('alert')).toHaveProperty(
      'textContent',
      "Admin isn't set up on this site yet.",
    );
  });
});

describe('enrol', () => {
  it('registers a passkey, shows the codes once and clears the token from the URL', async () => {
    const calls = stub({
      ...signedOut(),
      'POST /api/admin/enrol/begin': json(CHALLENGE),
      'POST /api/admin/enrol/finish': json({
        status: 'enrolled',
        recoveryCodes: ['aaaa-bbbb', 'cccc-dddd'],
      }),
    });
    const { create } = stubCredentials();
    open('#/admin/enrol?token=SECRET123');

    await waitFor(() => expect(location.href).not.toContain('SECRET123'));
    expect(location.hash).toBe('#/admin/enrol');

    fireEvent.click(
      await screen.findByRole('button', { name: 'Add passkey to this phone' }),
    );
    expect(await screen.findByText('aaaa-bbbb')).toBeTruthy();
    expect(screen.getByText('cccc-dddd')).toBeTruthy();
    expect(screen.getByText(/Save these somewhere safe/)).toBeTruthy();
    expect(screen.getByRole('button', { name: 'Copy codes' })).toBeTruthy();
    expect(screen.getByRole('button', { name: 'Print codes' })).toBeTruthy();

    // The server options arrive as buffers.
    const opts = create.mock.calls[0][0].publicKey;
    expect(new Uint8Array(opts.challenge)).toEqual(new Uint8Array([1, 2, 3]));
    expect(
      calls.find((c) => c.key === 'POST /api/admin/enrol/begin')?.body,
    ).toEqual({
      token: 'SECRET123',
    });
    const fin = calls.find((c) => c.key === 'POST /api/admin/enrol/finish')!;
    expect(fin.body).toMatchObject({
      token: 'SECRET123',
      challengeId: 'c1',
      credential: { id: 'cred-1', rawId: 'AQID' },
    });

    fireEvent.click(screen.getByRole('button', { name: 'Continue' }));
    expect(
      await screen.findByRole('heading', { name: 'Next 14 days' }),
    ).toBeTruthy();
    expect(location.hash).toBe('#/admin');
  });

  it('explains a used or expired link', async () => {
    stub({
      ...signedOut(),
      'POST /api/admin/enrol/begin': json(
        { error: 'invalid_credentials' },
        401,
      ),
    });
    stubCredentials();
    open('#/admin/enrol?token=old');
    fireEvent.click(
      await screen.findByRole('button', { name: 'Add passkey to this phone' }),
    );
    expect((await screen.findByRole('alert')).textContent).toContain(
      'expired or was already used',
    );
  });
});

describe('sign-in', () => {
  it('signs in with a passkey', async () => {
    let session = false;
    const calls = stub({
      ...signedIn(),
      'GET /api/admin/me': () =>
        session
          ? new Response(JSON.stringify(ME))
          : new Response('{"error":"unauthorized"}', { status: 401 }),
      'POST /api/admin/login/begin': json(CHALLENGE),
      'POST /api/admin/login/finish': () => {
        session = true;
        return new Response('{"status":"signed_in"}');
      },
    });
    const { get } = stubCredentials();
    open('#/admin');
    fireEvent.click(
      await screen.findByRole('button', { name: 'Sign in with passkey' }),
    );
    expect(
      await screen.findByRole('heading', { name: 'Next 14 days' }),
    ).toBeTruthy();
    expect(get).toHaveBeenCalledTimes(1);
    const fin = calls.find((c) => c.key === 'POST /api/admin/login/finish')!;
    expect(fin.body).toMatchObject({
      challengeId: 'c1',
      credential: { response: { signature: 'Aw' } },
    });
    expect(fin.headers['Content-Type']).toBe('application/json');
    expect(screen.getByRole('button', { name: 'Sign out' })).toBeTruthy();
  });

  it.each([
    [401, "That didn't work. Try again."],
    [429, 'Too many attempts. Wait 15 minutes.'],
    [503, "Admin isn't set up on this site yet."],
  ])('shows the message for a %i on finish', async (status, message) => {
    stub({
      ...signedOut(),
      'POST /api/admin/login/begin': json(CHALLENGE),
      'POST /api/admin/login/finish': json({ error: 'x' }, status),
    });
    stubCredentials();
    open('#/admin');
    fireEvent.click(
      await screen.findByRole('button', { name: 'Sign in with passkey' }),
    );
    expect((await screen.findByRole('alert')).textContent).toBe(message);
  });

  it('treats a cancelled passkey prompt as a failed try', async () => {
    stub({ ...signedOut(), 'POST /api/admin/login/begin': json(CHALLENGE) });
    const { get } = stubCredentials();
    get.mockRejectedValue(new DOMException('no', 'NotAllowedError'));
    open('#/admin');
    fireEvent.click(
      await screen.findByRole('button', { name: 'Sign in with passkey' }),
    );
    expect((await screen.findByRole('alert')).textContent).toBe(
      "That didn't work. Try again.",
    );
  });

  it('signs in with a recovery code, then offers to add a passkey', async () => {
    let session = false;
    const calls = stub({
      ...signedIn(),
      'GET /api/admin/me': () =>
        session
          ? new Response(JSON.stringify(ME))
          : new Response('{"error":"unauthorized"}', { status: 401 }),
      'POST /api/admin/login/recovery': () => {
        session = true;
        return new Response(
          '{"status":"signed_in","method":"recovery","recoveryCodesRemaining":9}',
        );
      },
      'POST /api/admin/devices/invite': json(
        {
          link: 'https://site.test/#/admin/enrol?token=INV1',
          expiresAt: '2026-12-05T00:15:00Z',
        },
        201,
      ),
      'POST /api/admin/enrol/begin': json(CHALLENGE),
      'POST /api/admin/enrol/finish': json({ status: 'enrolled' }),
    });
    stubCredentials();
    open('#/admin');
    fireEvent.click(
      await screen.findByRole('button', { name: 'Use a recovery code' }),
    );
    fireEvent.input(screen.getByLabelText('Recovery code'), {
      target: { value: 'abcd-efgh' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Sign in with code' }));

    expect(await screen.findByText('Add a passkey to this phone')).toBeTruthy();
    expect(
      calls.find((c) => c.key === 'POST /api/admin/login/recovery')?.body,
    ).toEqual({ code: 'abcd-efgh' });

    fireEvent.click(screen.getByRole('button', { name: 'Add passkey' }));
    await waitFor(() =>
      expect(screen.queryByText('Add a passkey to this phone')).toBeNull(),
    );
    expect(
      calls.find((c) => c.key === 'POST /api/admin/enrol/begin')?.body,
    ).toEqual({
      token: 'INV1',
    });
  });

  it('shows the wrong-code message', async () => {
    stub({
      ...signedOut(),
      'POST /api/admin/login/recovery': json(
        { error: 'invalid_credentials' },
        401,
      ),
    });
    open('#/admin');
    fireEvent.click(
      await screen.findByRole('button', { name: 'Use a recovery code' }),
    );
    fireEvent.input(screen.getByLabelText('Recovery code'), {
      target: { value: 'nope' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Sign in with code' }));
    expect((await screen.findByRole('alert')).textContent).toBe(
      "That didn't work. Try again.",
    );
  });
});

describe('dashboard', () => {
  it('lists the next days as links with counts and the attention badge', async () => {
    const calls = stub(signedIn());
    open('#/admin');
    await screen.findByRole('heading', { name: 'Next 14 days' });
    const rows = await screen.findAllByRole('link', {
      name: /^(Sat|Sun|Mon|Tue|Wed|Thu|Fri) /,
    });
    expect(rows).toHaveLength(14);
    for (const row of rows) {
      expect(row.getAttribute('aria-label')).toBeNull();
    }
    expect(calls.some((c) => c.key === 'GET /api/admin/upcoming?days=60')).toBe(
      true,
    );
    const first = rows[0];
    expect(first.getAttribute('href')).toBe('#/admin/day/2026-12-05');
    expect(first.textContent).toContain('2 deliveries, 1 collection');
    expect(within(first).getByText('Needs attention')).toBeTruthy();
    expect(rows[1].textContent).toContain('Nothing scheduled');
    expect(rows[1].className).toContain('admin-row--empty');
    expect(
      screen.getByRole('link', { name: /Devices/ }).getAttribute('href'),
    ).toBe('#/admin/devices');
  });

  it('signs out', async () => {
    const calls = stub(
      signedIn({ 'POST /api/admin/logout': json({ status: 'signed_out' }) }),
    );
    open('#/admin');
    fireEvent.click(await screen.findByRole('button', { name: 'Sign out' }));
    expect(
      await screen.findByRole('button', { name: 'Sign in with passkey' }),
    ).toBeTruthy();
    expect(calls.some((c) => c.key === 'POST /api/admin/logout')).toBe(true);
  });

  it('returns to sign-in when the session has ended', async () => {
    stub(
      signedIn({
        'GET /api/admin/upcoming': json({ error: 'unauthorized' }, 401),
      }),
    );
    open('#/admin');
    expect(
      await screen.findByRole('button', { name: 'Sign in with passkey' }),
    ).toBeTruthy();
  });

  it('shows booked days beyond 14 days in the 60-day horizon and jumps to any date', async () => {
    const sixty = Array.from({ length: 60 }, (_, i) => {
      const d = new Date(Date.UTC(2026, 11, 5 + i)).toISOString().slice(0, 10);
      return {
        date: d,
        dropoff: 0,
        handoffPickup: 0,
        pickup: 0,
        selfReturn: 0,
        total: 0,
        needsAttention: 0,
      };
    });
    // Day 25 (2026-12-30) and Day 55 (2027-01-29) have bookings beyond the 14-day window.
    sixty[25] = { ...sixty[25], dropoff: 1, total: 1 };
    sixty[55] = { ...sixty[55], handoffPickup: 1, total: 1 };
    stub(
      signedIn({
        'GET /api/admin/upcoming': json({
          from: sixty[0].date,
          to: sixty[59].date,
          days: sixty,
        }),
        'GET /api/admin/blocks': json({
          from: sixty[0].date,
          to: '2027-03-04',
          blocks: [{ date: sixty[25].date, reason: 'Away', createdAt: '' }],
        }),
        'GET /api/admin/day': json({ date: '2027-01-20', stops: [] }),
      }),
    );
    open('#/admin');
    const summary = await screen.findByRole('link', {
      name: /2 booked days after day 14 — next: Wed Dec 30/,
    });
    expect(summary.getAttribute('href')).toBe('#/admin/day/2026-12-30');
    const later = screen.getByRole('region', {
      name: 'Later bookings (days 15–60)',
    });
    const laterLinks = within(later).getAllByRole('link');
    expect(laterLinks).toHaveLength(2);
    expect(laterLinks[0].getAttribute('href')).toBe('#/admin/day/2026-12-30');
    expect(within(laterLinks[0]).getByText('Blocked')).toBeTruthy();
    expect(laterLinks[1].getAttribute('href')).toBe('#/admin/day/2027-01-29');

    // Jump to any date using the date picker.
    const jump = screen.getByLabelText('Jump to date') as HTMLInputElement;
    const openBtn = screen.getByRole('button', {
      name: 'Open day',
    }) as HTMLButtonElement;
    expect(openBtn.disabled).toBe(true);
    fireEvent.input(jump, { target: { value: '2027-01-20' } });
    expect(openBtn.disabled).toBe(false);
    fireEvent.click(openBtn);
    expect(location.hash).toBe('#/admin/day/2027-01-20');
  });
});

const STOPS = [
  {
    bookingId: 'b1',
    kind: 'dropoff',
    windowId: 'sat-am',
    windowLabel: 'Sat 8–11 AM',
    status: 'confirmed',
    customerName: 'Ann Lee',
    customerPhone: '(513) 555-0101',
    address: { label: '10 Drop St, Batavia', lat: 39.07, lng: -84.17 },
    packs: { bigTotes: 2, smallTotes: 1, dollies: 1 },
  },
  {
    bookingId: 'b2',
    kind: 'handoff_pickup',
    windowId: 'sat-am',
    windowLabel: 'Sat 8–11 AM',
    status: 'pending_review',
    customerName: 'Bo Chen',
    customerPhone: '+15135550102',
    packs: { bigTotes: 1, smallTotes: 0, dollies: 0 },
    handoffLabel: 'Amelia, OH',
  },
  {
    bookingId: 'b3',
    kind: 'pickup',
    windowId: 'sat-pm',
    windowLabel: 'Sat 1–4 PM',
    status: 'confirmed',
    customerName: 'Cy Diaz',
    customerPhone: '513-555-0103',
    address: { label: '20 Pick Rd, Mt Orab', lat: 39.02, lng: -83.92 },
    packs: { bigTotes: 0, smallTotes: 3, dollies: 0 },
  },
  {
    bookingId: 'b4',
    kind: 'self_return',
    windowId: 'sat-pm',
    windowLabel: 'Sat 1–4 PM',
    status: 'needs_attention',
    customerName: 'Di Evans',
    customerPhone: '513-555-0104',
    packs: { bigTotes: 1, smallTotes: 1, dollies: 0 },
  },
];

describe('day view', () => {
  it('groups stops by window in server order with call, text and directions links', async () => {
    const calls = stub(
      signedIn({
        'GET /api/admin/day': json({ date: '2026-12-05', stops: STOPS }),
        'GET /api/map-config': json({
          styleUrl: 'https://style',
          stage: 'dev',
          hub: { lat: 39.03, lng: -84.22 },
        }),
      }),
    );
    open('#/admin/day/2026-12-05');
    await screen.findByRole('heading', { name: /Saturday, December 5$/ });
    await waitFor(() =>
      expect(
        calls.some((c) => c.key === 'GET /api/admin/day?date=2026-12-05'),
      ).toBe(true),
    );

    const groups = await screen.findAllByRole('region', { name: /^Sat / });
    expect(groups.map((g) => g.getAttribute('aria-label'))).toEqual([
      'Sat 8–11 AM',
      'Sat 1–4 PM',
    ]);
    const am = within(groups[0]);
    const pm = within(groups[1]);
    expect(am.getAllByRole('listitem').map((li) => li.textContent)).toEqual([
      expect.stringContaining('Delivery'),
      expect.stringContaining('Pick-up at our spot'),
    ]);
    expect(pm.getAllByRole('listitem')[0].textContent).toContain('Collection');
    expect(pm.getAllByRole('listitem')[1].textContent).toContain(
      'Return to our spot',
    );

    expect(
      am.getByRole('link', { name: '(513) 555-0101' }).getAttribute('href'),
    ).toBe('tel:5135550101');
    expect(
      am.getAllByRole('link', { name: 'Text' })[0].getAttribute('href'),
    ).toBe('sms:5135550101');
    expect(
      am.getByRole('link', { name: '+15135550102' }).getAttribute('href'),
    ).toBe('tel:+15135550102');
    expect(
      am.getByRole('link', { name: 'Directions' }).getAttribute('href'),
    ).toBe('https://maps.apple.com/?daddr=39.07,-84.17');
    expect(am.getByText('10 Drop St, Batavia', { exact: false })).toBeTruthy();
    expect(am.getByText('2 big totes, 1 dolly')).toBeTruthy();
    expect(am.getByText('Confirmed')).toBeTruthy();
    expect(am.getByText('Pending review')).toBeTruthy();
    expect(pm.getByText('Needs attention')).toBeTruthy();
    expect(am.getByText('Handoff: Amelia, OH')).toBeTruthy();
    expect(am.getByRole('link', { name: 'Ann Lee' }).getAttribute('href')).toBe(
      '#/admin/booking/b1',
    );

    // Previous and next day.
    expect(
      screen.getByRole('link', { name: /Previous day/ }).getAttribute('href'),
    ).toBe('#/admin/day/2026-12-04');
    expect(
      screen.getByRole('link', { name: /Next day/ }).getAttribute('href'),
    ).toBe('#/admin/day/2026-12-06');

    // The map gets numbered pins for the doorstep stops only, in order.
    await waitFor(() => expect(stops.setStops).toHaveBeenCalled());
    const pins = stops.setStops.mock.calls.at(-1)![0];
    expect(pins.map((p: { n: number }) => p.n)).toEqual([1, 2]);
    expect(pins[0]).toMatchObject({
      at: { lat: 39.07, lng: -84.17 },
      tone: 'drop',
      href: '#/admin/booking/b1',
    });
    expect(pins[1].tone).toBe('pickup');
  });

  it('skips the map when no stop is at a doorstep', async () => {
    const calls = stub(
      signedIn({
        'GET /api/admin/day': json({
          date: '2026-12-05',
          stops: [STOPS[1], STOPS[3]],
        }),
      }),
    );
    open('#/admin/day/2026-12-05');
    await screen.findByText('Pick-up at our spot');
    expect(calls.some((c) => c.key === 'GET /api/map-config')).toBe(false);
    expect(stops.createStopsMap).not.toHaveBeenCalled();
  });

  it('says so on an empty day and moves to the next day on hash change', async () => {
    stub(
      signedIn({
        'GET /api/admin/day': json({ date: '2026-12-05', stops: [] }),
      }),
    );
    open('#/admin/day/2026-12-05');
    expect(await screen.findByText('No stops this day.')).toBeTruthy();
    window.location.hash = '#/admin/day/2026-12-06';
    expect(
      await screen.findByRole('heading', { name: /Sunday, December 6$/ }),
    ).toBeTruthy();
  });

  it('returns to sign-in on a 401', async () => {
    stub(
      signedIn({ 'GET /api/admin/day': json({ error: 'unauthorized' }, 401) }),
    );
    open('#/admin/day/2026-12-05');
    expect(
      await screen.findByRole('button', { name: 'Sign in with passkey' }),
    ).toBeTruthy();
  });
});

const BOOKING = {
  id: 'abc',
  status: 'confirmed',
  mode: 'live',
  plan: 'standard',
  dropoffDate: '2026-12-05',
  dropoffWindow: 'sat-am',
  dropoffWindowLabel: 'Sat 8–11 AM',
  pickupDate: '2026-12-12',
  pickupWindow: 'sat-pm',
  pickupWindowLabel: 'Sat 1–4 PM',
  contact: {
    name: 'Ann Lee',
    phone: '(513) 555-0101',
    email: 'ann@example.com',
  },
  notes: 'Gate code 1234',
  dropoff: { label: '10 Drop St, Batavia', lat: 39.07, lng: -84.17 },
  pickup: { label: '20 Pick Rd, Mt Orab', lat: 39.02, lng: -83.92 },
  selfPickup: false,
  selfReturn: false,
  packs: { bigTotes: 2, smallTotes: 1, dollies: 0 },
  quote: {
    lines: [{ code: 'base', label: 'Kit rental', amountCents: 9900, why: 'x' }],
    subtotalCents: 11500,
    taxCents: 100,
    totalCents: 11600,
    depositCents: 2500,
    dueLaterCents: 9100,
    needsReview: false,
    pricingVersion: 'v1',
  },
  depositCents: 2500,
  dueLaterCents: 9100,
  cardSaved: true,
  hasSession: true,
  createdAt: '2026-11-28T15:00:00Z',
};

describe('booking detail', () => {
  it('shows the full booking', async () => {
    const calls = stub(
      signedIn({ 'GET /api/admin/bookings/abc': json(BOOKING) }),
    );
    open('#/admin/booking/abc');
    await screen.findByRole('heading', { name: 'Booking' });
    expect(await screen.findByText('Kit rental')).toBeTruthy();
    expect(calls.some((c) => c.key === 'GET /api/admin/bookings/abc')).toBe(
      true,
    );
    expect(screen.getByText('Confirmed')).toBeTruthy();
    expect(
      screen.getByRole('link', { name: '(513) 555-0101' }).getAttribute('href'),
    ).toBe('tel:5135550101');
    expect(
      screen.getByRole('link', { name: 'Text' }).getAttribute('href'),
    ).toBe('sms:5135550101');
    expect(
      screen
        .getByRole('link', { name: 'ann@example.com' })
        .getAttribute('href'),
    ).toBe('mailto:ann@example.com');
    expect(screen.getAllByRole('link', { name: 'Directions' })).toHaveLength(2);
    expect(screen.getByText('Gate code 1234')).toBeTruthy();
    expect(
      screen.getByText('Rental total').nextElementSibling?.textContent,
    ).toBe('$116.00');
    expect(
      screen.getByText('Deposit').nextElementSibling?.textContent,
    ).toContain('$25.00');
    expect(screen.getByText(/Booked Nov 28, 2026/)).toBeTruthy();
    expect(screen.getByText('Sat Dec 5, 8–11 AM')).toBeTruthy();
  });
});

it('opens a seven-day owner calendar with booking links in time order and navigates weeks', async () => {
  let weekReads = 0;
  stub(
    signedIn({
      'GET /api/admin/blocks': json({ blocks: [] }),
      'GET /api/admin/week': (_, url) => {
        const date = url!.searchParams.get('from')!;
        const stops =
          weekReads++ === 0
            ? [
                {
                  ...STOPS[0],
                  startMinute: 1020,
                  customerName: 'Evening stop',
                },
                { ...STOPS[1], startMinute: 480, customerName: 'Morning stop' },
              ]
            : [];
        return json(
          Array.from({ length: 7 }, (_, i) => ({
            date: addDays(date, i),
            stops: i === 0 ? stops : [],
          })),
        )({});
      },
    }),
  );
  open('#/admin/week');
  const morning = await screen.findByRole('link', { name: /Morning stop/ });
  expect(morning.getAttribute('href')).toBe(
    `#/admin/booking/${STOPS[1].bookingId}`,
  );
  const morningSlot = morning.closest('.week-slot') as HTMLElement;
  const eveningSlot = screen
    .getByRole('link', { name: /Evening stop/ })
    .closest('.week-slot') as HTMLElement;
  expect(parseInt(morningSlot.style.gridRow)).toBeLessThan(
    parseInt(eveningSlot.style.gridRow),
  );
  expect(screen.getByText('Noon')).toBeTruthy();
  expect(document.querySelectorAll('.week-column')).toHaveLength(7);
  fireEvent.click(screen.getByRole('button', { name: 'Next week' }));
  await waitFor(() =>
    expect(document.querySelectorAll('.week-column')).toHaveLength(7),
  );
  expect(screen.queryByRole('link', { name: /Morning stop/ })).toBeNull();
  expect(weekReads).toBe(2);
});

describe('devices', () => {
  const device = (id: string) => ({
    id,
    createdAt: '2026-11-28T15:00:00Z',
    lastUsedAt: id === 'd1' ? '2026-11-29T15:00:00Z' : null,
  });

  it('lists devices and removes one after a confirm', async () => {
    let list = [device('d1'), device('d2')];
    const calls = stub(
      signedIn({
        'GET /api/admin/devices': () =>
          new Response(JSON.stringify({ devices: list })),
        'DELETE /api/admin/devices/d2': () => {
          list = [device('d1')];
          return new Response('{"status":"removed"}');
        },
      }),
    );
    open('#/admin/devices');
    await screen.findByText('Phone 2');
    expect(screen.getByText(/Last used never/)).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Remove phone 2' }));
    expect(calls.some((c) => c.key.startsWith('DELETE'))).toBe(false);
    fireEvent.click(screen.getByRole('button', { name: 'Yes, remove it' }));
    await waitFor(() => expect(screen.queryByText('Phone 2')).toBeNull());
    expect(calls.some((c) => c.key === 'DELETE /api/admin/devices/d2')).toBe(
      true,
    );
  });

  it("says you can't remove the only device", async () => {
    stub(
      signedIn({
        'GET /api/admin/devices': json({ devices: [device('d1')] }),
        'DELETE /api/admin/devices/d1': json({ error: 'last_device' }, 409),
      }),
    );
    open('#/admin/devices');
    fireEvent.click(
      await screen.findByRole('button', { name: 'Remove phone 1' }),
    );
    fireEvent.click(screen.getByRole('button', { name: 'Yes, remove it' }));
    expect((await screen.findByRole('alert')).textContent).toBe(
      "You can't remove your only device.",
    );
  });

  it('shows the backup-phone link and a QR code', async () => {
    const link = 'https://site.test/#/admin/enrol?token=INV9';
    stub(
      signedIn({
        'GET /api/admin/devices': json({ devices: [device('d1')] }),
        'POST /api/admin/devices/invite': json(
          { link, expiresAt: '2026-12-05T00:15:00Z' },
          201,
        ),
      }),
    );
    open('#/admin/devices');
    fireEvent.click(
      await screen.findByRole('button', { name: 'Add a backup phone' }),
    );
    expect(await screen.findByText(link)).toBeTruthy();
    expect(screen.getByRole('img', { name: /QR code/ })).toBeTruthy();
    expect(screen.getByRole('button', { name: 'Copy link' })).toBeTruthy();
  });

  it('makes new recovery codes after a confirm and shows them once', async () => {
    const calls = stub(
      signedIn({
        'GET /api/admin/devices': json({ devices: [device('d1')] }),
        'POST /api/admin/recovery-codes/regenerate': json({
          recoveryCodes: ['new1-code', 'new2-code'],
        }),
      }),
    );
    open('#/admin/devices');
    fireEvent.click(
      await screen.findByRole('button', { name: 'Make new recovery codes' }),
    );
    expect(calls.some((c) => c.key.includes('regenerate'))).toBe(false);
    fireEvent.click(
      screen.getByRole('button', { name: 'Yes, make new codes' }),
    );
    expect(await screen.findByText('new1-code')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Continue' }));
    expect(screen.queryByText('new1-code')).toBeNull();
  });

  it('returns to sign-in when the session ends mid-action', async () => {
    stub(
      signedIn({
        'GET /api/admin/devices': json({
          devices: [device('d1'), device('d2')],
        }),
        'DELETE /api/admin/devices/d2': json({ error: 'unauthorized' }, 401),
      }),
    );
    open('#/admin/devices');
    fireEvent.click(
      await screen.findByRole('button', { name: 'Remove phone 2' }),
    );
    fireEvent.click(screen.getByRole('button', { name: 'Yes, remove it' }));
    expect(
      await screen.findByRole('button', { name: 'Sign in with passkey' }),
    ).toBeTruthy();
  });

  it('marks the current device and warns before signing out on removal', async () => {
    const calls = stub(
      signedIn({
        'GET /api/admin/devices': json({
          devices: [
            { ...device('d1'), current: true },
            { ...device('d2'), current: false },
          ],
        }),
        'DELETE /api/admin/devices/d1': json({ status: 'removed' }),
      }),
    );
    open('#/admin/devices');
    expect(await screen.findByText('This phone')).toBeTruthy();
    fireEvent.click(
      screen.getByRole('button', { name: 'Remove phone 1 (this phone)' }),
    );
    expect(screen.getByText('Remove Phone 1 (this phone)?')).toBeTruthy();
    expect(screen.getByText(/Removing it will sign you out/)).toBeTruthy();
    expect(calls.some((c) => c.key.startsWith('DELETE'))).toBe(false);
    fireEvent.click(
      screen.getByRole('button', { name: 'Yes, remove and sign out' }),
    );
    expect(
      await screen.findByRole('button', { name: 'Sign in with passkey' }),
    ).toBeTruthy();
    expect(calls.some((c) => c.key === 'DELETE /api/admin/devices/d1')).toBe(
      true,
    );
  });
});

const res500 = json({ error: 'booking_unavailable' }, 500);
const signInThenRecover = async () => {
  fireEvent.click(
    await screen.findByRole('button', { name: 'Use a recovery code' }),
  );
  fireEvent.input(screen.getByLabelText('Recovery code'), {
    target: { value: 'code-1234' },
  });
  fireEvent.click(screen.getByRole('button', { name: 'Sign in with code' }));
};

describe('pure helpers', () => {
  it('parseRoute reads the routes and survives a malformed escape', () => {
    expect(parseRoute('#/admin')).toEqual({ name: 'home' });
    expect(parseRoute('#/admin/devices')).toEqual({ name: 'devices' });
    expect(parseRoute('#/admin/enrol?token=a%2Bb')).toEqual({
      name: 'enrol',
      token: 'a+b',
    });
    expect(parseRoute('#/admin/booking/a%20b')).toEqual({
      name: 'booking',
      id: 'a b',
    });
    expect(parseRoute('#/admin/day/%E0%A4%A')).toEqual({
      name: 'day',
      date: '%E0%A4%A',
    });
    expect(parseRoute('#/admin/booking/%')).toEqual({
      name: 'booking',
      id: '%',
    });
  });

  it('tokenFromLink takes the token out of an invite link', () => {
    expect(tokenFromLink('https://site.test/#/admin/enrol?token=AbC-_1')).toBe(
      'AbC-_1',
    );
    expect(tokenFromLink('https://site.test/#/admin/enrol?token=a%2Bb')).toBe(
      'a+b',
    );
    expect(tokenFromLink('https://site.test/#/admin')).toBe('');
  });

  it('groupStops groups by window label in order and numbers doorstep stops', () => {
    const groups = groupStops(STOPS as never);
    expect(groups.map((g) => g.label)).toEqual(['Sat 8–11 AM', 'Sat 1–4 PM']);
    expect(groups.flatMap((g) => g.stops.map((s) => s.n))).toEqual([
      1,
      null,
      2,
      null,
    ]);
    expect(groupStops([])).toEqual([]);
  });

  it('AdminError is an ApiError whose message has the method and path only', () => {
    const e = new AdminError(500, 'x', 'POST /enrol/finish');
    expect(e).toBeInstanceOf(ApiError);
    expect(e.status).toBe(500);
    expect(e.message).toBe('admin request POST /enrol/finish failed: 500');
  });
});

describe('copy and print', () => {
  const clipboard = (writeText: unknown) =>
    Object.defineProperty(navigator, 'clipboard', {
      value: { writeText },
      configurable: true,
    });

  it('CopyButton says Copied on success', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    clipboard(writeText);
    render(<CopyButton text="hello" label="Copy it" />);
    fireEvent.click(screen.getByRole('button', { name: 'Copy it' }));
    expect(await screen.findAllByText('Copied')).not.toHaveLength(0);
    expect(writeText).toHaveBeenCalledWith('hello');
  });

  it('CopyButton says what to do on failure', async () => {
    clipboard(vi.fn().mockRejectedValue(new Error('denied')));
    render(<CopyButton text="hello" label="Copy it" />);
    fireEvent.click(screen.getByRole('button', { name: 'Copy it' }));
    expect(
      await screen.findByText('Press and hold to copy instead'),
    ).toBeTruthy();
  });

  it('recovery codes have copy, print and continue buttons', () => {
    const print = vi.fn();
    vi.stubGlobal('print', print);
    const onContinue = vi.fn();
    render(<RecoveryCodes codes={['a-1', 'b-2']} onContinue={onContinue} />);
    fireEvent.click(screen.getByRole('button', { name: 'Print codes' }));
    expect(print).toHaveBeenCalled();
    expect(screen.getByRole('button', { name: 'Copy codes' })).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Continue' }));
    expect(onContinue).toHaveBeenCalled();
  });
});

describe('admin session and shell', () => {
  it('uses a timeout signal on admin calls', async () => {
    const calls = stub(signedIn());
    open('#/admin');
    await screen.findByRole('heading', { name: 'Next 14 days' });
    expect(calls.length).toBeGreaterThan(0);
    for (const c of calls) expect(c.signal).toBeInstanceOf(AbortSignal);
  });

  it('a hung request that times out ends in the error state with a retry', async () => {
    let n = 0;
    stub({
      ...signedIn(),
      'GET /api/admin/me': () => {
        if (n++ === 0) throw new DOMException('timed out', 'TimeoutError');
        return new Response(JSON.stringify(ME));
      },
    });
    open('#/admin');
    expect((await screen.findByRole('alert')).textContent).toBe(
      "Couldn't reach the server. Try again.",
    );
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
    expect(
      await screen.findByRole('heading', { name: 'Next 14 days' }),
    ).toBeTruthy();
  });

  it('a 500 on /me shows an error and Try again recovers', async () => {
    let fail = true;
    stub({
      ...signedIn(),
      'GET /api/admin/me': () =>
        fail
          ? new Response('{"error":"x"}', { status: 500 })
          : new Response(JSON.stringify(ME)),
    });
    open('#/admin');
    expect((await screen.findByRole('alert')).textContent).toBe(
      "Couldn't reach the server. Try again.",
    );
    fail = false;
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
    expect(
      await screen.findByRole('heading', { name: 'Next 14 days' }),
    ).toBeTruthy();
  });

  it('a 503 on /me says not set up but offers Try again', async () => {
    let fail = true;
    stub({
      ...signedIn(),
      'GET /api/admin/me': () =>
        fail
          ? new Response('{"error":"admin_unavailable"}', { status: 503 })
          : new Response(JSON.stringify(ME)),
    });
    open('#/admin');
    expect((await screen.findByRole('alert')).textContent).toBe(
      "Admin isn't set up on this site yet.",
    );
    fail = false;
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
    expect(
      await screen.findByRole('heading', { name: 'Next 14 days' }),
    ).toBeTruthy();
  });

  it('stays signed in and says so when sign-out fails', async () => {
    stub(signedIn({ 'POST /api/admin/logout': res500 }));
    open('#/admin');
    fireEvent.click(await screen.findByRole('button', { name: 'Sign out' }));
    expect((await screen.findByRole('alert')).textContent).toBe(
      "Couldn't sign out. Try again.",
    );
    expect(screen.getByRole('button', { name: 'Sign out' })).toBeTruthy();
    expect(screen.getByRole('heading', { name: 'Next 14 days' })).toBeTruthy();
  });

  it('signs out when the logout answers 401', async () => {
    stub(
      signedIn({
        'POST /api/admin/logout': json({ error: 'unauthorized' }, 401),
      }),
    );
    open('#/admin');
    fireEvent.click(await screen.findByRole('button', { name: 'Sign out' }));
    expect(
      await screen.findByRole('button', { name: 'Sign in with passkey' }),
    ).toBeTruthy();
  });
});

describe('more enrol paths', () => {
  it('a cancelled prompt says try again and keeps the button', async () => {
    stub({
      ...signedOut(),
      'POST /api/admin/enrol/begin': json(CHALLENGE),
    });
    const { create } = stubCredentials();
    create.mockRejectedValue(new DOMException('no', 'NotAllowedError'));
    open('#/admin/enrol?token=t');
    fireEvent.click(
      await screen.findByRole('button', { name: 'Add passkey to this phone' }),
    );
    expect((await screen.findByRole('alert')).textContent).toBe(
      "That didn't work. Try again.",
    );
    expect(
      screen.getByRole('button', { name: 'Add passkey to this phone' }),
    ).toBeTruthy();
  });

  it('says so when the link has no token', async () => {
    stub(signedOut());
    open('#/admin/enrol');
    expect((await screen.findByRole('alert')).textContent).toContain(
      'no token',
    );
    expect(
      screen.queryByRole('button', { name: 'Add passkey to this phone' }),
    ).toBeNull();
  });

  it('a failed finish shows an error when codes are still left', async () => {
    stub({
      ...signedOut(),
      'POST /api/admin/enrol/begin': json(CHALLENGE),
      'POST /api/admin/enrol/finish': res500,
      'GET /api/admin/me': json(ME),
      'GET /api/admin/handoff-reminders': json({ reminders: [] }), // 10 codes remain: not a first enrolment
    });
    stubCredentials();
    open('#/admin/enrol?token=t');
    fireEvent.click(
      await screen.findByRole('button', { name: 'Add passkey to this phone' }),
    );
    expect((await screen.findByRole('alert')).textContent).toBe(
      "Couldn't reach the server. Try again.",
    );
  });

  it('points to Devices & recovery when the first enrolment reply was lost', async () => {
    stub({
      ...signedIn(),
      'POST /api/admin/enrol/begin': json(CHALLENGE),
      'POST /api/admin/enrol/finish': res500,
      'GET /api/admin/me': json({ ...ME, recoveryCodesRemaining: 0 }),
      'GET /api/admin/devices': json({ devices: [] }),
    });
    stubCredentials();
    open('#/admin/enrol?token=t');
    fireEvent.click(
      await screen.findByRole('button', { name: 'Add passkey to this phone' }),
    );
    expect(
      await screen.findByText(/recovery codes didn't come through/),
    ).toBeTruthy();
    fireEvent.click(
      screen.getByRole('button', { name: 'Open Devices & recovery' }),
    );
    expect(
      await screen.findByRole('heading', { name: 'Devices & recovery' }),
    ).toBeTruthy();
    expect(location.hash).toBe('#/admin/devices');
  });
});

describe('more sign-in paths', () => {
  it.each([
    [429, 'Too many attempts. Wait 15 minutes.'],
    [503, "Admin isn't set up on this site yet."],
  ])('recovery sign-in shows the %i message', async (status, message) => {
    stub({
      ...signedOut(),
      'POST /api/admin/login/recovery': json({ error: 'x' }, status),
    });
    open('#/admin');
    await signInThenRecover();
    expect((await screen.findByRole('alert')).textContent).toBe(message);
  });

  const recoveryRoutes = (extra: Record<string, Handler> = {}) => {
    let session = false;
    return {
      ...signedIn(),
      'GET /api/admin/me': () =>
        session
          ? new Response(JSON.stringify(ME))
          : new Response('{"error":"unauthorized"}', { status: 401 }),
      'POST /api/admin/login/recovery': () => {
        session = true;
        return new Response(
          '{"status":"signed_in","method":"recovery","recoveryCodesRemaining":9}',
        );
      },
      'GET /api/admin/devices': json({ devices: [] }),
      ...extra,
    };
  };

  it('shows the passkey prompt on every signed-in route, not only home', async () => {
    stub(
      recoveryRoutes({ 'GET /api/admin/day': json({ date: 'x', stops: [] }) }),
    );
    open('#/admin/devices');
    await signInThenRecover();
    expect(await screen.findByText('Add a passkey to this phone')).toBeTruthy();
    expect(
      screen.getByRole('heading', { name: 'Devices & recovery' }),
    ).toBeTruthy();
    window.location.hash = '#/admin/day/2026-12-05';
    expect(
      await screen.findByRole('heading', { name: /Saturday, December 5$/ }),
    ).toBeTruthy();
    expect(screen.getByText('Add a passkey to this phone')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Not now' }));
    expect(screen.queryByText('Add a passkey to this phone')).toBeNull();
  });

  it('shows an error and keeps the prompt when adding the passkey fails', async () => {
    stub(recoveryRoutes({ 'POST /api/admin/devices/invite': res500 }));
    stubCredentials();
    open('#/admin');
    await signInThenRecover();
    fireEvent.click(await screen.findByRole('button', { name: 'Add passkey' }));
    expect((await screen.findByRole('alert')).textContent).toBe(
      "Couldn't reach the server. Try again.",
    );
    expect(screen.getByText('Add a passkey to this phone')).toBeTruthy();
  });
});

describe('more booking and day paths', () => {
  it('booking detail 401 returns to sign-in', async () => {
    stub(
      signedIn({
        'GET /api/admin/bookings/abc': json({ error: 'unauthorized' }, 401),
      }),
    );
    open('#/admin/booking/abc');
    expect(
      await screen.findByRole('button', { name: 'Sign in with passkey' }),
    ).toBeTruthy();
  });

  it('a self-pickup booking with no pickup address shows the handoff only', async () => {
    const b = {
      ...BOOKING,
      selfPickup: true,
      selfReturn: true,
      pickupWindowLabel: '',
      dropoff: undefined,
      pickup: undefined,
      handoff: {
        label: 'Amelia, OH',
        address: 'Public handoff point',
        instructions: 'Text on arrival',
      },
    };
    stub(signedIn({ 'GET /api/admin/bookings/abc': json(b) }));
    open('#/admin/booking/abc');
    expect(await screen.findByText('Amelia, OH')).toBeTruthy();
    expect(screen.getByText('Text on arrival')).toBeTruthy();
    expect(
      screen.getByText('Customer pick-up', { selector: 'dt' }),
    ).toBeTruthy();
    expect(
      screen.getByText('Customer return by', { selector: 'dt' })
        .nextElementSibling?.textContent,
    ).toBe('Sat Dec 12');
    expect(screen.getByText('Sat Dec 5, 8–11 AM')).toBeTruthy();
    expect(screen.queryByRole('link', { name: 'Directions' })).toBeNull();
  });

  it('shows the booked time for a moving self-return', async () => {
    stub(
      signedIn({
        'GET /api/admin/bookings/abc': json({
          ...BOOKING,
          selfReturn: true,
          pickupWindowLabel: '10–10:30 am',
        }),
      }),
    );
    open('#/admin/booking/abc');
    const row = await screen.findByText('Customer return', { selector: 'dt' });
    expect(row.nextElementSibling?.textContent).toBe('Sat Dec 12, 10–10:30 am');
    expect(screen.queryByText('Customer return by')).toBeNull();
  });

  it('shows the booked time for a party self-return', async () => {
    stub(
      signedIn({
        'GET /api/admin/bookings/abc': json({
          ...BOOKING,
          product: 'party',
          selfReturn: true,
        }),
      }),
    );
    open('#/admin/booking/abc');
    expect(
      (await screen.findByText('Customer return', { selector: 'dt' }))
        .nextElementSibling?.textContent,
    ).toBe('Sat Dec 12, 1–4 PM');
  });

  it('pairs customer pickup and doorstep collection with their own appointments', async () => {
    const b = { ...BOOKING, selfPickup: true, dropoff: undefined };
    stub(signedIn({ 'GET /api/admin/bookings/abc': json(b) }));
    open('#/admin/booking/abc');
    const dates = (
      await screen.findByRole('heading', { name: 'Rental dates' })
    ).closest('section')!;
    expect(
      within(dates).getByText('Customer pick-up').nextElementSibling
        ?.textContent,
    ).toBe('Sat Dec 5, 8–11 AM');
    expect(
      within(dates).getByText('Collection').nextElementSibling?.textContent,
    ).toBe('Sat Dec 12, 1–4 PM');
  });

  it('a 500 on the day shows an error and Try again loads it', async () => {
    let fail = true;
    stub(
      signedIn({
        'GET /api/admin/day': () =>
          fail
            ? new Response('{"error":"x"}', { status: 500 })
            : new Response(JSON.stringify({ date: '2026-12-05', stops: [] })),
      }),
    );
    open('#/admin/day/2026-12-05');
    expect((await screen.findByRole('alert')).textContent).toBe(
      "Couldn't load this. Try again.",
    );
    fail = false;
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
    expect(await screen.findByText('No stops this day.')).toBeTruthy();
  });

  it.each(['#/admin/day/nope', '#/admin/day/%E0%A4%A'])(
    'an invalid date (%s) says so without calling the API',
    async (hash) => {
      const calls = stub(signedIn());
      open(hash);
      expect(await screen.findByText("That date isn't valid.")).toBeTruthy();
      expect(calls.some((c) => c.key.includes('/day'))).toBe(false);
    },
  );
});

describe('more device paths', () => {
  const device = (id: string) => ({
    id,
    createdAt: '2026-11-28T15:00:00Z',
    lastUsedAt: null,
  });
  const two = json({ devices: [device('d1'), device('d2')] });

  it('cancelling a removal makes no call', async () => {
    const calls = stub(signedIn({ 'GET /api/admin/devices': two }));
    open('#/admin/devices');
    fireEvent.click(
      await screen.findByRole('button', { name: 'Remove phone 2' }),
    );
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(screen.getByRole('button', { name: 'Remove phone 2' })).toBeTruthy();
    expect(calls.some((c) => c.key.startsWith('DELETE'))).toBe(false);
  });

  it('a 500 on remove shows a message', async () => {
    stub(
      signedIn({
        'GET /api/admin/devices': two,
        'DELETE /api/admin/devices/d2': res500,
      }),
    );
    open('#/admin/devices');
    fireEvent.click(
      await screen.findByRole('button', { name: 'Remove phone 2' }),
    );
    fireEvent.click(screen.getByRole('button', { name: 'Yes, remove it' }));
    expect((await screen.findByRole('alert')).textContent).toBe(
      "Couldn't remove that device. Try again.",
    );
  });

  it('cancelling new recovery codes makes no call, and an error shows a message', async () => {
    const calls = stub(
      signedIn({
        'GET /api/admin/devices': two,
        'POST /api/admin/recovery-codes/regenerate': res500,
      }),
    );
    open('#/admin/devices');
    fireEvent.click(
      await screen.findByRole('button', { name: 'Make new recovery codes' }),
    );
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(calls.some((c) => c.key.includes('regenerate'))).toBe(false);
    fireEvent.click(
      screen.getByRole('button', { name: 'Make new recovery codes' }),
    );
    fireEvent.click(
      screen.getByRole('button', { name: 'Yes, make new codes' }),
    );
    expect((await screen.findByRole('alert')).textContent).toBe(
      "Couldn't make new codes. Try again.",
    );
  });

  it('Make a new link replaces the invite', async () => {
    let n = 0;
    stub(
      signedIn({
        'GET /api/admin/devices': two,
        'POST /api/admin/devices/invite': () =>
          new Response(
            JSON.stringify({
              link: `https://site.test/#/admin/enrol?token=T${++n}`,
              expiresAt: new Date(Date.now() + 900_000).toISOString(),
            }),
            { status: 201 },
          ),
      }),
    );
    open('#/admin/devices');
    fireEvent.click(
      await screen.findByRole('button', { name: 'Add a backup phone' }),
    );
    expect(await screen.findByText(/token=T1/)).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Make a new link' }));
    expect(await screen.findByText(/token=T2/)).toBeTruthy();
    expect(screen.queryByText(/token=T1/)).toBeNull();
  });

  it('drops an invite once it has expired', async () => {
    stub(
      signedIn({
        'GET /api/admin/devices': two,
        'POST /api/admin/devices/invite': json(
          {
            link: 'https://site.test/#/admin/enrol?token=SOON',
            expiresAt: new Date(Date.now() + 100).toISOString(),
          },
          201,
        ),
      }),
    );
    open('#/admin/devices');
    fireEvent.click(
      await screen.findByRole('button', { name: 'Add a backup phone' }),
    );
    expect(await screen.findByText(/token=SOON/)).toBeTruthy();
    await waitFor(() => expect(screen.queryByText(/token=SOON/)).toBeNull());
    expect(
      screen.getByRole('button', { name: 'Add a backup phone' }),
    ).toBeTruthy();
  });
});

it('shows older owner handoff reminders as actionable booking links', async () => {
  window.location.hash = '#/admin';
  stub(
    signedIn({
      'GET /api/admin/handoff-reminders': json({
        reminders: [
          {
            bookingId: 'old',
            date: '2026-12-01',
            customerName: 'Pat Doe',
            selfPickup: true,
          },
        ],
      }),
    }),
  );
  render(<App />);
  const section = await screen.findByRole('region', {
    name: 'Handoffs to confirm',
  });
  const link = within(section).getByRole('link', {
    name: /Pat Doe.*Customer pick-up/,
  });
  expect(link.getAttribute('href')).toBe('#/admin/booking/old');
});
