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
import { resetTracking } from '../api';
import { balanceNote, quickKind } from './AdminActions';
import { historyText } from './AdminViews';

vi.mock('../shared/map', () => ({
  createMap: () => ({ setTrips() {}, fitToContent() {}, destroy() {} }),
  createStopsMap: () => ({ setStops() {}, destroy() {} }),
}));

type Handler = (body: Record<string, unknown>) => Response;
const json =
  (body: unknown, status = 200): Handler =>
  () =>
    new Response(JSON.stringify(body), { status });

interface Call {
  key: string;
  body: Record<string, unknown>;
  headers: Record<string, string>;
}

function stub(routes: Record<string, Handler>) {
  const calls: Call[] = [];
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), 'http://localhost');
      const key = `${init?.method ?? 'GET'} ${url.pathname}`;
      const body = init?.body ? JSON.parse(String(init.body)) : {};
      calls.push({
        key: key + url.search,
        body,
        headers: (init?.headers ?? {}) as Record<string, string>,
      });
      return (routes[key] ?? json({ error: 'unstubbed' }, 503))(body);
    }),
  );
  return calls;
}

const ME = {
  method: 'passkey',
  expiresAt: '2026-12-05T00:00:00Z',
  devices: 1,
  recoveryCodesRemaining: 10,
};

const DAYS = Array.from({ length: 14 }, (_, i) => ({
  date: `2026-12-${String(5 + i).padStart(2, '0')}`,
  dropoff: 0,
  handoffPickup: 0,
  pickup: 0,
  selfReturn: 0,
  total: 0,
  needsAttention: 0,
}));

const base = (extra: Record<string, Handler> = {}) => ({
  'GET /api/admin/me': json(ME),
  'GET /api/admin/upcoming': json({
    from: '2026-12-05',
    to: '2026-12-18',
    days: DAYS,
  }),
  ...extra,
});

const BOOKING = {
  cancelFreeHours: 72,
  id: 'abc',
  revision: 12,
  status: 'confirmed',
  mode: 'live',
  plan: 'standard',
  dropoffDate: '2026-12-05',
  dropoffWindow: 'sat-am',
  dropoffWindowLabel: 'Sat 8–11 AM',
  pickupDate: '2026-12-12',
  pickupWindow: 'sat-pm',
  pickupWindowLabel: 'Sat 1–4 PM',
  contact: { name: 'Ann Lee', phone: '(513) 555-0101', email: 'a@example.com' },
  notes: '',
  dropoff: { label: '10 Drop St', lat: 39.07, lng: -84.17 },
  pickup: { label: '20 Pick Rd', lat: 39.02, lng: -83.92 },
  selfPickup: false,
  selfReturn: false,
  packs: { bigTotes: 2, smallTotes: 1, dollies: 1 },
  quote: {
    lines: [],
    subtotalCents: 11500,
    taxCents: 0,
    totalCents: 11500,
    depositCents: 2500,
    dueLaterCents: 9000,
    needsReview: false,
  },
  depositCents: 2500,
  dueLaterCents: 9000,
  cardSaved: true,
  hasSession: true,
  createdAt: '2026-11-28T15:00:00Z',
  missingItems: false,
  history: [],
  depositPaid: true,
  depositPaidAt: '2026-11-28T16:00:00Z',
  refunded: false,
  refundFailed: false,
  balance: {
    cents: 9000,
    status: 'due',
    attempts: 0,
    maxAttempts: 5,
    refunded: false,
    canCharge: true,
  },
  extras: [],
};

function openBooking(b: object, routes: Record<string, Handler> = {}) {
  let current = b;
  const calls = stub(
    base({ 'GET /api/admin/bookings/abc': () => json(current)({}), ...routes }),
  );
  window.history.replaceState(null, '', '/#/admin/booking/abc');
  render(<App />);
  return { calls, set: (n: object) => (current = n) };
}

const click = (target: string | RegExp | HTMLElement) =>
  fireEvent.click(
    typeof target === 'string' || target instanceof RegExp
      ? screen.getByRole('button', { name: target })
      : target,
  );
const find = (name: string | RegExp) => screen.findByRole('button', { name });
const post = (calls: Call[], path: string) =>
  calls.find((c) => c.key === `POST /api/admin/bookings/abc/${path}`);

beforeEach(() => {
  resetTracking();
  Object.defineProperty(navigator, 'clipboard', {
    value: { writeText: vi.fn().mockResolvedValue(undefined) },
    configurable: true,
  });
});
afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  sessionStorage.clear();
  window.history.replaceState(null, '', '/');
});

describe('confirmed and delivered actions', () => {
  it('marks delivered after a confirm and refreshes', async () => {
    const { calls, set } = openBooking(BOOKING, {
      'POST /api/admin/bookings/abc/delivered': json({
        id: 'abc',
        status: 'delivered',
      }),
    });
    click(await find('Mark delivered'));
    expect(post(calls, 'delivered')).toBeUndefined();
    set({ ...BOOKING, status: 'delivered' });
    click(screen.getByRole('button', { name: 'Yes, mark delivered' }));
    expect(await screen.findByText('Marked delivered.')).toBeTruthy();
    expect(post(calls, 'delivered')?.body).toEqual({ revision: 12 });
    expect(post(calls, 'delivered')?.headers['Content-Type']).toBe(
      'application/json',
    );
    expect(await find('Mark collected')).toBeTruthy();
    expect(
      calls.filter((c) => c.key === 'GET /api/admin/bookings/abc'),
    ).toHaveLength(2);
  });

  it('labels a self-pickup booking "handed over" and a self-return "returned"', async () => {
    openBooking({ ...BOOKING, selfPickup: true });
    expect(await find('Mark handed over')).toBeTruthy();
    cleanup();
    openBooking({ ...BOOKING, status: 'delivered', selfReturn: true });
    expect(await find('Mark returned')).toBeTruthy();
  });

  it('collects with counts, warning live when one is short', async () => {
    const { calls } = openBooking(
      { ...BOOKING, status: 'delivered' },
      {
        'POST /api/admin/bookings/abc/collected': json({
          id: 'abc',
          status: 'collected',
          missingItems: true,
        }),
      },
    );
    click(await find('Mark collected'));
    expect(screen.getByText('2 went out')).toBeTruthy();
    expect(screen.queryByText('Something is short')).toBeNull();
    click('Fewer big totes back');
    expect(screen.getByText('Something is short')).toBeTruthy();
    expect(screen.getByText('Big totes: 1 back of 2, 1 short')).toBeTruthy();
    click('More big totes back');
    expect(screen.queryByText('Something is short')).toBeNull();
    click('Fewer dollies back');
    expect(screen.getByText('Dollies: 0 back of 1, 1 short')).toBeTruthy();
    click(screen.getByRole('button', { name: 'Yes, mark collected' }));
    expect(
      await screen.findByText(
        'Marked collected. Something is short: see the booking.',
      ),
    ).toBeTruthy();
    expect(post(calls, 'collected')?.body).toEqual({
      bigTotes: 2,
      dollies: 0,
    });
  });

  it('shows counts, missing items and the went-out numbers once collected', async () => {
    openBooking({
      ...BOOKING,
      status: 'collected',
      missingItems: true,
      countsOut: { bigTotes: 2, smallTotes: 1, dollies: 1 },
      countsReturned: { bigTotes: 1, smallTotes: 1, dollies: 1 },
    });
    expect(await screen.findByText('Items missing')).toBeTruthy();
    expect(screen.getByText(/Big totes: 1 back of 2, 1 short/)).toBeTruthy();
  });
});

