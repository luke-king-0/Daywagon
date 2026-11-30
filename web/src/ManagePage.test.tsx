import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/preact';
import { App } from './App';
import {
  resetTracking,
  track,
  type AvailabilityDay,
  type Booking,
  type ManageBooking,
} from './api';
import { historyText } from './AdminViews';
import { resetSource } from './source';

vi.mock('./map', () => ({
  createMap: () => ({ setTrips() {}, fitToContent() {}, destroy() {} }),
}));

const TOKEN = 'tok_abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG';

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status });

const view = (over: Partial<ManageBooking> = {}): ManageBooking => ({
  firstName: 'Dana',
  status: 'confirmed',
  plan: '1w',
  dropoffDate: '2026-12-12',
  dropoffWindow: 'sat-am',
  dropoffWindowLabel: 'Sat 8–11 AM',
  pickupDate: '2026-12-19',
  pickupWindow: 'sat-pm',
  pickupWindowLabel: 'Sat 1–4 PM',
  packs: { bigTotes: 25, smallTotes: 5, dollies: 1 },
  addOns: { bigTotes: 1, smallTotes: 0, dollies: 0 },
  heldDays: [
    '2026-12-12',
    '2026-12-13',
    '2026-12-14',
    '2026-12-15',
    '2026-12-16',
    '2026-12-17',
    '2026-12-18',
    '2026-12-19',
    '2026-12-20',
  ],
  dropoffLabel: '10 Drop St, Batavia',
  pickupLabel: '20 Pick Rd, Mt Orab',
  selfPickup: false,
  selfReturn: false,
  depositCents: 2500,
  depositPaid: true,
  dueLaterCents: 13200,
  reschedulesUsed: 0,
  reschedulesLeft: 2,
  canReschedule: true,
  canCancel: true,
  cancelRefundCents: 2500,
  cancelPolicyText:
    'Cancel 72+ hours before drop-off for a full $25 refund. Inside 72 hours the deposit is kept.',
  ...over,
});

// 2026-12-03 (Thu) through 2026-12-27. Saturdays have two windows, Sundays one. The booking's own days are booked.
function days(): AvailabilityDay[] {
  return Array.from({ length: 25 }, (_, i) => {
    const date = `2026-12-${String(3 + i).padStart(2, '0')}`;
    const dow = new Date(`${date}T12:00:00Z`).getUTCDay();
    const windows =
      dow === 6
        ? [
            { id: 'sat-am', label: 'Sat 8–11 AM' },
            { id: 'sat-pm', label: 'Sat 1–4 PM' },
          ]
        : dow === 0
          ? [{ id: 'sun-pm', label: 'Sun 1–4 PM' }]
          : [];
    const own = date >= '2026-12-12' && date <= '2026-12-19';
    const ok = windows.length > 0 && !own;
    return {
      date,
      windows,
      available: ok,
      fits: !own,
      pickupFits: !own,
    };
  });
}

type Call = { method: string; url: string; body?: Record<string, unknown> };
type Handler = (call: Call) => Response;

function stub(routes: Record<string, Handler | Response>) {
  const calls: Call[] = [];
  const events: string[] = [];
  vi.stubGlobal('fetch', (url: string, init?: RequestInit) => {
    if (url === '/api/events') {
      events.push(String(init?.body));
      return Promise.resolve(new Response(null, { status: 204 }));
    }
    const call: Call = {
      method: init?.method ?? 'GET',
      url,
      body: init?.body ? JSON.parse(String(init.body)) : undefined,
    };
    calls.push(call);
    const path = url.split('?')[0];
    const r = routes[`${call.method} ${path}`];
    if (!r) return Promise.resolve(json({ error: 'not_found' }, 404));
    return Promise.resolve(typeof r === 'function' ? r(call) : r.clone());
  });
  return { calls, events };
}

const MANAGE = `/api/manage/${TOKEN}`;

function open(extra = '') {
  window.history.replaceState(null, '', `/?manage=${TOKEN}${extra}`);
  return render(<App />);
}

afterEach(() => {
  cleanup();
  resetTracking();
  resetSource();
  vi.unstubAllGlobals();
  window.history.replaceState(null, '', '/');
});

