import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest';
import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/preact';
import { App } from '../App';
import { resetSource } from '../source';
import { resetTracking, type Booking } from '../api';

vi.mock('../shared/map', () => ({
  createMap: () => ({ setTrips() {}, fitToContent() {}, destroy() {} }),
}));

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status });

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

// Funnel events go to their own spy, so f sees only the page's other requests.
const events = vi.fn<(body: string) => void>();

function visit(search: string, responses: (() => Response)[]) {
  window.history.replaceState(null, '', `/${search}`);
  let i = 0;
  const f = vi.fn<(url: string, init?: RequestInit) => Promise<Response>>(() =>
    Promise.resolve(responses[Math.min(i++, responses.length - 1)]()),
  );
  vi.stubGlobal('fetch', (url: string, init?: RequestInit) => {
    if (url === '/api/events') {
      events(String(init?.body));
      return Promise.resolve(new Response(null, { status: 204 }));
    }
    return f(url, init);
  });
  render(<App />);
  return f;
}

const advance = (ms: number) =>
  act(async () => {
    await vi.advanceTimersByTimeAsync(ms);
  });
const flush = () => advance(50);

// The page is a lazy chunk. Load it once under real timers so the fake-timer tests below render it at once.
beforeAll(async () => {
  window.history.replaceState(null, '', '/?booking=b0&status=cancel');
  vi.stubGlobal('fetch', () =>
    Promise.resolve(new Response(null, { status: 204 })),
  );
  render(<App />);
  await screen.findByRole('heading', { level: 1 });
  cleanup();
  vi.unstubAllGlobals();
});

afterEach(() => {
  cleanup();
  resetTracking();
  resetSource();
  events.mockReset();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  window.history.replaceState(null, '', '/');
});