describe('review, decline and approve', () => {
  const review = { ...BOOKING, status: 'pending_review', depositPaid: false };

  it('approve charges and says so', async () => {
    const { calls } = openBooking(review, {
      'POST /api/admin/bookings/abc/approve': json({
        id: 'abc',
        status: 'confirmed',
        charged: 2500,
      }),
    });
    click(await find('Approve and charge $25'));
    click(screen.getByRole('button', { name: 'Yes, charge $25' }));
    expect(await screen.findByText('Charged $25')).toBeTruthy();
    expect(post(calls, 'approve')?.body).toEqual({});
  });

  it('approve with no card shows no approve button', async () => {
    openBooking({ ...review, cardSaved: false });
    await find('Decline');
    expect(screen.queryByRole('button', { name: /Approve/ })).toBeNull();
  });

  it('approve that needs the customer says to text the pay link', async () => {
    openBooking(review, {
      'POST /api/admin/bookings/abc/approve': json({
        id: 'abc',
        status: 'awaiting_payment',
        payLink: 'https://pay.example/x',
      }),
    });
    click(await find('Approve and charge $25'));
    click(screen.getByRole('button', { name: 'Yes, charge $25' }));
    expect(
      await screen.findByText(
        'Card needs the customer: text them the pay link',
      ),
    ).toBeTruthy();
  });

  it('declines with a reason', async () => {
    const { calls } = openBooking(review, {
      'POST /api/admin/bookings/abc/decline': json({
        id: 'abc',
        status: 'declined',
      }),
    });
    click(await find('Decline'));
    fireEvent.input(screen.getByLabelText(/Reason/), {
      target: { value: ' too far ' },
    });
    click(screen.getByRole('button', { name: 'Yes, decline' }));
    expect(await screen.findByText('Declined.')).toBeTruthy();
    expect(post(calls, 'decline')?.body).toEqual({ reason: 'too far' });
  });

  it('declines with no reason sending an empty object', async () => {
    const { calls } = openBooking(review, {
      'POST /api/admin/bookings/abc/decline': json({ id: 'abc' }),
    });
    click(await find('Decline'));
    click(screen.getByRole('button', { name: 'Yes, decline' }));
    await screen.findByText('Declined.');
    expect(post(calls, 'decline')?.body).toEqual({});
  });
});

describe('awaiting payment', () => {
  const waiting = {
    ...BOOKING,
    status: 'awaiting_payment',
    depositPaid: false,
    payLink: 'https://pay.example/abc',
    managePath: '/?manage=sample',
  };

  it('shares the verified manage sign-in instead of the raw Stripe URL', async () => {
    const link = window.location.origin + waiting.managePath;
    openBooking(waiting);
    expect(await screen.findAllByText(link)).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Copy pay link' }));
    await waitFor(() =>
      expect(navigator.clipboard.writeText).toHaveBeenCalledWith(link),
    );
    const sms = screen
      .getByRole('link', { name: 'Text the pay link' })
      .getAttribute('href') as string;
    expect(sms.startsWith('sms:5135550101?&body=')).toBe(true);
    const text = decodeURIComponent(sms.split('body=')[1]);
    expect(text).toContain(link);
    expect(text).not.toContain(waiting.payLink);
    expect(text).toContain('$25');
    expect(text).toContain('Ann');
  });

  it('makes a new pay link through approve', async () => {
    const { calls } = openBooking(waiting, {
      'POST /api/admin/bookings/abc/approve': json({
        id: 'abc',
        status: 'awaiting_payment',
        payLink: 'https://pay.example/new',
      }),
    });
    click(await find('Make a new pay link'));
    click(screen.getByRole('button', { name: 'Yes, make a new link' }));
    expect(await screen.findByText(/Card needs the customer/)).toBeTruthy();
    expect(post(calls, 'approve')).toBeTruthy();
  });
});

describe('cancel', () => {
  const cancelRoute = (out: object) => ({
    'POST /api/admin/bookings/abc/cancel': json({
      id: 'abc',
      status: 'cancelled',
      ...out,
    }),
  });

  it('says pick-up, not delivery, in the cancel terms of a self-pickup booking', async () => {
    openBooking({ ...BOOKING, selfPickup: true });
    click(await find('Cancel booking'));
    expect(
      screen.getByText(
        "Our terms: full deposit back if cancelled 72+ hours before pick-up, or if we can't serve the booking.",
      ),
    ).toBeTruthy();
  });

  it('shows the party cutoff supplied with the booking', async () => {
    openBooking({ ...BOOKING, product: 'party', cancelFreeHours: 48 });
    click(await find('Cancel booking'));
    expect(
      screen.getByText(/cancelled 48\+ hours before delivery/),
    ).toBeTruthy();
  });

  it('is disabled until a choice is made, and neither is preselected', async () => {
    openBooking(BOOKING);
    click(await find('Cancel booking'));
    const submit = screen.getByRole('button', {
      name: 'Yes, cancel booking',
    }) as HTMLButtonElement;
    expect(submit.disabled).toBe(true);
    const radios = screen.getAllByRole('radio') as HTMLInputElement[];
    expect(radios.map((r) => r.checked)).toEqual([false, false]);
    expect(
      screen.getByText(
        "Our terms: full deposit back if cancelled 72+ hours before delivery, or if we can't serve the booking.",
      ),
    ).toBeTruthy();
    fireEvent.click(screen.getByLabelText('Keep the deposit'));
    expect(submit.disabled).toBe(false);
  });

  it('refund choice sends refund true and the reason', async () => {
    const { calls } = openBooking(BOOKING, cancelRoute({ refunded: true }));
    click(await find('Cancel booking'));
    fireEvent.click(screen.getByLabelText('Refund the $25 deposit'));
    fireEvent.input(screen.getByLabelText(/Reason/), {
      target: { value: 'sick' },
    });
    click('Yes, cancel booking');
    expect(await screen.findByText('Cancelled. Refund sent.')).toBeTruthy();
    expect(post(calls, 'cancel')?.body).toEqual({
      refund: true,
      reason: 'sick',
    });
  });

  it('keep choice sends refund false', async () => {
    const { calls } = openBooking(
      { ...BOOKING, status: 'delivered' },
      cancelRoute({ refunded: false }),
    );
    click(await find('Cancel booking'));
    fireEvent.click(screen.getByLabelText('Keep the deposit'));
    click('Yes, cancel booking');
    expect(await screen.findByText('Cancelled. Deposit kept.')).toBeTruthy();
    expect(post(calls, 'cancel')?.body).toEqual({ refund: false });
  });

  it('a failed refund says to retry below', async () => {
    openBooking(BOOKING, cancelRoute({ refunded: false, refundFailed: true }));
    click(await find('Cancel booking'));
    fireEvent.click(screen.getByLabelText('Refund the $25 deposit'));
    click('Yes, cancel booking');
    expect(
      await screen.findByText('Cancelled, but the refund failed. Retry below.'),
    ).toBeTruthy();
  });

  it('reports a balance refund failure even when the deposit was refunded', async () => {
    openBooking(
      BOOKING,
      cancelRoute({ refunded: true, balanceRefundFailed: true }),
    );
    click(await find('Cancel booking'));
    fireEvent.click(screen.getByLabelText('Refund the $25 deposit'));
    click('Yes, cancel booking');
    expect(
      await screen.findByText(
        'Cancelled, but the balance refund failed. Retry it in the Balance card.',
      ),
    ).toBeTruthy();
  });

  it('with nothing paid, hides the refund option and sends refund false', async () => {
    const { calls } = openBooking(
      { ...BOOKING, status: 'awaiting_payment', depositPaid: false },
      cancelRoute({ refunded: false }),
    );
    click(await find('Cancel booking'));
    expect(screen.queryAllByRole('radio')).toHaveLength(0);
    expect(screen.getByText(/No deposit was paid/)).toBeTruthy();
    click('Yes, cancel booking');
    await screen.findByText('Cancelled. Nothing was charged.');
    expect(post(calls, 'cancel')?.body).toEqual({ refund: false });
  });

  it('retries a failed refund', async () => {
    const failed = { ...BOOKING, status: 'cancelled', refundFailed: true };
    const { calls, set } = openBooking(failed, {
      'POST /api/admin/bookings/abc/refund': json({
        id: 'abc',
        status: 'cancelled',
        refunded: true,
      }),
    });
    expect(
      await screen.findByText('Refund failed', { selector: '.badge' }),
    ).toBeTruthy();
    click('Retry deposit refund');
    set({ ...failed, refundFailed: false, refunded: true });
    click(screen.getByRole('button', { name: 'Yes, retry the refund' }));
    expect(await screen.findByText('Refund sent.')).toBeTruthy();
    expect(post(calls, 'refund')?.body).toEqual({});
  });

  it('checks a pending deposit refund without claiming it was sent', async () => {
    openBooking(
      { ...BOOKING, status: 'cancelled', refundPending: true },
      {
        'POST /api/admin/bookings/abc/refund': json({
          id: 'abc',
          status: 'cancelled',
          refunded: false,
          refundPending: true,
        }),
      },
    );
    expect(
      await screen.findByText('Refund pending', { selector: '.badge' }),
    ).toBeTruthy();
    click('Check deposit refund');
    click('Check refund');
    expect(await screen.findByText('Deposit refund pending.')).toBeTruthy();
    expect(screen.queryByText('Refund sent.')).toBeNull();
  });

  it('reports when a retry refund fails again', async () => {
    const failed = { ...BOOKING, status: 'cancelled', refundFailed: true };
    openBooking(failed, {
      'POST /api/admin/bookings/abc/refund': json({
        id: 'abc',
        status: 'cancelled',
        refunded: false,
        refundFailed: true,
      }),
    });
    click(await find('Retry deposit refund'));
    click(screen.getByRole('button', { name: 'Yes, retry the refund' }));
    expect(
      await screen.findByText('The refund failed again. Try again later.'),
    ).toBeTruthy();
  });
});