const click = (name: string | RegExp, role = 'button') =>
  fireEvent.click(screen.getByRole(role, { name }));

async function pickNewDates() {
  click('Change dates');
  await screen.findByRole('heading', { name: 'Change dates' });
  const chip = await screen.findByRole('button', {
    name: 'Saturday, December 5',
  });
  fireEvent.click(chip);
  fireEvent.click(
    screen.getByRole('button', { name: 'Drop-off Sat Dec 5, 8–11 AM' }),
  );
  fireEvent.click(
    await screen.findByRole('button', { name: 'Saturday, December 12' }),
  );
  fireEvent.click(
    screen.getByRole('button', { name: 'Pickup Sat Dec 12, 1–4 PM' }),
  );
}

describe('manage page', () => {
  it('shows the trip, money and status, and nothing private', async () => {
    stub({ [`GET ${MANAGE}`]: json(view()) });
    const { container } = open();
    expect(await screen.findByText('Hi Dana')).toBeTruthy();
    expect(screen.getByRole('heading', { name: 'Your booking' })).toBeTruthy();
    expect(screen.getByText('Confirmed')).toBeTruthy();
    expect(screen.getByText('Sat Dec 12, 8–11 AM')).toBeTruthy();
    expect(screen.getByText('Sat Dec 19, 1–4 PM')).toBeTruthy();
    expect(
      screen.getByText('25 big totes, 5 small totes, 1 dolly'),
    ).toBeTruthy();
    expect(screen.getByText('10 Drop St, Batavia')).toBeTruthy();
    expect(screen.getByText('20 Pick Rd, Mt Orab')).toBeTruthy();
    expect(screen.getByText('Deposit paid')).toBeTruthy();
    expect(screen.getByText('$25')).toBeTruthy();
    expect(screen.getByText('Balance due on drop-off day')).toBeTruthy();
    expect(screen.getByText('$132.00')).toBeTruthy();
    const text = container.textContent ?? '';
    expect(text).not.toMatch(/@|\d{3}-\d{4}|lat|lng|39\.0/);
    // the footer carries Terms and Privacy
    expect(screen.getByRole('link', { name: 'Terms' })).toBeTruthy();
    expect(screen.getByRole('link', { name: 'Privacy' })).toBeTruthy();
  });

  it('keeps the token in the URL', async () => {
    stub({ [`GET ${MANAGE}`]: json(view()) });
    open();
    await screen.findByText('Hi Dana');
    expect(window.location.search).toBe(`?manage=${TOKEN}`);
  });

  it('shows a self-pickup trip with the handoff', async () => {
    stub({
      [`GET ${MANAGE}`]: json(
        view({
          selfPickup: true,
          dropoffLabel: undefined,
          handoff: {
            label: 'Amelia hub',
            address: '1 Hub Way, Amelia',
            instructions: 'Ring the bell',
          },
        }),
      ),
    });
    open();
    await screen.findByText('Hi Dana');
    expect(screen.getByText('Pick-up appointment')).toBeTruthy();
    expect(screen.getByText('Pick-up appointment at')).toBeTruthy();
    expect(screen.getAllByText('Amelia hub').length).toBeGreaterThan(0);
    expect(screen.getByText('1 Hub Way, Amelia')).toBeTruthy();
    expect(screen.getByText('Ring the bell')).toBeTruthy();
    expect(screen.getByText('Balance due on pick-up day')).toBeTruthy();
  });

  it('says what the reschedule allowance is', async () => {
    stub({ [`GET ${MANAGE}`]: json(view({ reschedulesLeft: 1 })) });
    open();
    await screen.findByText('Hi Dana');
    expect(
      screen.getByText(
        /Free\. You can change dates 1 more time, up to 72 hours before drop-off\./,
      ),
    ).toBeTruthy();
  });

  it('shows 404 and 429 as plain errors', async () => {
    stub({ [`GET ${MANAGE}`]: json({ error: 'not_found' }, 404) });
    open();
    expect(
      await screen.findByText(
        "This link isn't valid or has expired. Text us and we'll help.",
      ),
    ).toBeTruthy();
    cleanup();
    stub({ [`GET ${MANAGE}`]: json({ error: 'too_many_attempts' }, 429) });
    open();
    expect(
      await screen.findByText('Too many tries. Wait a few minutes.'),
    ).toBeTruthy();
  });

  it.each([
    [
      { canReschedule: false, reschedulesLeft: 0 },
      /You've used all your free date changes/,
    ],
    [
      { canReschedule: false, reschedulesLeft: 2, canCancel: true },
      /less than 72 hours before your drop-off/,
    ],
    [
      { canReschedule: false, status: 'pending_review' as const },
      /still reviewing your trip/,
    ],
    [
      { canReschedule: false, status: 'delivered' as const, canCancel: false },
      /already under way/,
    ],
  ])('explains why dates cannot change (%#)', async (over, re) => {
    stub({ [`GET ${MANAGE}`]: json(view(over)) });
    open();
    await screen.findByText('Hi Dana');
    expect(screen.getByText(re)).toBeTruthy();
    expect(screen.queryByRole('button', { name: 'Change dates' })).toBeNull();
  });

  it('hides both buttons for a cancelled booking', async () => {
    stub({
      [`GET ${MANAGE}`]: json(
        view({ status: 'cancelled', canReschedule: false, canCancel: false }),
      ),
    });
    open();
    await screen.findByText('Hi Dana');
    expect(screen.getByText('Cancelled')).toBeTruthy();
    expect(screen.queryByRole('button', { name: 'Cancel booking' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Change dates' })).toBeNull();
  });
});

describe('reschedule', () => {
  const routes = (post: Handler, get = json(view())) => ({
    [`GET ${MANAGE}`]: get,
    'GET /api/availability': () => json({ days: days() }),
    [`POST ${MANAGE}/reschedule`]: post,
  });

  it('asks availability with the booking packs, lets own days be picked, and moves', async () => {
    let moved = false;
    const s = stub({
      [`GET ${MANAGE}`]: () =>
        json(
          moved
            ? view({
                dropoffDate: '2026-12-05',
                dropoffWindow: 'sat-am',
                dropoffWindowLabel: 'Sat 8–11 AM',
                pickupDate: '2026-12-12',
                pickupWindow: 'sat-pm',
                pickupWindowLabel: 'Sat 1–4 PM',
                reschedulesLeft: 1,
              })
            : view(),
        ),
      'GET /api/availability': () => json({ days: days() }),
      [`POST ${MANAGE}/reschedule`]: () => {
        moved = true;
        return json(view());
      },
    });
    open();
    await screen.findByText('Hi Dana');
    click('Change dates');
    const own = await screen.findByRole('button', {
      name: 'Saturday, December 12',
    });
    expect((own as HTMLButtonElement).disabled).toBe(false);
    const av = s.calls.find((c) => c.url.startsWith('/api/availability'))!;
    const q = new URLSearchParams(av.url.split('?')[1]);
    // the booking's add-on packs, sent as they are (not worked out from the kit items)
    expect(q.get('bigTotes')).toBe('1');
    expect(q.get('smallTotes')).toBe('0');
    expect(q.get('dollies')).toBe('0');
    expect(q.get('selfPickup')).toBeNull();
    // a day the booking does not hold, and that is booked, stays disabled
    const move = screen.getByRole('button', { name: 'Move my booking' });
    expect((move as HTMLButtonElement).disabled).toBe(true);
    cleanup();

    open();
    await screen.findByText('Hi Dana');
    await pickNewDates();
    fireEvent.click(screen.getByRole('button', { name: 'Move my booking' }));
    await waitFor(() =>
      expect(
        screen.getByText('Done. Your booking has moved to the new dates.'),
      ).toBeTruthy(),
    );
    const post = s.calls.find((c) => c.method === 'POST')!;
    expect(post.body).toEqual({
      dropoffDate: '2026-12-05',
      dropoffWindow: 'sat-am',
      pickupDate: '2026-12-12',
      pickupWindow: 'sat-pm',
    });
    // refreshed from GET after the move
    await screen.findByText('Sat Dec 5, 8–11 AM');
    expect(screen.getByText(/You can change dates 1 more time,/)).toBeTruthy();
  });

  it.each([
    ['sold_out', 'Those dates just got taken. Pick others.'],
    ['date_blocked', "We're not available that day. Pick another."],
  ])('shows %s and stays on the picker', async (code, msg) => {
    stub(routes(() => json({ error: code }, 409)));
    open();
    await screen.findByText('Hi Dana');
    await pickNewDates();
    fireEvent.click(screen.getByRole('button', { name: 'Move my booking' }));
    expect((await screen.findByRole('alert')).textContent).toBe(msg);
    expect(screen.getByRole('heading', { name: 'Change dates' })).toBeTruthy();
  });

  it.each([
    ['too_late', /less than 72 hours before your drop-off/],
    ['too_many_changes', /used all your free date changes/],
  ])('shows %s and leaves the picker', async (code, re) => {
    stub(routes(() => json({ error: code }, 409)));
    open();
    await screen.findByText('Hi Dana');
    await pickNewDates();
    fireEvent.click(screen.getByRole('button', { name: 'Move my booking' }));
    const alert = await screen.findByRole('alert');
    expect(alert.textContent).toMatch(re);
    expect(screen.queryByRole('heading', { name: 'Change dates' })).toBeNull();
  });

  it('shows 429 for a reschedule', async () => {
    stub(routes(() => json({ error: 'too_many_attempts' }, 429)));
    open();
    await screen.findByText('Hi Dana');
    await pickNewDates();
    fireEvent.click(screen.getByRole('button', { name: 'Move my booking' }));
    expect(
      await screen.findByText('Too many tries. Wait a few minutes.'),
    ).toBeTruthy();
  });

  it('uses the handoff availability for self-pickup', async () => {
    const s = stub({
      [`GET ${MANAGE}`]: json(
        view({
          selfPickup: true,
          handoff: { label: 'Amelia hub', address: 'x', instructions: '' },
        }),
      ),
      'GET /api/availability': () => json({ days: days() }),
    });
    open();
    await screen.findByText('Hi Dana');
    click('Change dates');
    await screen.findByRole('button', { name: 'Saturday, December 5' });
    expect(s.calls.some((c) => c.url.includes('selfPickup=true'))).toBe(true);
    expect(screen.getByText('Pick-up appointment at Amelia hub')).toBeTruthy();
  });
});

describe('held days and add-ons', () => {
  it('sends the booking add-ons and opens every held day to the booking', async () => {
    const s = stub({
      [`GET ${MANAGE}`]: json(
        view({
          addOns: { bigTotes: 2, smallTotes: 3, dollies: 1 },
          heldDays: ['2026-12-26'],
        }),
      ),
      'GET /api/availability': () =>
        json({
          days: days().map((d) =>
            d.date === '2026-12-26'
              ? { ...d, available: false, fits: false, pickupFits: false }
              : d,
          ),
        }),
    });
    open();
    await screen.findByText('Hi Dana');
    click('Change dates');
    const held = await screen.findByRole('button', {
      name: 'Saturday, December 26',
    });
    expect((held as HTMLButtonElement).disabled).toBe(false);
    const av = s.calls.find((c) => c.url.startsWith('/api/availability'))!;
    const q = new URLSearchParams(av.url.split('?')[1]);
    expect([q.get('bigTotes'), q.get('smallTotes'), q.get('dollies')]).toEqual([
      '2',
      '3',
      '1',
    ]);
  });
});

describe('cancel', () => {
  const cancelled = view({
    status: 'cancelled',
    canCancel: false,
    canReschedule: false,
  });

  it('previews a full refund at 72 hours or more, then cancels and refreshes', async () => {
    let done = false;
    const s = stub({
      [`GET ${MANAGE}`]: () => json(done ? cancelled : view()),
      [`POST ${MANAGE}/cancel`]: () => {
        done = true;
        return json({
          status: 'cancelled',
          refundCents: 2500,
          message:
            'Your $25 deposit is being refunded to your card (5–10 business days).',
        });
      },
    });
    open();
    await screen.findByText('Hi Dana');
    click('Cancel booking');
    expect(
      await screen.findByText(
        /Your \$25 deposit is refunded in full if you cancel now\. Refunds go back to your original card within 5–10 business days\./,
      ),
    ).toBeTruthy();
    click('Yes, cancel my booking');
    await screen.findByText(
      'Your $25 deposit is being refunded to your card (5–10 business days).',
    );
    const post = s.calls.find((c) => c.method === 'POST')!;
    expect(post.body).toEqual({ confirm: true });
    await screen.findByText('Cancelled');
    expect(screen.queryByRole('button', { name: 'Cancel booking' })).toBeNull();
  });

  it('previews the kept deposit inside 72 hours, with contact wording', async () => {
    stub({
      [`GET ${MANAGE}`]: json(
        view({ cancelRefundCents: 0, canReschedule: false }),
      ),
    });
    open();
    await screen.findByText('Hi Dana');
    click('Cancel booking');
    await screen.findByText(/less than 72 hours away/);
    expect(
      screen.getByText(/so the \$25 deposit is non-refundable/),
    ).toBeTruthy();
    expect(
      screen.getByText(/Contact us if something unexpected has happened\./),
    ).toBeTruthy();
    expect(
      screen.queryByRole('button', { name: 'Change dates instead' }),
    ).toBeNull();
  });

  it('previews nothing charged for a review booking', async () => {
    stub({
      [`GET ${MANAGE}`]: json(
        view({
          status: 'pending_review',
          depositPaid: false,
          cancelRefundCents: 0,
          canReschedule: false,
        }),
      ),
    });
    open();
    await screen.findByText('Hi Dana');
    click('Cancel booking');
    expect(await screen.findByText('Nothing has been charged.')).toBeTruthy();
  });

  it('keeps the booking when the customer backs out, and shows a payments error', async () => {
    stub({
      [`GET ${MANAGE}`]: json(view()),
      [`POST ${MANAGE}/cancel`]: json({ error: 'payments_unavailable' }, 503),
    });
    open();
    await screen.findByText('Hi Dana');
    click('Cancel booking');
    click('Keep my booking');
    expect(screen.getByRole('button', { name: 'Cancel booking' })).toBeTruthy();
    click('Cancel booking');
    click('Yes, cancel my booking');
    expect(
      await screen.findByText("We can't process that right now. Text us."),
    ).toBeTruthy();
    expect(
      screen.getByRole('button', { name: 'Yes, cancel my booking' }),
    ).toBeTruthy();
  });
});

describe('return page manage card', () => {
  const booking = (over: Partial<Booking> = {}): Booking => ({
    status: 'confirmed',
    dropoffDate: '2026-12-05',
    dropoffWindow: 'sat-am',
    dropoffWindowLabel: 'Sat 8–11 AM',
    pickupDate: '2026-12-12',
    pickupWindow: 'sun-pm',
    pickupWindowLabel: 'Sun 1–4 PM',
    depositCents: 2500,
    ...over,
  });

  it('shows the absolute link with Copy and Open', async () => {
    const writeText = vi.fn(() => Promise.resolve());
    Object.defineProperty(navigator, 'clipboard', {
      value: { writeText },
      configurable: true,
    });
    stub({
      '/api/bookings/b1': json(booking()),
      'GET /api/bookings/b1': json(
        booking({ managePath: `/?manage=${TOKEN}` }),
      ),
    });
    window.history.replaceState(null, '', '/?booking=b1&status=success');
    render(<App />);
    await screen.findByRole('heading', { name: 'Manage your booking' });
    const url = `${window.location.origin}/?manage=${TOKEN}`;
    expect(
      screen.getByText('Save this link to change dates or cancel later.'),
    ).toBeTruthy();
    expect(screen.getByText(url)).toBeTruthy();
    expect(
      screen.getByRole('link', { name: 'Open' }).getAttribute('href'),
    ).toBe(`/?manage=${TOKEN}`);
    expect(screen.getByText(/Bookmark it/)).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Copy' }));
    await waitFor(() => expect(writeText).toHaveBeenCalledWith(url));
  });

  it('shows no card without a managePath', async () => {
    stub({ 'GET /api/bookings/b1': json(booking()) });
    window.history.replaceState(null, '', '/?booking=b1&status=success');
    render(<App />);
    await screen.findByText('Booking confirmed');
    expect(screen.queryByText('Manage your booking')).toBeNull();
  });
});

describe('admin', () => {
  const detail = {
    id: 'abc',
    status: 'confirmed',
    mode: 'live',
    plan: '1w',
    dropoffDate: '2026-12-12',
    dropoffWindowLabel: 'Sat 8–11 AM',
    pickupDate: '2026-12-19',
    pickupWindowLabel: 'Sat 1–4 PM',
    contact: { name: 'Dana Fox', phone: '(513) 555-0100', email: 'd@x.com' },
    notes: '',
    selfPickup: false,
    selfReturn: false,
    packs: { bigTotes: 25, smallTotes: 5, dollies: 1 },
    quote: {
      lines: [],
      subtotalCents: 0,
      taxCents: 0,
      totalCents: 0,
      depositCents: 2500,
      dueLaterCents: 0,
      needsReview: false,
    },
    depositCents: 2500,
    dueLaterCents: 0,
    cardSaved: true,
    hasSession: true,
    createdAt: '2026-11-28T15:00:00Z',
    history: [],
    managePath: `/?manage=${TOKEN}`,
  };

  it('shows the manage link with Copy and a text-it link', async () => {
    const writeText = vi.fn(() => Promise.resolve());
    Object.defineProperty(navigator, 'clipboard', {
      value: { writeText },
      configurable: true,
    });
    stub({
      'GET /api/admin/me': json({
        method: 'passkey',
        expiresAt: '2026-12-05T00:00:00Z',
        devices: 1,
        recoveryCodesRemaining: 10,
      }),
      'GET /api/admin/bookings/abc': json(detail),
    });
    window.history.replaceState(null, '', '/#/admin/booking/abc');
    render(<App />);
    await screen.findByRole('heading', { name: 'Customer manage link' });
    const url = `${window.location.origin}/?manage=${TOKEN}`;
    fireEvent.click(screen.getByRole('button', { name: 'Copy link' }));
    await waitFor(() => expect(writeText).toHaveBeenCalledWith(url));
    const sms = screen
      .getByRole('link', { name: 'Text it to the customer' })
      .getAttribute('href');
    expect(sms).toBe(
      `sms:5135550100?&body=${encodeURIComponent(`Here's your ReadyBorrow booking link: ${url}`)}`,
    );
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
    ).toBe('Customer cancelled · $25 refunded');
    expect(
      historyText({
        action: 'cancelled_by_customer',
        at: 'x',
        details: { refundCents: 0 },
      }),
    ).toBe('Customer cancelled · deposit kept');
  });
});

describe('terms', () => {
  it('states the decided cancellation policy', async () => {
    stub({});
    window.history.replaceState(null, '', '/?page=terms');
    const { container } = render(<App />);
    const text = container.textContent ?? '';
    expect(text).toContain('Cancel at least 72 hours before drop-off');
    expect(text).toContain('Change your dates free');
    expect(text).toContain('the deposit is kept');
    expect(text).toContain("can't serve your booking, your full deposit");
    expect(text).toContain('original card');
    expect(text).toMatch(/nobody is there.*\[FOUNDER TO CONFIRM\]/);
    expect(text).toContain('contact us before disputing a charge');
    expect(screen.getByText('Draft')).toBeTruthy();
  });
});

describe('analytics', () => {
  it('sends no events from the manage page and never the token', async () => {
    const s = stub({ [`GET ${MANAGE}`]: json(view()) });
    open('&utm_source=x');
    await screen.findByText('Hi Dana');
    track('page_view');
    await waitFor(() => expect(s.events.length).toBe(1));
    expect(s.events.join(' ')).not.toContain(TOKEN);
    expect(s.events).toEqual([JSON.stringify({ name: 'page_view' })]);
  });

  it('fires no automatic funnel event on the manage page', async () => {
    const s = stub({ [`GET ${MANAGE}`]: json(view()) });
    open();
    await screen.findByText('Hi Dana');
    expect(s.events).toEqual([]);
  });
});