describe('return page', () => {
  it('shows a settled balance and downloads the booked handoffs', async () => {
    visit('?booking=b1&status=success', [
      () =>
        json(
          booking({
            reference: 'DW-1234567890',
            totalCents: 12500,
            paidCents: 12500,
            balanceCents: 0,
            deliverySlot: {
              start: '2026-12-05T13:00:00Z',
              end: '2026-12-05T16:00:00Z',
            },
            selfReturn: true,
            dropAddress: '1 Main St, Batavia',
            collectionAddress: '2 Oak St; Gate B',
          }),
        ),
    ]);
    const link = await screen.findByRole<HTMLAnchorElement>('link', {
      name: 'Add to calendar',
    });
    const ics = decodeURIComponent(link.href);
    expect(link.download).toBe('DW-1234567890.ics');
    expect(ics).toContain('DTSTART:20261205T130000Z');
    expect(ics).toContain('DTSTART;VALUE=DATE:20261212');
    expect(ics).toContain('DTEND;VALUE=DATE:20261213');
    expect(ics).toContain('LOCATION:1 Main St\\, Batavia');
    expect(ics).toContain('LOCATION:2 Oak St\\; Gate B');
    expect(screen.getByText(/Downloads an .ics file/)).toBeTruthy();
    expect(screen.getByText('Paid in full.')).toBeTruthy();
  });

  it('does not reveal private details for a forwarded booking-id-only return', async () => {
    const fetch = visit('?booking=legacy&status=success', [
      () => json({ error: 'verification_required' }, 401),
    ]);
    await screen.findByRole('heading', {
      name: 'Verify to view your reservation',
    });
    expect(fetch).toHaveBeenCalledWith(
      '/api/bookings/legacy',
      expect.objectContaining({
        credentials: 'same-origin',
      }),
    );
    expect(screen.queryByText('Booking confirmed')).toBeNull();
  });

  it.each(['success', 'cancel'])(
    'routes an expired %s receipt to verified lookup',
    async (status) => {
      visit(`?booking=b1&status=${status}`, [
        () => json({ error: 'verification_required' }, 401),
      ]);
      await screen.findByRole('heading', {
        name: 'Verify to view your reservation',
      });
      expect(
        screen
          .getAllByRole('link', { name: 'Find my reservation' })[0]
          .getAttribute('href'),
      ).toBe('/?page=reservation');
    },
  );

  it('shows a cancelled booking, and the refund only when there is one', async () => {
    vi.useFakeTimers();
    visit('?booking=b1&status=success', [
      () => json(booking({ status: 'cancelled', refunded: true })),
    ]);
    await flush();
    expect(screen.getByText('This booking was cancelled.')).toBeTruthy();
    expect(screen.getByText('Your deposit is being refunded.')).toBeTruthy();
    expect(document.querySelector('.rp-success')).toBeNull();
    cleanup();
    vi.unstubAllGlobals();
    visit('?booking=b1&status=success', [
      () => json(booking({ status: 'cancelled' })),
    ]);
    await flush();
    expect(screen.getByText('This booking was cancelled.')).toBeTruthy();
    expect(screen.queryByText('Your deposit is being refunded.')).toBeNull();
  });

  it.each([
    ['refunded', '$74.00 balance refunded to your original card.'],
    ['pending', 'Your balance refund is pending.'],
    ['owed', 'Your balance refund is pending.'],
    ['failed', "We couldn't confirm your balance refund."],
  ])(
    'shows a confirmed partial deposit and a %s balance refund',
    async (status, message) => {
      vi.useFakeTimers();
      visit('?booking=b1&status=success', [
        () =>
          json(
            booking({
              status: 'cancelled',
              refund: { cents: 1200, kept: false, failed: false },
              balanceRefundStatus: status,
              balanceRefundCents: status === 'refunded' ? 7400 : undefined,
            }),
          ),
      ]);
      await flush();
      expect(
        screen.getByText('$12.00 of your deposit was refunded.'),
      ).toBeTruthy();
      expect(screen.getByText(message)).toBeTruthy();
      if (status !== 'refunded')
        expect(screen.queryByText(/balance refunded to your/)).toBeNull();
    },
  );

  it('does not claim payment receipt before the pay-link booking confirms', async () => {
    vi.useFakeTimers();
    visit('?booking=b1&status=success', [
      () => json(booking({ status: 'awaiting_payment' })),
      () => json(booking({ status: 'confirmed' })),
    ]);
    await flush();
    expect(screen.getByText('Checking your payment…')).toBeTruthy();
    expect(screen.queryByText(/Payment received/)).toBeNull();
    expect(screen.queryByText('Booking confirmed')).toBeNull();
    await advance(2000);
    expect(screen.getByText('Booking confirmed')).toBeTruthy();
  });

  it.each([
    ['delivered', 'Delivered'],
    ['collected', 'All done. Thanks for renting with Daywagon.'],
    ['declined', "We couldn't take this trip. You weren't charged."],
  ] as const)('shows a %s booking', async (status, text) => {
    vi.useFakeTimers();
    visit('?booking=b1&status=success', [() => json(booking({ status }))]);
    await flush();
    expect(screen.getByText(text)).toBeTruthy();
    expect(screen.queryByText('Payment received, confirming…')).toBeNull();
    expect(screen.queryByText(/Checking your payment/)).toBeNull();
  });

  it('shows a saved-card estimate without implying payment was taken', async () => {
    visit('?booking=b1&status=success', [
      () =>
        json(
          booking({
            status: 'pending_review',
            cardSaved: true,
            totalCents: 15700,
            balanceCents: 13200,
          }),
        ),
    ]);
    await screen.findByRole('heading', { name: 'Card saved' });
    expect(
      screen.getByRole('region', { name: 'Your payment' }).textContent,
    ).toMatch(/Estimated total\$157\.00Paid\$0\.00Remaining balance\$157\.00/);
    expect(screen.getByText(/No payment was taken/)).toBeTruthy();
  });

  it('shows the party date separately from handoff dates and cross-sells totes', async () => {
    vi.useFakeTimers();
    visit('?booking=b1&status=success', [
      () =>
        json(
          booking({
            product: 'party',
            dropAddress: '125 Main St',
            collectionAddress: '125 Main St',
            items: { chairs: 24, tables6: 4, coolers: 1 },
            partyDate: '2026-12-12',
            dropoffDate: '2026-12-11',
            dropoffWindowLabel: 'Fri 5–7 PM',
            pickupDate: '2026-12-13',
            totalCents: 15799,
            balanceCents: 13299,
          }),
        ),
    ]);
    await flush();
    expect(
      screen.getByRole('heading', { name: 'Your party rental' }),
    ).toBeTruthy();
    expect(screen.getByText('24 chairs, 4 6 ft tables, 1 cooler')).toBeTruthy();
    expect(screen.getByText('Party date:').parentElement?.textContent).toBe(
      'Party date: Sat Dec 12',
    );
    const stops = within(screen.getByRole('list', { name: 'Booking stops' }));
    expect(stops.getByText('Delivery: Fri Dec 11, 5–7 PM')).toBeTruthy();
    expect(stops.getByText('Collection: Sun Dec 13, 1–4 PM')).toBeTruthy();
    for (const stop of stops.getAllByRole('listitem')) {
      expect(within(stop).getByText('125 Main St')).toBeTruthy();
    }
    expect(stops.queryByText('Party date:')).toBeNull();
    expect(screen.getByText(/stacked at a ground-level spot/)).toBeTruthy();
    expect(screen.getByText(/at least 48 hours before delivery/)).toBeTruthy();
    expect(
      screen
        .getByRole('link', { name: 'See moving totes' })
        .getAttribute('href'),
    ).toBe('/?rent=moving');
    expect(screen.queryByText(/Hosting a housewarming/)).toBeNull();
  });

  it('does not guess a party date when the receipt has no party date', async () => {
    visit('?booking=b1&status=success', [
      () => json(booking({ product: 'party' })),
    ]);
    await screen.findByRole('heading', { name: 'Booking confirmed' });
    expect(screen.queryByText('Party date:')).toBeNull();
  });

  it('cross-sells party rentals on a tote confirmation and shows no party card', async () => {
    vi.useFakeTimers();
    visit('?booking=b1&status=success', [() => json(booking())]);
    await flush();
    expect(
      screen.queryByRole('heading', { name: 'Your party rental' }),
    ).toBeNull();
    expect(screen.getByText(/Rent tables and chairs/)).toBeTruthy();
    expect(
      screen
        .getByRole('link', { name: 'See party rentals' })
        .getAttribute('href'),
    ).toBe('/?rent=party');
  });

  it('shows a confirmed booking with its dates and windows', async () => {
    vi.useFakeTimers();
    const f = visit('?booking=b1&status=success', [() => json(booking())]);
    await flush();
    expect(f.mock.calls[0][0]).toBe('/api/bookings/b1');
    expect(f.mock.calls[0][1]?.headers).toBeUndefined();
    const heading = screen.getByRole('heading', { name: 'Booking confirmed' });
    expect(document.activeElement).toBe(heading);
    expect(
      screen.getByRole('link', { name: 'Daywagon home' }).getAttribute('href'),
    ).toBe('/?home=1');
    expect(
      document.querySelector('.rp-success')?.getAttribute('aria-hidden'),
    ).toBe('true');
    expect(screen.getByText('Delivery: Sat Dec 5, 8–11 AM')).toBeTruthy();
    expect(screen.getByText('Collection: Sat Dec 12, 1–4 PM')).toBeTruthy();
    expect(screen.getByRole('status')).toBeTruthy();
    expect(events.mock.calls.map(([b]) => JSON.parse(b).name)).toEqual([
      'page_view',
      'booking_confirmed_view',
    ]);
  });

  it('shows the total, deposit, balance, charge day, cancel-by date and the manage-link note', async () => {
    vi.useFakeTimers();
    visit('?booking=b1&status=success', [
      () =>
        json(
          booking({
            totalCents: 15700,
            balanceCents: 13200,
            cancelDeadline: '2026-12-02T09:00:00-05:00',
          }),
        ),
    ]);
    await flush();
    const text = document.body.textContent ?? '';
    expect(text).toMatch(/Total\$157\.00/);
    expect(text).toMatch(/Paid\$25\.00/);
    expect(text).toMatch(/Remaining balance\$132\.00/);
    expect(text).toMatch(
      /normally charged to the card you paid with within one business day after we deliver/,
    );
    expect(text).toMatch(/Wed Dec 2, 9 AM/);
    expect(text).toMatch(/Manage my reservation/);
  });

  it('says pick-up day and Picked up for a self-pickup booking, never delivery', async () => {
    vi.useFakeTimers();
    visit('?booking=b1&status=success', [
      () =>
        json(
          booking({
            selfPickup: true,
            totalCents: 11636,
            balanceCents: 9136,
            cancelDeadline: '2026-12-02T09:00:00-05:00',
          }),
        ),
    ]);
    await flush();
    const text = document.body.textContent ?? '';
    expect(text).toMatch(
      /within one business day after you pick up your equipment/,
    );
    expect(text).not.toMatch(/delivery/i);
    cleanup();
    vi.unstubAllGlobals();
    visit('?booking=b1&status=success', [
      () => json(booking({ selfPickup: true, status: 'delivered' })),
    ]);
    await flush();
    expect(screen.getByText('Picked up')).toBeTruthy();
    expect(screen.queryByText('Delivered')).toBeNull();
  });

  it('shows both the pickup hub and the doorstep collection address', async () => {
    vi.useFakeTimers();
    visit('?booking=b1&status=success', [
      () =>
        json(
          booking({
            selfPickup: true,
            dropoffWindow: 'pickup-sat-am',
            dropoffWindowLabel: 'Sat 9–10 AM',
            selfReturn: false,
            collectionAddress: '42 Oak Lane',
            handoffLabel: 'Amelia Library lot',
            handoffAddress: '1 Main St, Amelia, OH',
            handoffInstructions: 'Park by the blue sign and text us.',
          }),
        ),
    ]);
    await flush();
    expect(screen.getByText('Pick-up: Sat Dec 5, 9–10 AM')).toBeTruthy();
    expect(screen.getByText('Collection: Sat Dec 12, 1–4 PM')).toBeTruthy();
    expect(
      screen.getByText('42 Oak Lane').closest('li')?.textContent,
    ).toContain('Collection: Sat Dec 12, 1–4 PM');
    expect(screen.getByText('Amelia Library lot')).toBeTruthy();
    expect(screen.getByText('1 Main St, Amelia, OH')).toBeTruthy();
    expect(screen.getByText('Park by the blue sign and text us.')).toBeTruthy();
    expect(screen.queryByText(/^Delivery:/)).toBeNull();
  });

  it('says Return by, without a window, for a self-return booking', async () => {
    vi.useFakeTimers();
    visit('?booking=b1&status=success', [
      () =>
        json(
          booking({
            selfReturn: true,
            dropAddress: '21 Oak Dr',
            collectionAddress: '1 Hub Way',
            handoffAddress: '1 Hub Way',
            handoffLabel: 'Return hub',
            handoffInstructions: 'Ring the bell.',
          }),
        ),
    ]);
    await flush();
    expect(screen.getByText('Return by: Sat Dec 12')).toBeTruthy();
    expect(screen.getByText('1 Hub Way')).toBeTruthy();
    expect(screen.getByText('Ring the bell.')).toBeTruthy();
    expect(screen.getByText('21 Oak Dr')).toBeTruthy();
    expect(screen.queryByText(/^Collection:/)).toBeNull();
    expect(screen.getByText('Delivery: Sat Dec 5, 8–11 AM')).toBeTruthy();
  });

  it('shows the fixed moving return appointment', async () => {
    vi.useFakeTimers();
    visit('?booking=b1&status=success', [
      () =>
        json(
          booking({
            selfReturn: true,
            pickupWindowLabel: '10–10:30 am',
            collectionSlot: {
              start: '2026-12-12T15:00:00Z',
              end: '2026-12-12T15:30:00Z',
            },
          }),
        ),
    ]);
    await flush();
    expect(screen.getByText('Return: Sat Dec 12, 10–10:30 am')).toBeTruthy();
    expect(screen.queryByText(/^Return by:/)).toBeNull();
  });

  it('does not count a confirmed view for a booking in review', async () => {
    vi.useFakeTimers();
    visit('?booking=b1&status=success', [
      () => json(booking({ status: 'pending_review', cardSaved: true })),
    ]);
    await flush();
    expect(events.mock.calls.map(([b]) => JSON.parse(b).name)).toEqual([
      'page_view',
    ]);
  });

  it('polls every 2 seconds until the booking settles', async () => {
    vi.useFakeTimers();
    const f = visit('?booking=b1&status=success', [
      () => json(booking({ status: 'pending_payment' })),
      () => json(booking({ status: 'pending_payment' })),
      () => json(booking()),
    ]);
    await waitFor(() => expect(f).toHaveBeenCalledTimes(1));
    await advance(2000);
    expect(f).toHaveBeenCalledTimes(2);
    await advance(2000);
    expect(f).toHaveBeenCalledTimes(3);
    expect(
      screen.getByRole('heading', { name: 'Booking confirmed' }),
    ).toBeTruthy();
    await advance(10_000);
    expect(f).toHaveBeenCalledTimes(3);
  });

  it('says card saved for a booking in review', async () => {
    vi.useFakeTimers();
    const pending = booking({
      status: 'pending_review',
      reference: 'DW-PRIVATE',
      dropAddress: 'Private dropoff',
      collectionAddress: 'Private collection',
      selfPickup: true,
      handoffInstructions: 'Private instructions',
    });
    const f = visit('?booking=b1&status=success', [
      () => json(pending),
      () => json({ ...pending, cardSaved: true }),
    ]);
    await flush();
    expect(screen.getByText('Checking your payment…')).toBeTruthy();
    expect(
      screen.queryByText(
        /Card saved|Booking confirmed|DW-PRIVATE|Private instructions/,
      ),
    ).toBeNull();
    expect(screen.queryByRole('link', { name: 'Add to calendar' })).toBeNull();
    await advance(2000);
    expect(
      screen.getByText("Card saved. We'll review your request within a day."),
    ).toBeTruthy();
    expect(screen.getByText('DW-PRIVATE')).toBeTruthy();
    await advance(10_000);
    expect(f).toHaveBeenCalledTimes(2);
  });

  it('stops polling after 30 seconds and tells the customer to check back', async () => {
    vi.useFakeTimers();
    const f = visit('?booking=b1&status=success', [
      () => json(booking({ status: 'pending_payment' })),
    ]);
    await flush();
    await advance(60_000);
    expect(f.mock.calls.length).toBeLessThanOrEqual(16);
    expect(
      screen.getByText("We haven't been able to verify your checkout yet."),
    ).toBeTruthy();
    expect(screen.getByText(/To avoid paying twice/)).toBeTruthy();
    expect(screen.queryByText(/Payment received/)).toBeNull();
    const n = f.mock.calls.length;
    await advance(10_000);
    expect(f).toHaveBeenCalledTimes(n);
  });

  it('Check again on the slow state looks now and shows the confirmed booking', async () => {
    vi.useFakeTimers();
    let settled = false;
    visit('?booking=b1&status=success', [
      () =>
        json(booking({ status: settled ? 'confirmed' : 'pending_payment' })),
    ]);
    await flush();
    await advance(60_000);
    settled = true;
    fireEvent.click(screen.getByRole('button', { name: 'Check again' }));
    await advance(100);
    expect(screen.getByText('Booking confirmed')).toBeTruthy();
  });

  it('keeps polling through a failed poll', async () => {
    vi.useFakeTimers();
    visit('?booking=b1&status=success', [
      () => json({}, 503),
      () => json(booking()),
    ]);
    await flush();
    await advance(2000);
    expect(
      screen.getByRole('heading', { name: 'Booking confirmed' }),
    ).toBeTruthy();
  });

  it('handles needs_attention', async () => {
    vi.useFakeTimers();
    visit('?booking=b1&status=success', [
      () => json(booking({ status: 'needs_attention', paidCents: 2500 })),
    ]);
    await flush();
    expect(
      screen.getByText("Payment received. We'll contact you about your dates."),
    ).toBeTruthy();
  });

  it.each(['expired', 'failed'] as const)(
    'links home when the booking is %s',
    async (status) => {
      vi.useFakeTimers();
      visit('?booking=b1&status=success', [() => json(booking({ status }))]);
      await flush();
      expect(
        screen
          .getByRole('link', { name: 'Back to Daywagon' })
          .getAttribute('href'),
      ).toBe('/');
    },
  );

  it('links home when the booking is not found', async () => {
    vi.useFakeTimers();
    visit('?booking=b1&status=success', [
      () => json({ error: 'not_found' }, 404),
    ]);
    await flush();
    expect(screen.getByText("We couldn't find that booking.")).toBeTruthy();
    expect(
      screen
        .getByRole('link', { name: 'Back to Daywagon' })
        .getAttribute('href'),
    ).toBe('/');
  });

  it('does not call an unverified needs-attention checkout paid', async () => {
    visit('?booking=b1&status=success', [
      () => json(booking({ status: 'needs_attention' })),
    ]);
    await screen.findByRole('heading', { name: 'Booking needs review' });
    expect(screen.queryByText(/Payment received/)).toBeNull();
  });

  it('treats a cancelled unsaved review checkout as a hold, but shows a saved review receipt', async () => {
    const f = visit('?booking=b1&status=cancel', [
      () =>
        json(booking({ status: 'pending_review', reference: 'DW-PRIVATE' })),
    ]);
    await screen.findByRole('heading', { name: 'Checkout cancelled' });
    expect(screen.queryByText(/Card saved|DW-PRIVATE/)).toBeNull();
    expect(f).toHaveBeenCalledTimes(1);
    cleanup();
    visit('?booking=b1&status=cancel', [
      () => json(booking({ status: 'pending_review', cardSaved: true })),
    ]);
    await screen.findByRole('heading', { name: 'Card saved' });
    expect(screen.queryByText(/dates are held/)).toBeNull();
  });

  it.each(['delivered', 'collected'] as const)(
    'describes a held short-delivery balance on a %s booking',
    async (status) => {
      visit('?booking=b1&status=success', [
        () =>
          json(
            booking({
              status,
              totalCents: 9900,
              paidCents: 2500,
              balanceCents: 0,
              balanceStatus: 'held',
              cancelDeadline: '2026-12-02T09:00:00-05:00',
            }),
          ),
      ]);
      await screen.findByText(/Fewer items were delivered/);
      expect(screen.getByText('On hold')).toBeTruthy();
      expect(
        screen.queryByText(
          /Cancel or change your dates free|normally charged|Paid in full|No remaining rental balance/,
        ),
      ).toBeNull();
    },
  );

  it('shows the cancel message without polling', async () => {
    const f = visit('?booking=b1&status=cancel', [
      () => json(booking({ status: 'pending_payment' })),
    ]);
    expect(
      await screen.findByText(
        'Checkout cancelled. Your dates are held until the timer runs out.',
      ),
    ).toBeTruthy();
    expect(
      screen
        .getByRole('link', { name: 'Back to Daywagon' })
        .getAttribute('href'),
    ).toBe('/');
    await waitFor(() => expect(f).toHaveBeenCalledTimes(1));
    expect(
      screen.getByText(
        'Checkout cancelled. Your dates are held until the timer runs out.',
      ),
    ).toBeTruthy();
  });

  it.each(['confirmed', 'cancelled'] as const)(
    'after a cancelled checkout never says the dates are held on a %s booking',
    async (status) => {
      visit('?booking=b1&status=cancel', [() => json(booking({ status }))]);
      await screen.findByRole('heading', {
        name: status === 'confirmed' ? 'Booking confirmed' : /Booking/,
      });
      expect(document.body.textContent).not.toMatch(/dates are held/);
      expect(document.body.textContent).not.toMatch(/Checkout cancelled/);
    },
  );

  it('after a cancelled pay link, directs to shared lookup instead of exposing any private managePath', async () => {
    visit('?booking=b1&status=cancel', [
      () =>
        json({
          ...booking({ status: 'awaiting_payment' }),
          managePath: '/?manage=sample',
        }),
    ]);
    expect(
      await screen.findByText(
        "Payment wasn't completed. Your dates are held for now.",
      ),
    ).toBeTruthy();
    const link = within(screen.getByRole('main')).getByRole('link', {
      name: 'Manage reservation',
    });
    expect(link.getAttribute('href')).toBe('/?page=reservation');
    expect(link.parentElement?.textContent).toBe(
      'Open Manage reservation and verify the phone number on your booking. Open the matching reservation from the list, then choose Pay the deposit.',
    );
    expect(document.querySelector('a[href*="manage="]')).toBeNull();
    expect(screen.queryByText(/manage=sample/)).toBeNull();
  });

  it('directs an unpaid customer without a manage link to lookup', async () => {
    visit('?booking=b1&status=cancel', [
      () => json(booking({ status: 'awaiting_payment' })),
    ]);
    const receipt = within(await screen.findByRole('main'));
    expect(
      (
        await receipt.findByRole('link', { name: 'Manage reservation' })
      ).getAttribute('href'),
    ).toBe('/?page=reservation');
  });

  it('after a cancelled checkout keeps the timer text when loading the booking fails', async () => {
    const f = visit('?booking=b1&status=cancel', [
      () => json({ error: 'booking_unavailable' }, 503),
    ]);
    await waitFor(() => expect(f).toHaveBeenCalledTimes(1));
    await new Promise((r) => setTimeout(r, 10));
    expect(
      screen.getByText(
        'Checkout cancelled. Your dates are held until the timer runs out.',
      ),
    ).toBeTruthy();
    expect(
      within(screen.getByRole('main')).queryByRole('link', {
        name: 'Manage reservation',
      }),
    ).toBeNull();
  });
});