describe('action errors', () => {
  it.each([
    [409, 'wrong_status', 'This booking changed. Refresh.', true],
    [
      409,
      'no_deposit_on_record',
      "No deposit payment is on record for this booking, so there's nothing to refund.",
      true,
    ],
    [
      400,
      'invalid_request',
      "That didn't work. Check it and try again.",
      false,
    ],
    [503, 'payments_unavailable', "Payments aren't set up yet.", false],
    [502, 'stripe_unavailable', "Stripe didn't respond. Try again.", false],
    [500, 'oops', "Couldn't reach the server. Try again.", false],
  ])('%i %s', async (status, code, text, reloads) => {
    const { calls } = openBooking(BOOKING, {
      'POST /api/admin/bookings/abc/delivered': json({ error: code }, status),
    });
    click(await find('Mark delivered'));
    click(screen.getByRole('button', { name: 'Yes, mark delivered' }));
    expect((await screen.findByRole('alert')).textContent).toBe(text);
    if (reloads) {
      await waitFor(() =>
        expect(
          calls.filter((c) => c.key === 'GET /api/admin/bookings/abc'),
        ).toHaveLength(2),
      );
    } else {
      expect(
        calls.filter((c) => c.key === 'GET /api/admin/bookings/abc'),
      ).toHaveLength(1);
    }
  });

  it('no reply says the action may have gone through, reloads, and clears once refreshed', async () => {
    let releaseReload!: () => void;
    let gets = 0;
    const calls = stub(
      base({
        'GET /api/admin/bookings/abc': () => {
          gets++;
          if (gets === 1) return json(BOOKING)({});
          return new Promise<Response>((resolve) => {
            releaseReload = () =>
              resolve(json({ ...BOOKING, status: 'delivered' })({}));
          }) as unknown as Response;
        },
        'POST /api/admin/bookings/abc/delivered': () => {
          throw new TypeError('network');
        },
      }),
    );
    window.history.replaceState(null, '', '/#/admin/booking/abc');
    render(<App />);
    click(await find('Mark delivered'));
    click(screen.getByRole('button', { name: 'Yes, mark delivered' }));
    expect((await screen.findByRole('alert')).textContent).toBe(
      'No reply. The action may have gone through. Refreshing…',
    );
    await waitFor(() =>
      expect(
        calls.filter((c) => c.key === 'GET /api/admin/bookings/abc'),
      ).toHaveLength(2),
    );
    releaseReload();
    expect(await find('Mark collected')).toBeTruthy();
    await waitFor(() =>
      expect(
        screen.queryByText(
          'No reply. The action may have gone through. Refreshing…',
        ),
      ).toBeNull(),
    );
  });

  it.each(['hold_unavailable', 'booking_unavailable'])(
    'a 503 %s reloads the booking',
    async (code) => {
      const { calls } = openBooking(BOOKING, {
        'POST /api/admin/bookings/abc/delivered': json({ error: code }, 503),
      });
      click(await find('Mark delivered'));
      click(screen.getByRole('button', { name: 'Yes, mark delivered' }));
      await screen.findByRole('alert');
      await waitFor(() =>
        expect(
          calls.filter((c) => c.key === 'GET /api/admin/bookings/abc'),
        ).toHaveLength(2),
      );
    },
  );

  it('money calls wait 28 s, others 10 s', async () => {
    const spy = vi.spyOn(AbortSignal, 'timeout');
    openBooking(BOOKING, {
      'POST /api/admin/bookings/abc/delivered': json({ id: 'abc' }),
    });
    click(await find('Mark delivered'));
    spy.mockClear();
    click(screen.getByRole('button', { name: 'Yes, mark delivered' }));
    await screen.findByText('Marked delivered.');
    // Marking delivered charges the balance, so it waits like the other money calls.
    expect(spy.mock.calls.some((c) => c[0] === 28_000)).toBe(true);
    cleanup();

    openBooking(
      { ...BOOKING, status: 'pending_review' },
      { 'POST /api/admin/bookings/abc/decline': json({ id: 'abc' }) },
    );
    click(await find('Decline'));
    spy.mockClear();
    click('Yes, decline');
    await screen.findByText('Declined.');
    expect(spy.mock.calls.every((c) => c[0] === 10_000)).toBe(true);
    cleanup();

    openBooking(BOOKING, {
      'POST /api/admin/bookings/abc/cancel': json({ id: 'abc' }),
    });
    click(await find('Cancel booking'));
    fireEvent.click(screen.getByLabelText('Keep the deposit'));
    spy.mockClear();
    click('Yes, cancel booking');
    await screen.findByText(/^Cancelled/);
    expect(spy.mock.calls.some((c) => c[0] === 28_000)).toBe(true);
    cleanup();

    openBooking(
      { ...BOOKING, status: 'pending_review', cardSaved: true },
      {
        'POST /api/admin/bookings/abc/approve': json({
          id: 'abc',
          charged: 2500,
        }),
      },
    );
    click(await find(/Approve and charge/));
    spy.mockClear();
    click(screen.getByRole('button', { name: /Yes, charge/ }));
    await screen.findByText('Charged $25');
    expect(spy.mock.calls.some((c) => c[0] === 28_000)).toBe(true);
    cleanup();

    openBooking(
      { ...BOOKING, status: 'cancelled', refundFailed: true },
      {
        'POST /api/admin/bookings/abc/refund': json({
          id: 'abc',
          status: 'cancelled',
          refunded: true,
        }),
      },
    );
    click(await find('Retry deposit refund'));
    spy.mockClear();
    click(screen.getByRole('button', { name: 'Yes, retry the refund' }));
    await screen.findByText('Refund sent.');
    expect(spy.mock.calls.some((c) => c[0] === 28_000)).toBe(true);
    spy.mockRestore();
  });

  it('says what happened to the balance when marking delivered', async () => {
    openBooking(BOOKING, {
      'POST /api/admin/bookings/abc/delivered': json({
        id: 'abc',
        status: 'delivered',
        balance: 'failed',
      }),
    });
    click(await find('Mark delivered'));
    click(screen.getByRole('button', { name: 'Yes, mark delivered' }));
    expect(
      await screen.findByText(
        /Marked delivered\. The balance couldn't be charged/,
      ),
    ).toBeTruthy();
  });

  it.each([
    ['paid', ' Balance charged.'],
    ['failed', " The balance couldn't be charged: see the booking."],
    ['action_required', " The balance couldn't be charged: see the booking."],
    [
      'ambiguous',
      " The balance charge didn't get an answer. It will be retried: see the booking.",
    ],
    ['none', ''],
    [undefined, ''],
  ])('formats the balance notice for %s', (balance, want) => {
    expect(balanceNote({ id: 'abc', status: 'delivered', balance })).toBe(want);
  });

  it.each([
    ['refunded', 'Balance refunded.'],
    ['failed', 'The balance refund failed. Try again later.'],
    ['pending', 'The balance refund is pending.'],
  ])('retries a balance refund and reports %s', async (status, message) => {
    const { calls } = openBooking(
      {
        ...BOOKING,
        status: 'cancelled',
        balance: {
          ...BOOKING.balance,
          status: 'paid',
          canCharge: false,
          refundStatus: 'failed',
        },
      },
      {
        'POST /api/admin/bookings/abc/refund-balance': json({
          id: 'abc',
          balanceRefundStatus: status,
        }),
      },
    );
    click(await find('Retry balance refund'));
    expect(post(calls, 'refund-balance')).toBeUndefined();
    const timeout = vi.spyOn(AbortSignal, 'timeout');
    try {
      click('Retry balance refund');
      expect(await screen.findByText(message)).toBeTruthy();
      expect(post(calls, 'refund-balance')?.body).toEqual({});
      expect(timeout).toHaveBeenCalledWith(28_000);
    } finally {
      timeout.mockRestore();
    }
  });

  it('shows a failed balance and charges it now after a confirm', async () => {
    const { calls } = openBooking(
      {
        ...BOOKING,
        status: 'delivered',
        balance: {
          cents: 9000,
          status: 'failed',
          attempts: 5,
          maxAttempts: 5,
          errorKind: 'card_declined',
          refunded: false,
          canCharge: true,
        },
      },
      {
        'POST /api/admin/bookings/abc/charge-balance': json({
          id: 'abc',
          balance: 'paid',
        }),
      },
    );
    expect(await screen.findByText('Card declined')).toBeTruthy();
    expect(screen.getByText('5 of 5 automatic')).toBeTruthy();
    expect(screen.getByText('card declined')).toBeTruthy();
    click('Charge balance now');
    click(screen.getByRole('button', { name: 'Yes, charge $90.00' }));
    expect(await screen.findByText('Balance charged.')).toBeTruthy();
    expect(
      calls.filter(
        (c) => c.key === 'POST /api/admin/bookings/abc/charge-balance',
      ),
    ).toHaveLength(1);
  });

  it('reuses the same extra submission after an unanswered request', async () => {
    let sends = 0;
    const { calls } = openBooking(
      { ...BOOKING, status: 'delivered' },
      {
        'POST /api/admin/bookings/abc/charges': (body) => {
          sends++;
          return sends === 1
            ? json({ error: 'booking_unavailable' }, 503)(body)
            : json({ id: body.submissionId, status: 'paid' }, 201)(body);
        },
      },
    );
    click(await find('Add an extra charge'));
    fireEvent.input(screen.getByLabelText('Amount in dollars'), {
      target: { value: '25' },
    });
    click('Charge now');
    const retry = await find('Check charge');
    await waitFor(() =>
      expect((retry as HTMLButtonElement).disabled).toBe(false),
    );
    click(retry);
    await screen.findByText('Late return charged $25.00.');
    const submitted = calls.filter(
      (c) => c.key === 'POST /api/admin/bookings/abc/charges',
    );
    expect(submitted).toHaveLength(2);
    expect(submitted[0].body).toEqual(submitted[1].body);
  });

  it.each(['paid', 'failed'])(
    'clears a recovered %s extra before allowing a new charge',
    async (status) => {
      const key = 'readyborrow.extra.abc';
      const extra = {
        id: 'old-extra',
        kind: 'late',
        amountCents: 2500,
        note: 'Previous amount',
        status,
        createdAt: '2026-12-12T10:00:00Z',
      };
      sessionStorage.setItem(
        key,
        JSON.stringify({
          submissionId: extra.id,
          kind: extra.kind,
          amountCents: extra.amountCents,
          note: extra.note,
        }),
      );
      const { calls } = openBooking({
        ...BOOKING,
        status: 'delivered',
        extras: [extra],
      });
      click(await find('Add an extra charge'));
      await waitFor(() => expect(sessionStorage.getItem(key)).toBeNull());
      expect(
        (screen.getByLabelText('Amount in dollars') as HTMLInputElement).value,
      ).toBe('');
      expect((screen.getByLabelText(/Note/) as HTMLInputElement).value).toBe(
        '',
      );
      click('Charge now');
      expect(post(calls, 'charges')).toBeUndefined();
    },
  );

  it.each([
    [400, 'invalid_charge', false],
    [409, 'no_saved_card', false],
    [409, 'submission_conflict', false],
    [408, 'timeout', true],
    [429, 'rate_limited', true],
  ])('handles an extra response of %i %s', async (status, code, keep) => {
    const key = 'readyborrow.extra.abc';
    openBooking(
      { ...BOOKING, status: 'delivered' },
      {
        'POST /api/admin/bookings/abc/charges': json({ error: code }, status),
      },
    );
    click(await find('Add an extra charge'));
    fireEvent.input(screen.getByLabelText('Amount in dollars'), {
      target: { value: '25' },
    });
    click('Charge now');
    await screen.findByRole('alert');
    expect(!!sessionStorage.getItem(key)).toBe(keep);
    if (keep) {
      click(await find('Start over'));
      expect(sessionStorage.getItem(key)).toBeNull();
      expect(
        (screen.getByLabelText('Amount in dollars') as HTMLInputElement).value,
      ).toBe('');
    }
    expect(((await find('Charge now')) as HTMLButtonElement).disabled).toBe(
      false,
    );
  });

  it('adds an extra charge, validates the amount and lists the charges', async () => {
    const { calls } = openBooking(
      {
        ...BOOKING,
        status: 'delivered',
        extras: [
          {
            id: 'e1',
            kind: 'damage',
            amountCents: 4000,
            status: 'failed',
            note: 'Cracked lid',
            createdAt: '2026-12-12T10:00:00Z',
          },
        ],
      },
      {
        'POST /api/admin/bookings/abc/charges': (body) =>
          json({ id: 'e2', status: 'paid', ...body }, 201)(body),
      },
    );
    expect(await screen.findByText('Damage: Cracked lid')).toBeTruthy();
    expect(screen.getByText('Declined. Handle by phone')).toBeTruthy();
    click('Add an extra charge');
    click('Charge now');
    expect(screen.getByRole('alert').textContent).toMatch(/\$0\.01 to \$1,000/);
    expect(calls.some((c) => c.key.startsWith('POST'))).toBe(false);
    fireEvent.change(screen.getByLabelText('What for'), {
      target: { value: 'extension' },
    });
    fireEvent.input(screen.getByLabelText('Amount in dollars'), {
      target: { value: '$25.5' },
    });
    fireEvent.input(screen.getByLabelText(/Note/), {
      target: { value: 'One more week' },
    });
    click('Charge now');
    expect(await screen.findByText('Extension charged $25.50.')).toBeTruthy();
    const post = calls.find(
      (c) => c.key === 'POST /api/admin/bookings/abc/charges',
    );
    expect(post?.body).toEqual({
      submissionId: expect.stringMatching(/^[0-9a-f-]{36}$/),
      kind: 'extension',
      amountCents: 2550,
      note: 'One more week',
    });
  });

  it('dismissing a booking confirm with Not yet sends no request, and switching bookings clears notices', async () => {
    const { calls } = openBooking(BOOKING, {
      'GET /api/admin/bookings/def': json({ ...BOOKING, id: 'def' }),
      'POST /api/admin/bookings/abc/delivered': json({ id: 'abc' }),
    });
    click(await find('Mark delivered'));
    click('Not yet');
    expect(
      screen.queryByRole('button', { name: 'Yes, mark delivered' }),
    ).toBeNull();
    expect(calls.some((c) => c.key.startsWith('POST'))).toBe(false);

    click('Mark delivered');
    click(screen.getByRole('button', { name: 'Yes, mark delivered' }));
    expect(await screen.findByText('Marked delivered.')).toBeTruthy();

    window.location.hash = '#/admin/booking/def';
    fireEvent(window, new HashChangeEvent('hashchange'));
    await waitFor(() =>
      expect(calls.some((c) => c.key === 'GET /api/admin/bookings/def')).toBe(
        true,
      ),
    );
    expect(screen.queryByText('Marked delivered.')).toBeNull();
  });

  it('a 401 returns to sign-in', async () => {
    openBooking(BOOKING, {
      'POST /api/admin/bookings/abc/delivered': json(
        { error: 'unauthorized' },
        401,
      ),
    });
    click(await find('Mark delivered'));
    click(screen.getByRole('button', { name: 'Yes, mark delivered' }));
    expect(await find('Sign in with passkey')).toBeTruthy();
  });
});

describe('history and payment fields', () => {
  it('shows history newest first with readable labels', async () => {
    openBooking({
      ...BOOKING,
      status: 'cancelled',
      refunded: true,
      refundedAt: '2026-12-02T15:00:00Z',
      history: [
        {
          at: '2026-12-01T15:00:00Z',
          action: 'approved',
          details: { charged: 2500 },
        },
        {
          at: '2026-12-02T14:00:00Z',
          action: 'cancelled',
          details: { refund: true, reason: 'sick' },
        },
        {
          at: '2026-12-02T15:00:00Z',
          action: 'refunded',
          details: { refunded: 2500 },
        },
      ],
    });
    await screen.findByText('Deposit paid');
    const items = within(document.body)
      .getAllByRole('listitem')
      .map((li) => li.textContent as string)
      .filter((t) => /Approved|Cancelled|Refund sent/.test(t));
    expect(items[0]).toContain('Refund sent · $25');
    expect(items[1]).toContain('Cancelled · deposit refund requested');
    expect(items[1]).toContain('“sick”');
    expect(items[2]).toContain('Approved and charged · $25');
    expect(screen.getByText('Deposit paid')).toBeTruthy();
    expect(screen.getByText('Refunded')).toBeTruthy();
  });

  it('shows paid deposit and Card saved Yes on a paid payment-mode booking', async () => {
    openBooking({
      ...BOOKING,
      cardSaved: false,
      hasSavedCard: true,
      hasSession: true,
      depositPaid: true,
      depositPaidAt: '2026-12-01T15:09:00Z',
      balance: {
        ...BOOKING.balance,
        status: 'paid',
        attempts: 1,
        canCharge: false,
      },
    });
    expect(await screen.findByText('$25.00 (paid)')).toBeTruthy();
    expect(screen.queryByText(/checkout started/)).toBeNull();
    const cardRow = screen.getByText('Card saved').closest('.admin-kv')!;
    expect(within(cardRow as HTMLElement).getByText('Yes')).toBeTruthy();
    // Paid balance does not show automatic attempt counters.
    expect(screen.queryByText(/automatic/)).toBeNull();
  });

  it('shows checkout started and Card saved No on an unpaid checkout session', async () => {
    openBooking({
      ...BOOKING,
      status: 'pending_payment',
      cardSaved: false,
      hasSavedCard: false,
      hasSession: true,
      depositPaid: false,
      depositPaidAt: undefined,
      balance: {
        ...BOOKING.balance,
        status: 'action_required',
        attempts: 1,
        errorKind: 'authentication_required',
        canCharge: false,
      },
    });
    expect(await screen.findByText('$25.00 (checkout started)')).toBeTruthy();
    const cardRow = screen.getByText('Card saved').closest('.admin-kv')!;
    expect(within(cardRow as HTMLElement).getByText('No')).toBeTruthy();
    expect(
      screen.getByText(/Text the customer their manage link/),
    ).toBeTruthy();
  });

  it('labels the payment history entries', () => {
    expect(historyText({ at: '', action: 'paid', details: {} })).toBe(
      'Deposit paid',
    );
    expect(historyText({ at: '', action: 'refunded_late', details: {} })).toBe(
      'Late payment refunded',
    );
    expect(
      historyText({ at: '', action: 'refunded_duplicate', details: {} }),
    ).toBe('Duplicate payment refunded');
  });

  it('describes collected counts', () => {
    expect(
      historyText({
        at: '',
        action: 'collected',
        details: { counts: { bigTotes: 1, smallTotes: 0, dollies: 2 } },
      }),
    ).toBe('Marked collected · 1 big tote, 2 dollies back');
    expect(
      historyText({
        at: '',
        action: 'cancelled',
        details: { refund: false },
      }),
    ).toBe('Cancelled · deposit kept');
    expect(historyText({ at: '', action: 'odd_thing', details: {} })).toBe(
      'odd thing',
    );
    expect(quickKind('dropoff', 'delivered')).toBeNull();
    expect(quickKind('handoff_pickup', 'delivered')).toBeNull();
    expect(quickKind('pickup', 'collected')).toBeNull();
    expect(quickKind('self_return', 'collected')).toBeNull();
  });
});