describe('return page manage card', () => {
  const TOKEN = 'tok_abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG';

  it('points confirmed receipts to shared /?page=reservation without private link, copy, or open controls', async () => {
    vi.useFakeTimers();
    visit('?booking=b1&status=success', [
      () => json({ ...booking(), managePath: `/?manage=${TOKEN}` }),
    ]);
    await flush();
    expect(
      screen.getByRole('heading', { name: 'Manage your booking' }),
    ).toBeTruthy();
    expect(screen.queryByRole('link', { name: 'Open reservation' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Copy link' })).toBeNull();
    expect(document.querySelector('a[href*="manage="]')).toBeNull();
    expect(document.body.textContent).not.toContain(TOKEN);
    const manageSection = document.querySelector('.rp-manage')!;
    const cta = manageSection.querySelector('a[href="/?page=reservation"]');
    expect(cta?.textContent).toBe('Manage my reservation');
    expect(manageSection.textContent).toMatch(/Your booking is confirmed/);
    expect(manageSection.textContent).toMatch(
      /enter the phone number on your booking/i,
    );
    expect(manageSection.textContent).toMatch(/Keep your sign-in code private/);
    expect(
      manageSection.querySelector('a[href="/?page=reservation-help"]'),
    ).toBeTruthy();
    expect(
      screen.getByRole('banner').querySelector('a[href="/?page=reservation"]')
        ?.textContent,
    ).toBe('Manage reservation');
    // the card does not borrow the admin button styles
    expect(document.querySelector('.rp-manage .admin-btn')).toBeNull();
  });

  it('distinguishes pending review from confirmation and points to shared /?page=reservation without private links', async () => {
    vi.useFakeTimers();
    visit('?booking=b1&status=success', [
      () =>
        json({
          ...booking({ status: 'pending_review', cardSaved: true }),
          managePath: `/?manage=${TOKEN}`,
        }),
    ]);
    await flush();
    expect(screen.getByRole('heading', { name: 'Card saved' })).toBeTruthy();
    expect(screen.queryByText('Booking confirmed')).toBeNull();
    expect(document.querySelector('.rp-success')).toBeNull();
    expect(screen.queryByRole('link', { name: 'Open reservation' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Copy link' })).toBeNull();
    expect(document.querySelector('a[href*="manage="]')).toBeNull();
    expect(document.body.textContent).not.toContain(TOKEN);
    const manageSection = document.querySelector('.rp-manage')!;
    expect(
      manageSection.querySelector('a[href="/?page=reservation"]')?.textContent,
    ).toBe('Manage my reservation');
    expect(manageSection.textContent).toMatch(
      /pending review and isn't confirmed yet/i,
    );
    expect(manageSection.textContent).toMatch(
      /enter the phone number on your booking/i,
    );
  });

  it.each([
    [200, { token: 'private + token' }, '/?manage=private%20%2B%20token'],
    [401, { error: 'verification_required' }, '/?page=reservation'],
  ] as const)(
    'opens with verified checkout authorization or falls back (%i)',
    async (status, body, destination) => {
      const f = visit('?booking=b1&status=success', [
        () => json(booking()),
        () => json(body, status),
      ]);
      const link = await screen.findByRole('link', {
        name: 'Manage my reservation',
      });
      const assign = vi.fn();
      vi.stubGlobal('location', { ...window.location, assign });
      fireEvent.click(link);
      await waitFor(() => expect(assign).toHaveBeenCalledWith(destination));
      expect(f).toHaveBeenLastCalledWith(
        '/api/bookings/b1/open',
        expect.objectContaining({
          method: 'POST',
          credentials: 'same-origin',
        }),
      );
    },
  );

  it('preserves native modified clicks without opening a private receipt', async () => {
    const f = visit('?booking=b1&status=success', [() => json(booking())]);
    const link = await screen.findByRole('link', {
      name: 'Manage my reservation',
    });
    for (const modifier of ['metaKey', 'ctrlKey', 'shiftKey', 'altKey']) {
      const event = new MouseEvent('click', {
        bubbles: true,
        cancelable: true,
        [modifier]: true,
      });
      let intercepted: boolean | undefined;
      document.addEventListener(
        'click',
        (e) => {
          intercepted = e.defaultPrevented;
          e.preventDefault(); // Keep jsdom from following the real fallback URL.
        },
        { once: true },
      );
      fireEvent(link, event);
      expect(intercepted).toBe(false);
    }
    expect(f).toHaveBeenCalledTimes(1);
  });

  it('shows will-call handoff wording and return window for a self-pickup party booking', async () => {
    vi.useFakeTimers();
    visit('?booking=b1&status=success', [
      () =>
        json(
          booking({
            product: 'party',
            items: { chairs: 16, tables6: 3 },
            selfPickup: true,
            selfReturn: true,
            handoffLabel: 'DEV TEST handoff spot',
          }),
        ),
    ]);
    await flush();
    expect(screen.getByText('Return: Sat Dec 12, 1–4 PM')).toBeTruthy();
    expect(
      screen.getByText(/Pick up and return your items at our handoff spot/),
    ).toBeTruthy();
    expect(screen.getByText(/48 hours before pick-up/)).toBeTruthy();
    expect(screen.queryByText(/50 feet/)).toBeNull();
  });
});