const STOP = {
  bookingId: 'abc',
  revision: 12,
  windowId: 'am',
  windowLabel: 'Sat 8–11 AM',
  customerName: 'Ann Lee',
  customerPhone: '(513) 555-0101',
  address: { label: '10 Drop St', lat: 39.07, lng: -84.17 },
  packs: { bigTotes: 2, smallTotes: 1, dollies: 0 },
};

function openDay(stops: object[], routes: Record<string, Handler> = {}) {
  const calls = stub(
    base({
      'GET /api/admin/day': json({ date: '2026-12-05', stops }),
      ...routes,
    }),
  );
  window.history.replaceState(null, '', '/#/admin/day/2026-12-05');
  render(<App />);
  return calls;
}

describe('day view quick actions', () => {
  it('shows the status badge and a Delivered button on a confirmed drop-off', async () => {
    const calls = openDay(
      [
        { ...STOP, kind: 'dropoff', status: 'confirmed' },
        { ...STOP, bookingId: 'z', kind: 'pickup', status: 'confirmed' },
      ],
      {
        'POST /api/admin/bookings/abc/delivered': json({ id: 'abc' }),
      },
    );
    expect(await screen.findAllByText('Confirmed')).toHaveLength(2);
    // The pickup stop of a confirmed booking has no button.
    expect(
      screen.getAllByRole('button', { name: /Delivered|Collected/ }),
    ).toHaveLength(1);
    click(await find('Delivered for Ann Lee'));
    click(screen.getByRole('button', { name: 'Yes, mark delivered' }));
    expect(await screen.findByText('Ann Lee: Marked delivered.')).toBeTruthy();
    expect(post(calls, 'delivered')).toBeTruthy();
    await waitFor(() =>
      expect(
        calls.filter((c) => c.key.startsWith('GET /api/admin/day')),
      ).toHaveLength(2),
    );
  });

  it('Collected opens the steppers prefilled with the packs', async () => {
    const calls = openDay([{ ...STOP, kind: 'pickup', status: 'delivered' }], {
      'POST /api/admin/bookings/abc/collected': json({
        id: 'abc',
        missingItems: false,
      }),
    });
    expect(await screen.findByText('Delivered')).toBeTruthy();
    click(await find('Collected for Ann Lee'));
    click('Fewer big totes back');
    expect(screen.getByText('Big totes: 1 back of 2, 1 short')).toBeTruthy();
    click('Yes, mark collected');
    expect(await screen.findByText('Ann Lee: Marked collected.')).toBeTruthy();
    expect(post(calls, 'collected')?.body).toEqual({
      bigTotes: 1,
      dollies: 0,
    });
  });

  it('a self-return stop says Returned; a handoff says Handed over', async () => {
    openDay([
      { ...STOP, kind: 'self_return', status: 'delivered' },
      { ...STOP, bookingId: 'h', kind: 'handoff_pickup', status: 'confirmed' },
    ]);
    expect(await find(/Returned/)).toBeTruthy();
    expect(screen.getByRole('button', { name: /Handed over/ })).toBeTruthy();
  });

  it('switching days clears a prior notice', async () => {
    const calls = stub(
      base({
        'GET /api/admin/day': json({
          date: '2026-12-05',
          stops: [{ ...STOP, kind: 'dropoff', status: 'confirmed' }],
        }),
        'POST /api/admin/bookings/abc/delivered': json({ id: 'abc' }),
      }),
    );
    window.history.replaceState(null, '', '/#/admin/day/2026-12-05');
    render(<App />);
    click(await find('Delivered for Ann Lee'));
    click(screen.getByRole('button', { name: 'Yes, mark delivered' }));
    expect(await screen.findByText('Ann Lee: Marked delivered.')).toBeTruthy();

    window.location.hash = '#/admin/day/2026-12-06';
    fireEvent(window, new HashChangeEvent('hashchange'));
    await waitFor(() =>
      expect(
        calls.some((c) => c.key === 'GET /api/admin/day?date=2026-12-06'),
      ).toBe(true),
    );
    expect(screen.queryByText('Ann Lee: Marked delivered.')).toBeNull();
  });

  it('lists service windows and both individual block reasons', async () => {
    const windows = [
      { id: 'wke-0800', label: '8–10 am' },
      { id: 'wke-1000', label: '10 am–12 pm' },
    ];
    openDay([], {
      'GET /api/admin/day': json({ date: '2026-12-05', stops: [], windows }),
      'GET /api/admin/blocks': json({
        blocks: windows.map((w, i) => ({
          date: '2026-12-05',
          windowId: w.id,
          windowLabel: w.label,
          reason: ['Handoff', 'Repair'][i],
        })),
      }),
    });
    expect(
      await screen.findByText('8–10 am is blocked for new bookings: Handoff'),
    ).toBeTruthy();
    expect(
      screen.getByText('10 am–12 pm is blocked for new bookings: Repair'),
    ).toBeTruthy();
    expect(
      screen.getByText(/Service windows.*8–10 am, 10 am–12 pm/),
    ).toBeTruthy();
  });

  it('shows when the day is blocked, with its reason and a link to manage blocks', async () => {
    const calls = openDay([], {
      'GET /api/admin/blocks': json({
        from: '2026-12-05',
        to: '2026-12-05',
        blocks: [
          { date: '2026-12-05', reason: 'Truck in the shop', createdAt: '' },
        ],
      }),
    });
    expect(await screen.findByText('Blocked')).toBeTruthy();
    expect(
      screen.getByText(
        'This day is blocked for new bookings: Truck in the shop',
      ),
    ).toBeTruthy();
    expect(
      screen.getByRole('link', { name: 'Manage blocks' }).getAttribute('href'),
    ).toBe('#/admin/blocks');
    expect(
      calls.some(
        (c) => c.key === 'GET /api/admin/blocks?from=2026-12-05&to=2026-12-05',
      ),
    ).toBe(true);
  });
});

describe('blocked dates', () => {
  const blocks = (list: object[]) =>
    json({ from: '2026-12-05', to: '2027-03-04', blocks: list });

  it('marks blocked days on the dashboard and links to the screen', async () => {
    const calls = stub(
      base({
        'GET /api/admin/blocks': blocks([
          { date: '2026-12-07', reason: 'Truck', createdAt: '' },
          { date: '2026-12-06', windowId: 'wke-0800', reason: 'Fuel' },
        ]),
      }),
    );
    window.history.replaceState(null, '', '/#/admin');
    render(<App />);
    const row = await screen.findByRole('link', {
      name: /Mon Dec 7.*Blocked/,
    });
    expect(within(row).getByText('Blocked')).toBeTruthy();
    const sunday = screen.getByRole('link', { name: /Sun Dec 6/ });
    expect(within(sunday).queryByText('Blocked')).toBeNull();
    expect(calls.some((c) => c.key === 'GET /api/admin/blocks')).toBe(true);
    expect(
      screen.getByRole('link', { name: 'Blocked dates' }).getAttribute('href'),
    ).toBe('#/admin/blocks');
  });

  it('notes when blocked dates could not be checked, and reads them in parallel', async () => {
    const calls = stub(base());
    window.history.replaceState(null, '', '/#/admin');
    render(<App />);
    expect(
      await screen.findByText("Couldn't check blocked dates"),
    ).toBeTruthy();
    expect(
      screen.getAllByRole('link', { name: /^(Sat|Sun) / }).length,
    ).toBeGreaterThan(0);
    expect(calls.some((c) => c.key === 'GET /api/admin/blocks')).toBe(true);
  });

  it('returns to sign-in when blocks returns 401 on the dashboard', async () => {
    stub(
      base({
        'GET /api/admin/blocks': json({ error: 'unauthorized' }, 401),
      }),
    );
    window.history.replaceState(null, '', '/#/admin');
    render(<App />);
    expect(await find('Sign in with passkey')).toBeTruthy();
  });

  it('lists blocks, dismisses Not yet, and removes one after a confirm (204)', async () => {
    let list = [
      { date: '2026-12-08', reason: 'Truck in the shop', createdAt: '' },
      { date: '2026-12-20', reason: '', createdAt: '' },
    ];
    const calls = stub(
      base({
        'GET /api/admin/blocks': () => blocks(list)({}),
        'DELETE /api/admin/blocks/2026-12-08': () =>
          new Response(null, { status: 204 }),
      }),
    );
    window.history.replaceState(null, '', '/#/admin/blocks');
    render(<App />);
    expect(await screen.findByText('Truck in the shop')).toBeTruthy();
    click(await find(/Remove block on Tuesday, Dec/));
    click('Not yet');
    expect(
      screen.queryByRole('button', { name: 'Yes, remove block' }),
    ).toBeNull();
    expect(calls.some((c) => c.key.startsWith('DELETE'))).toBe(false);

    click(await find(/Remove block on Tuesday, Dec/));
    list = [list[1]];
    click('Yes, remove block');
    await waitFor(() =>
      expect(screen.queryByText('Truck in the shop')).toBeNull(),
    );
    expect(
      calls.some((c) => c.key === 'DELETE /api/admin/blocks/2026-12-08'),
    ).toBe(true);
  });

  it('adds and removes only the chosen window when the date has multiple blocks', async () => {
    vi.useFakeTimers({ toFake: ['Date'] });
    vi.setSystemTime(new Date('2026-12-05T15:00:00Z'));
    const date = '2026-12-09';
    const win = { id: 'wkd-1700', label: '5–7 pm' };
    const block = {
      date,
      windowId: win.id,
      windowLabel: win.label,
      reason: '',
      createdAt: '',
    };
    let showWindowBlock = true;
    const calls = stub(
      base({
        'GET /api/admin/day': json({ date, windows: [win], stops: [] }),
        'GET /api/admin/blocks': () =>
          json({
            blocks: [
              { date, reason: '', createdAt: '' },
              ...(showWindowBlock ? [block] : []),
            ],
          })({}),
        'POST /api/admin/blocks': json({ block, existingStops: [] }, 201),
        'DELETE /api/admin/blocks/2026-12-09': () => {
          showWindowBlock = false;
          return new Response(null, { status: 204 });
        },
      }),
    );
    window.history.replaceState(null, '', '/#/admin/blocks');
    render(<App />);
    fireEvent.input(await screen.findByLabelText('Date'), {
      target: { value: date },
    });
    await screen.findByRole('option', { name: win.label });
    fireEvent.change(screen.getByLabelText('Time window'), {
      target: { value: win.id },
    });
    click('Add block');
    await waitFor(() =>
      expect(
        calls.find((c) => c.key === 'POST /api/admin/blocks')?.body,
      ).toEqual({ date, windowId: win.id }),
    );
    await screen.findByText(/Blocked Wednesday.*5–7 pm/);
    await waitFor(() =>
      expect(
        calls.filter((c) => c.key === 'GET /api/admin/blocks'),
      ).toHaveLength(2),
    );
    click(await find(/Remove block on .*5–7 pm/));
    click('Yes, remove block');
    await waitFor(() =>
      expect(
        calls.some(
          (c) =>
            c.key === 'DELETE /api/admin/blocks/2026-12-09?window=wkd-1700',
        ),
      ).toBe(true),
    );
    await waitFor(() =>
      expect(
        screen.queryByRole('button', { name: /Remove block on .*5–7 pm/ }),
      ).toBeNull(),
    );
    expect(await find(/Remove block on Wednesday/)).toBeTruthy();
  });

  it('adds a block and warns about existing stops with links', async () => {
    vi.useFakeTimers({ toFake: ['Date'] });
    vi.setSystemTime(new Date('2026-12-05T15:00:00Z'));
    const calls = stub(
      base({
        'GET /api/admin/blocks': blocks([]),
        'POST /api/admin/blocks': json(
          {
            block: { date: '2026-12-09', reason: 'Wedding', createdAt: '' },
            existingStops: [
              { ...STOP, kind: 'dropoff', status: 'confirmed' },
              {
                ...STOP,
                bookingId: 'q',
                kind: 'pickup',
                status: 'confirmed',
                customerName: 'Bo Chen',
              },
            ],
          },
          201,
        ),
      }),
    );
    window.history.replaceState(null, '', '/#/admin/blocks');
    render(<App />);
    expect(await screen.findByText('No blocked dates.')).toBeTruthy();
    const input = screen.getByLabelText('Date') as HTMLInputElement;
    expect(input.min).toBe('2026-12-05');
    fireEvent.input(input, { target: { value: '2026-12-09' } });
    fireEvent.input(screen.getByLabelText(/Reason/), {
      target: { value: 'Wedding' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Add block' }));
    const warn = await screen.findByText(
      "You have 2 stops that day. They're still booked. Cancel them from the booking if needed.",
    );
    expect(warn).toBeTruthy();
    expect(
      screen.getByRole('link', { name: /Bo Chen/ }).getAttribute('href'),
    ).toBe('#/admin/booking/q');
    expect(calls.find((c) => c.key === 'POST /api/admin/blocks')?.body).toEqual(
      {
        date: '2026-12-09',
        reason: 'Wedding',
      },
    );
  });

  it('handles 0 stops cleanly and uses singular copy for 1 stop', async () => {
    stub(
      base({
        'GET /api/admin/blocks': blocks([]),
        'POST /api/admin/blocks': json(
          {
            block: { date: '2099-01-02', reason: '', createdAt: '' },
            existingStops: [],
          },
          201,
        ),
      }),
    );
    window.history.replaceState(null, '', '/#/admin/blocks');
    render(<App />);
    await screen.findByText('No blocked dates.');
    fireEvent.input(screen.getByLabelText('Date'), {
      target: { value: '2099-01-02' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Add block' }));
    expect(await screen.findByText(/^Blocked /)).toBeTruthy();
    expect(screen.queryByRole('alert')).toBeNull();
    cleanup();

    stub(
      base({
        'GET /api/admin/blocks': blocks([]),
        'POST /api/admin/blocks': json(
          {
            block: { date: '2099-01-03', reason: '', createdAt: '' },
            existingStops: [{ ...STOP, kind: 'dropoff', status: 'confirmed' }],
          },
          201,
        ),
      }),
    );
    window.history.replaceState(null, '', '/#/admin/blocks');
    render(<App />);
    await screen.findByText('No blocked dates.');
    fireEvent.input(screen.getByLabelText('Date'), {
      target: { value: '2099-01-03' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Add block' }));
    expect(
      await screen.findByText(
        "You have 1 stop that day. It's still booked. Cancel it from the booking if needed.",
      ),
    ).toBeTruthy();
  });

  it('does not warn about bookings already collected when blocking a day', async () => {
    stub(
      base({
        'GET /api/admin/blocks': blocks([]),
        'POST /api/admin/blocks': json(
          {
            block: { date: '2099-01-04', reason: '', createdAt: '' },
            existingStops: [{ ...STOP, kind: 'dropoff', status: 'collected' }],
          },
          201,
        ),
      }),
    );
    window.history.replaceState(null, '', '/#/admin/blocks');
    render(<App />);
    await screen.findByText('No blocked dates.');
    fireEvent.input(screen.getByLabelText('Date'), {
      target: { value: '2099-01-04' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Add block' }));
    expect(await screen.findByText(/^Blocked /)).toBeTruthy();
    expect(screen.queryByRole('alert')).toBeNull();
    cleanup();

    stub(
      base({
        'GET /api/admin/blocks': blocks([]),
        'POST /api/admin/blocks': json(
          {
            block: { date: '2099-01-05', reason: '', createdAt: '' },
            existingStops: [
              {
                ...STOP,
                bookingId: 'done',
                kind: 'dropoff',
                status: 'collected',
                customerName: 'Done Customer',
              },
              {
                ...STOP,
                bookingId: 'active',
                kind: 'pickup',
                status: 'confirmed',
                customerName: 'Active Customer',
              },
            ],
          },
          201,
        ),
      }),
    );
    window.history.replaceState(null, '', '/#/admin/blocks');
    render(<App />);
    await screen.findByText('No blocked dates.');
    fireEvent.input(screen.getByLabelText('Date'), {
      target: { value: '2099-01-05' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Add block' }));
    expect(
      await screen.findByText(
        "You have 1 stop that day. It's still booked. Cancel it from the booking if needed.",
      ),
    ).toBeTruthy();
    expect(screen.getByRole('link', { name: /Active Customer/ })).toBeTruthy();
    expect(screen.queryByText(/Done Customer/)).toBeNull();
  });

  it.each([
    [400, 'invalid_date', 'Pick today or a later date.'],
    [400, 'invalid_reason', 'That reason is too long.'],
    [
      503,
      'blocks_unavailable',
      "Blocked dates aren't available right now. Try again.",
    ],
    [500, 'oops', "Couldn't reach the server. Try again."],
  ])('add block error %i %s', async (status, code, text) => {
    stub(
      base({
        'GET /api/admin/blocks': blocks([]),
        'POST /api/admin/blocks': json({ error: code }, status),
      }),
    );
    window.history.replaceState(null, '', '/#/admin/blocks');
    render(<App />);
    await screen.findByText('No blocked dates.');
    fireEvent.input(screen.getByLabelText('Date'), {
      target: { value: '2099-01-02' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Add block' }));
    expect((await screen.findByRole('alert')).textContent).toBe(text);
  });

  it('handles DELETE block 503 and 401 errors', async () => {
    let deleteStatus = 503;
    stub(
      base({
        'GET /api/admin/blocks': blocks([
          { date: '2026-12-08', reason: 'Truck', createdAt: '' },
        ]),
        'DELETE /api/admin/blocks/2026-12-08': () =>
          json(
            {
              error:
                deleteStatus === 401 ? 'unauthorized' : 'blocks_unavailable',
            },
            deleteStatus,
          )({}),
      }),
    );
    window.history.replaceState(null, '', '/#/admin/blocks');
    render(<App />);
    click(await find(/Remove block on Tuesday, Dec/));
    click('Yes, remove block');
    expect((await screen.findByRole('alert')).textContent).toBe(
      "Blocked dates aren't available right now. Try again.",
    );

    deleteStatus = 401;
    click('Yes, remove block');
    expect(await find('Sign in with passkey')).toBeTruthy();
  });

  it('says so when the stops could not be loaded', async () => {
    stub(
      base({
        'GET /api/admin/blocks': blocks([]),
        'POST /api/admin/blocks': json(
          {
            block: { date: '2099-01-02', reason: '', createdAt: '' },
            existingStops: null,
            stopsUnavailable: true,
          },
          201,
        ),
      }),
    );
    window.history.replaceState(null, '', '/#/admin/blocks');
    render(<App />);
    await screen.findByText('No blocked dates.');
    fireEvent.input(screen.getByLabelText('Date'), {
      target: { value: '2099-01-02' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Add block' }));
    expect(
      await screen.findByText(
        /Couldn't load that day's stops; check the day view\./,
      ),
    ).toBeTruthy();
  });

  it('a 401 on add returns to sign-in, and a past date is refused locally', async () => {
    stub(
      base({
        'GET /api/admin/blocks': blocks([]),
        'POST /api/admin/blocks': json({ error: 'unauthorized' }, 401),
      }),
    );
    window.history.replaceState(null, '', '/#/admin/blocks');
    render(<App />);
    await screen.findByText('No blocked dates.');
    fireEvent.input(screen.getByLabelText('Date'), {
      target: { value: '2020-01-01' },
    });
    fireEvent.submit(screen.getByRole('form', { name: 'Add a block' }));
    expect((await screen.findByRole('alert')).textContent).toBe(
      'Pick today or a later date.',
    );
    fireEvent.input(screen.getByLabelText('Date'), {
      target: { value: '2099-01-02' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Add block' }));
    expect(await find('Sign in with passkey')).toBeTruthy();
  });
});

describe('customer manage link', () => {
  const TOKEN = 'tok_abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG';
  const link = { ...BOOKING, managePath: `/?manage=${TOKEN}` };
  const url = () => `${window.location.origin}/?manage=${TOKEN}`;
  const smsOf = () =>
    screen
      .getByRole('link', { name: 'Text it to the customer' })
      .getAttribute('href');

  it('shows the link with Copy and a text-it link', async () => {
    const writeText = vi.fn(() => Promise.resolve());
    Object.defineProperty(navigator, 'clipboard', {
      value: { writeText },
      configurable: true,
    });
    openBooking(link);
    await screen.findByRole('heading', { name: 'Customer manage link' });
    expect(screen.getByText(url())).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Copy link' }));
    await waitFor(() => expect(writeText).toHaveBeenCalledWith(url()));
    expect(smsOf()).toBe(
      `sms:5135550101?&body=${encodeURIComponent(`Here's your Daywagon booking link: ${url()}`)}`,
    );
  });

  it.each([
    ['+1 (513) 555-0101', '+15135550101'],
    ['513-555-0101', '5135550101'],
  ])('cleans the phone %s for the sms link', async (phone, digits) => {
    openBooking({ ...link, contact: { ...BOOKING.contact, phone } });
    await screen.findByRole('heading', { name: 'Customer manage link' });
    expect(smsOf()?.startsWith(`sms:${digits}?&body=`)).toBe(true);
  });

  it('shows no link card without a managePath', async () => {
    openBooking(BOOKING);
    await screen.findByRole('heading', { name: 'Rental dates' });
    expect(
      screen.queryByRole('heading', { name: 'Customer manage link' }),
    ).toBeNull();
    expect(
      screen.queryByRole('link', { name: 'Text it to the customer' }),
    ).toBeNull();
  });

  it('labels customer actions in the history', () => {
    const from = {
      dropoffDate: '2026-12-12',
      dropoffWindow: 'sat-am',
      pickupDate: '2026-12-19',
      pickupWindow: 'sat-pm',
    };
    const to = { ...from, dropoffDate: '2026-12-05', pickupDate: '2026-12-12' };
    expect(
      historyText({
        action: 'rescheduled_by_customer',
        at: '2026-11-30T10:00:00Z',
        details: { from, to },
      }),
    ).toBe(
      'Customer changed dates · Sat Dec 12 to Sat Dec 19 → Sat Dec 5 to Sat Dec 12',
    );
    expect(
      historyText({
        action: 'cancelled_by_customer',
        at: 'x',
        details: { refundCents: 2500 },
      }),
    ).toBe('Customer cancelled · $25 refund requested');
    expect(
      historyText({
        action: 'cancelled_by_customer',
        at: 'x',
        details: { refundCents: 0 },
      }),
    ).toBe('Customer cancelled · deposit kept');
    expect(
      historyText({
        action: 'cancelled_by_customer',
        at: 'x',
        details: { refundCents: 0, reason: 'no_deposit_paid' },
      }),
    ).toBe('Customer cancelled · no deposit paid');
  });

  it('renders human text instead of raw codes for customer cancel reasons and updates settled manage link copy', async () => {
    openBooking({
      ...link,
      status: 'cancelled',
      history: [
        {
          at: '2026-12-02T15:00:00Z',
          action: 'cancelled_by_customer',
          details: { refundCents: 2500, reason: 'full_refund' },
        },
        {
          at: '2026-12-02T16:00:00Z',
          action: 'cancelled_by_customer',
          details: { refundCents: 0, reason: 'late_cancel' },
        },
      ],
    });
    expect(
      await screen.findByText('Full refund under cancellation policy'),
    ).toBeTruthy();
    expect(screen.getByText('Inside cancellation cutoff')).toBeTruthy();
    expect(screen.queryByText(/full_refund|late_cancel/)).toBeNull();
    expect(
      screen.getByText(/can no longer be changed or cancelled/),
    ).toBeTruthy();
  });
});

const PARTY_STOP = {
  ...STOP,
  product: 'party',
  packs: { bigTotes: 0, smallTotes: 0, dollies: 0 },
  items: { chairs: 24, tables6: 4, coolers: 1 },
};

describe('party rentals in the admin', () => {
  it('the day card names the items, not totes', async () => {
    openDay([{ ...PARTY_STOP, kind: 'dropoff', status: 'confirmed' }]);
    expect(
      await screen.findByText('24 chairs, 4 6 ft tables, 1 cooler'),
    ).toBeTruthy();
    expect(screen.getByText('Party')).toBeTruthy();
    expect(screen.queryByText(/tote/)).toBeNull();
  });

  it('Delivered asks for the count left at the door and sends it', async () => {
    const calls = openDay(
      [
        {
          ...PARTY_STOP,
          kind: 'dropoff',
          status: 'confirmed',
          items: { ...PARTY_STOP.items, fourInARow: 1 },
        },
      ],
      {
        'POST /api/admin/bookings/abc/delivered': json({
          id: 'abc',
          shortDelivery: true,
        }),
      },
    );
    click(await find('Delivered for Ann Lee'));
    expect(screen.getByText('How many did you leave?')).toBeTruthy();
    click('Fewer chairs left');
    expect(
      screen.getByText('Chairs: 23 left of 24 ordered, 1 short'),
    ).toBeTruthy();
    click('Yes, mark delivered');
    expect(
      await screen.findByText(
        'Ann Lee: Marked delivered. Fewer items than ordered were left: see the booking.',
      ),
    ).toBeTruthy();
    expect(post(calls, 'delivered')?.body).toEqual({
      revision: 12,
      items: {
        chairs: 23,
        tables6: 4,
        coolers: 1,
        fourInARow: 1,
        stackingBlocks: 0,
      },
    });
  });

  it('Collected counts the party items back and flags a shortfall', async () => {
    const calls = openDay(
      [{ ...PARTY_STOP, kind: 'pickup', status: 'delivered' }],
      {
        'POST /api/admin/bookings/abc/collected': json({
          id: 'abc',
          missingItems: true,
        }),
      },
    );
    click(await find('Collected for Ann Lee'));
    click('Fewer 6 ft tables back');
    expect(screen.getByText('6 ft tables: 3 back of 4, 1 short')).toBeTruthy();
    click('Yes, mark collected');
    expect(
      await screen.findByText(
        'Ann Lee: Marked collected. Something is short: see the booking.',
      ),
    ).toBeTruthy();
    expect(post(calls, 'collected')?.body).toEqual({
      chairs: 24,
      tables6: 3,
      coolers: 1,
      fourInARow: 0,
      stackingBlocks: 0,
    });
  });

  it('Collected prefills actual countsOut after a short delivery instead of ordered items', async () => {
    const calls = openDay(
      [
        {
          ...PARTY_STOP,
          kind: 'pickup',
          status: 'delivered',
          countsOut: { chairs: 20, tables6: 4, coolers: 1 },
          shortDelivery: true,
        },
      ],
      {
        'POST /api/admin/bookings/abc/collected': json({
          id: 'abc',
          missingItems: false,
        }),
      },
    );
    expect(await screen.findByText('Short delivery')).toBeTruthy();
    click(await find('Collected for Ann Lee'));
    click('Yes, mark collected');
    await screen.findByText('Ann Lee: Marked collected.');
    expect(post(calls, 'collected')?.body).toEqual({
      chairs: 20,
      tables6: 4,
      coolers: 1,
      fourInARow: 0,
      stackingBlocks: 0,
    });
  });

  it('the booking detail lists the items and the counts went out and came back', async () => {
    openBooking({
      ...BOOKING,
      status: 'collected',
      product: 'party',
      packs: { bigTotes: 0, smallTotes: 0, dollies: 0 },
      items: { chairs: 24, tables6: 4, coolers: 1 },
      countsOut: { chairs: 22, tables6: 4, coolers: 1 },
      countsReturned: { chairs: 20, tables6: 4, coolers: 1 },
      missingItems: true,
      history: [
        {
          action: 'delivered',
          at: '2026-12-05T10:00:00Z',
          details: { counts: { chairs: 22, tables6: 4, coolers: 1 } },
        },
      ],
    });
    expect(await screen.findByText('Items')).toBeTruthy();
    expect(
      screen.getAllByText('24 chairs, 4 6 ft tables, 1 cooler').length,
    ).toBeGreaterThan(0);
    expect(screen.getByText('22 chairs, 4 6 ft tables, 1 cooler')).toBeTruthy();
    expect(screen.getByText('20 chairs, 4 6 ft tables, 1 cooler')).toBeTruthy();
    expect(screen.getByText(/Chairs: 20 back of 22, 2 short/)).toBeTruthy();
    expect(
      screen.getByText(/22 chairs, 4 6 ft tables, 1 cooler left/),
    ).toBeTruthy();
    expect(screen.queryByText('Packs')).toBeNull();
  });

  it('the Mark delivered button on a party booking opens the count form', async () => {
    const { calls } = openBooking(
      {
        ...BOOKING,
        product: 'party',
        items: { chairs: 8, tables6: 1, coolers: 0 },
      },
      { 'POST /api/admin/bookings/abc/delivered': json({ id: 'abc' }) },
    );
    click(await find('Mark delivered'));
    click('Yes, mark delivered');
    await waitFor(() => expect(post(calls, 'delivered')).toBeTruthy());
    expect(post(calls, 'delivered')?.body).toEqual({
      revision: 12,
      items: {
        chairs: 8,
        tables6: 1,
        coolers: 0,
        fourInARow: 0,
        stackingBlocks: 0,
      },
    });
  });

  it('lets the owner mark a short party delivery balance settled', async () => {
    const { calls } = openBooking(
      {
        ...BOOKING,
        status: 'delivered',
        product: 'party',
        items: { chairs: 24, tables6: 4, coolers: 0 },
        countsOut: { chairs: 20, tables6: 4, coolers: 0 },
        shortDelivery: true,
        balance: {
          ...BOOKING.balance,
          cents: 8300,
          status: 'due',
          canCharge: false,
          canSettle: true,
        },
      },
      {
        'POST /api/admin/bookings/abc/settle-balance': json({
          id: 'abc',
          balance: 'none',
        }),
      },
    );
    click(await find('Add an extra charge'));
    expect(
      screen.queryByRole('option', { name: 'Adjusted balance' }),
    ).toBeNull();
    click('Not yet');

    click(await find('Mark balance settled'));
    click('Yes, mark settled');
    await screen.findByText('Original balance marked settled.');
    expect(post(calls, 'settle-balance')).toBeTruthy();
  });

  it('shows a paid deposit and the outstanding rental amount together', async () => {
    openBooking(BOOKING);
    for (const [label, amount] of [
      ['Rental total', '$115.00'],
      ['Paid toward rental', '$25.00 (deposit)'],
      ['Remaining rental balance', '$90.00'],
    ]) {
      expect(
        (await screen.findByText(label)).nextElementSibling?.textContent,
      ).toBe(amount);
    }
  });

  it('shows zero remaining rental balance after payment', async () => {
    openBooking({
      ...BOOKING,
      balance: { ...BOOKING.balance, status: 'paid' },
    });
    const label = await screen.findByText('Remaining rental balance');
    expect(label.nextElementSibling?.textContent).toBe('$0.00');
    expect(screen.queryByText('Due later')).toBeNull();
  });

  it('offers Adjusted balance once a short delivery balance is settled', async () => {
    openBooking({
      ...BOOKING,
      status: 'delivered',
      product: 'party',
      items: { chairs: 24, tables6: 4, coolers: 0 },
      countsOut: { chairs: 20, tables6: 4, coolers: 0 },
      shortDelivery: true,
      balance: {
        ...BOOKING.balance,
        cents: 0,
        status: 'none',
        canCharge: false,
        canSettle: false,
      },
    });
    expect(
      (await screen.findByText('Remaining rental balance')).nextElementSibling
        ?.textContent,
    ).toBe('$0.00');
    click(await find('Add an extra charge'));
    expect(
      screen.getByRole('option', { name: 'Adjusted balance' }),
    ).toBeTruthy();
  });
});
