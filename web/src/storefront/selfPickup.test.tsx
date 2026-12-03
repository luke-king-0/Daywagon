import { readyQuoteAction } from './test-quote-action';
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
import { FALLBACK_PRICING } from './pricing';
import { resetSource } from '../source';

vi.mock('../shared/map', () => ({
  createMap: () => ({ setTrips() {}, fitToContent() {}, destroy() {} }),
}));

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status });

const line = (code: string, label: string, amountCents: number) => ({
  code,
  label,
  amountCents,
  why: '',
});
const trip = (kind: 'dropoff' | 'pickup', feeCents: number) => ({
  kind,
  roadMiles: 5,
  billedMiles: 5,
  billableMiles: 0,
  feeCents,
  needsReview: false,
  path: [],
  zoneMaxRoadMiles: 6,
});
const DELIVERY = [{ id: 'sat-pm', label: 'Sat 1–4 PM' }];
const HANDOFF = [{ id: 'pickup-sat-am', label: 'Sat 9–10 AM' }];
// Dec 3 to Dec 27, with windows on Saturdays only.
// With self-pickup the server adds deliveryWindows (the normal schedule) next to the handoff windows.
const days = (windows: typeof DELIVERY, deliveryWindows?: typeof DELIVERY) =>
  Array.from({ length: 25 }, (_, i) => {
    const date = `2026-12-${String(3 + i).padStart(2, '0')}`;
    const isSat = new Date(`${date}T12:00:00Z`).getUTCDay() === 6;
    return {
      date,
      windows: isSat ? windows : [],
      ...(deliveryWindows && isSat ? { deliveryWindows } : {}),
      available: isSat,
      fits: true,
      pickupFits: true,
      returnWindows: [
        { id: 'return-1000', label: '10–10:30 am', available: true },
      ],
    };
  });

const PLACES: Record<string, { label: string; lat: number; lng: number }> = {
  d1: { label: '10 Drop St, Batavia', lat: 39.07, lng: -84.17 },
  p1: { label: '20 Pick Rd, Mt Orab', lat: 39.02, lng: -83.92 },
};

// available: what /api/pricing says about self-pickup. Records the quote, availability, hold and booking requests.
function stub(available: boolean) {
  const quotes: Record<string, unknown>[] = [];
  const urls: string[] = [];
  const holds: Record<string, unknown>[] = [];
  const bookings: Record<string, unknown>[] = [];
  vi.stubGlobal(
    'fetch',
    vi.fn((url: string, init?: RequestInit) => {
      const body = () => JSON.parse(init!.body as string);
      if (url === '/api/events')
        return Promise.resolve(new Response(null, { status: 204 }));
      if (url === '/api/pricing')
        return Promise.resolve(
          json({
            ...FALLBACK_PRICING,
            selfPickupAvailable: available,
            ...(available ? { handoffLabel: 'Amelia Library lot' } : {}),
          }),
        );
      if (url === '/api/map-config')
        return Promise.resolve(
          json({ hub: { lat: 39, lng: -84 }, styleUrl: '/style' }),
        );
      if (url.startsWith('/api/places/suggest')) {
        const q = new URL(url, 'http://x').searchParams.get('q') ?? '';
        const id = q.startsWith('pick') ? 'p1' : 'd1';
        return Promise.resolve(
          json({ suggestions: [{ placeId: id, label: PLACES[id].label }] }),
        );
      }
      if (url.startsWith('/api/places/'))
        return Promise.resolve(
          json({
            placeId: url.slice('/api/places/'.length),
            ...PLACES[url.slice('/api/places/'.length)],
          }),
        );
      if (url === '/api/quote') {
        const b = body();
        quotes.push(b);
        const sp = b.selfPickup === true;
        const sr = b.selfReturn === true;
        const fee = !sp && !sr ? 1350 : 1500;
        const trips = [
          ...(sp ? [] : [trip('dropoff', fee)]),
          ...(sr ? [] : [trip('pickup', fee)]),
        ];
        const total = 6500 + fee * trips.length;
        return Promise.resolve(
          json({
            lines: [
              line('base', 'Starter kit', 6500),
              ...trips.map((t) =>
                line(
                  t.kind + '_distance',
                  t.kind === 'dropoff' ? 'Delivery visit' : 'Collection visit',
                  fee,
                ),
              ),
            ],
            trips,
            subtotalCents: total,
            taxCents: 0,
            totalCents: total,
            depositCents: 2500,
            dueLaterCents: total - 2500,
            needsReview: false,
            pricingModel: 'visit-zones',
            pricingVersion: 'zones',
          }),
        );
      }
      if (url.startsWith('/api/availability')) {
        urls.push(url);
        const selfPickup = new URL(url, 'http://x').searchParams.has(
          'selfPickup',
        );
        return Promise.resolve(
          json({
            days: selfPickup ? days(HANDOFF, DELIVERY) : days(DELIVERY),
          }),
        );
      }
      if (url === '/api/holds') {
        holds.push(body());
        return Promise.resolve(
          json({ holdId: 'h1', expiresAt: '2099-01-01T00:00:00Z' }, 201),
        );
      }
      if (url.startsWith('/api/holds/'))
        return Promise.resolve(new Response(null, { status: 204 }));
      if (url.startsWith('/api/bookings/holds/') && url.endsWith('/send-code'))
        return Promise.resolve(
          json({ challengeId: 'ch-1', expiresIn: 600, resendAfter: 30 }, 202),
        );
      if (
        url.startsWith('/api/bookings/holds/') &&
        url.endsWith('/verify-code')
      )
        return Promise.resolve(new Response(null, { status: 204 }));
      if (url === '/api/bookings') {
        bookings.push(body());
        return Promise.resolve(
          json({ bookingId: 'b1', checkoutUrl: 'https://pay.example/s' }, 201),
        );
      }
      return Promise.reject(new Error(`unexpected ${url}`));
    }),
  );
  // Checkout leaves the page, which jsdom cannot do.
  const real = window.location;
  vi.stubGlobal('location', {
    get href() {
      return real.href;
    },
    get pathname() {
      return real.pathname;
    },
    get search() {
      return real.search;
    },
    get hash() {
      return real.hash;
    },
    get origin() {
      return real.origin;
    },
    assign: vi.fn(),
  });
  return { quotes, urls, holds, bookings };
}

const DROP = "Delivery address (where you're moving from)";
const PICK = "Collection address (where you're moving to)";
const PICKUP_SWITCH = { name: /pick it up myself/ };
const RETURN_SWITCH = { name: /return it myself/ };

async function pick(label: string, typed: string) {
  fireEvent.input(screen.getByLabelText(label), { target: { value: typed } });
  fireEvent.click(await screen.findByRole('option'));
  await waitFor(() =>
    expect((screen.getByLabelText(label) as HTMLInputElement).value).not.toBe(
      typed,
    ),
  );
}

beforeEach(() => {
  window.history.replaceState(null, '', '/');
  vi.stubGlobal('scrollTo', vi.fn());
});

afterEach(async () => {
  cleanup();
  resetTracking();
  resetSource();
  sessionStorage.clear();
  await new Promise((r) => setTimeout(r, 20));
  vi.unstubAllGlobals();
  window.history.replaceState(null, '', '/');
});

describe('self-pickup unavailable', () => {
  it('shows no self-pickup choice, before or after a quote', async () => {
    const { quotes } = stub(false);
    render(<App />);
    await screen.findByRole('switch', RETURN_SWITCH);
    expect(screen.queryByRole('switch', PICKUP_SWITCH)).toBeNull();
    await pick(DROP, 'drop st');
    await pick(PICK, 'pick rd');
    await readyQuoteAction();
    expect(screen.queryByRole('switch', PICKUP_SWITCH)).toBeNull();
    expect(screen.queryByText('Amelia Library lot')).toBeNull();
    expect(quotes.at(-1)).not.toHaveProperty('selfPickup');
    expect(quotes.at(-1)).toHaveProperty('dropoff');
  });
});

describe('self-pickup on the quote screen', () => {
  async function quoted() {
    const s = stub(true);
    render(<App />);
    fireEvent.click(await screen.findByRole('switch', PICKUP_SWITCH));
    fireEvent.click(screen.getByRole('switch', RETURN_SWITCH));
    await pick(DROP, 'drop st');
    await pick(PICK, 'pick rd');
    await readyQuoteAction();
    await readyQuoteAction();
    return s;
  }

  it('names who handles each trip as the customer changes the two switches independently', async () => {
    stub(true);
    render(<App />);
    const pickup = await screen.findByRole('switch', PICKUP_SWITCH);
    const end = screen.getByRole('switch', RETURN_SWITCH);
    const summary = screen.getByText(
      'You pick up and return at Amelia Library lot.',
    );
    fireEvent.click(pickup);
    fireEvent.click(end);
    fireEvent.click(end);
    expect(summary.textContent).toBe(
      'We deliver to your starting address. You return the kit at Amelia Library lot.',
    );
    fireEvent.click(pickup);
    expect(summary.textContent).toBe(
      'You pick up and return at Amelia Library lot.',
    );
    fireEvent.click(end);
    expect(summary.textContent).toBe(
      'You pick up at Amelia Library lot. We collect from your new address.',
    );
    fireEvent.click(pickup);
    expect(summary.textContent).toBe(
      'We do both. We deliver to your starting address and collect from your new address.',
    );
  });

  it('describes free pickup at the handoff spot', async () => {
    await quoted();
    expect(screen.getByRole('switch', PICKUP_SWITCH).textContent).toContain(
      'Pick up at Amelia Library lot for free.',
    );
  });

  it('hides the drop-off field, keeps its address and re-quotes with selfPickup', async () => {
    const { quotes } = await quoted();
    fireEvent.click(screen.getByRole('switch', PICKUP_SWITCH));
    await waitFor(() =>
      expect(quotes.at(-1)).toMatchObject({ selfPickup: true }),
    );
    expect(quotes.at(-1)).not.toHaveProperty('dropoff');
    expect(quotes.at(-1)).toHaveProperty('pickup');
    const slots = [...document.querySelectorAll('.addresses .slot')];
    expect((slots[0] as HTMLElement).hidden).toBe(true);
    expect((slots[1] as HTMLElement).hidden).toBe(false);
    await screen.findByText('Collection visit');
    expect(screen.queryByText('Delivery visit')).toBeNull();
    expect(screen.queryByText('Delivery · Free')).toBeNull();
    // toggling back shows the typed address again and delivers
    fireEvent.click(screen.getByRole('switch', PICKUP_SWITCH));
    await waitFor(() => expect(quotes.at(-1)).toHaveProperty('dropoff'));
    expect(quotes.at(-1)).not.toHaveProperty('selfPickup');
    expect((slots[0] as HTMLElement).hidden).toBe(false);
    expect(
      within(slots[0] as HTMLElement).getByText('10 Drop St, Batavia'),
    ).toBeTruthy();
  });

  it('restores route access when switching back from both self-service handoffs', async () => {
    await quoted();
    for (let i = 0; i < 2; i++) {
      await screen.findByText('View route map');
      fireEvent.click(screen.getByRole('switch', PICKUP_SWITCH));
      fireEvent.click(screen.getByRole('switch', RETURN_SWITCH));
      await readyQuoteAction('Pick your dates');
      expect(screen.queryByText('View route map')).toBeNull();
      fireEvent.click(screen.getByRole('switch', RETURN_SWITCH));
      fireEvent.click(screen.getByRole('switch', PICKUP_SWITCH));
      await readyQuoteAction();
      expect(screen.getByText('View route map')).toBeTruthy();
    }
  });

  it('quotes with no addresses when both stops are self-service, and shows the service area', async () => {
    const { quotes } = stub(true);
    render(<App />);
    expect(
      (await screen.findByRole('switch', PICKUP_SWITCH)).getAttribute(
        'aria-checked',
      ),
    ).toBe('true');
    await readyQuoteAction('Pick your dates');
    expect(quotes).toHaveLength(1);
    expect(quotes[0]).toEqual(
      expect.objectContaining({ selfPickup: true, selfReturn: true }),
    );
    expect(quotes[0]).not.toHaveProperty('dropoff');
    expect(quotes[0]).not.toHaveProperty('pickup');
    expect(document.querySelector('.price-total')?.textContent).toBe('$65.00');
    expect(screen.queryByText('Delivery visit')).toBeNull();
    expect(screen.queryByText('Collection visit')).toBeNull();
    expect(screen.queryByText('View route map')).toBeNull();
    // nothing is delivered, so the button does not say delivery
    expect(
      screen.getByRole('button', { name: 'Pick your dates' }),
    ).toBeTruthy();
    expect(
      screen.queryByRole('button', { name: 'Pick delivery dates' }),
    ).toBeNull();
    expect(
      (
        screen.getByRole('button', {
          name: 'Pick your dates',
        }) as HTMLButtonElement
      ).disabled,
    ).toBe(false);
  });
});

describe('self-pickup dates and booking', () => {
  async function toDates() {
    const s = stub(true);
    render(<App />);
    await screen.findByRole('switch', PICKUP_SWITCH);
    fireEvent.click(screen.getByRole('switch', RETURN_SWITCH));
    await pick(PICK, 'pick rd');
    fireEvent.click(await readyQuoteAction('Pick your dates'));
    await screen.findByRole('button', { name: /Saturday, December 5$/ });
    return s;
  }

  it('uses the handoff windows, asks availability with selfPickup, and holds and books it', async () => {
    const { urls, holds, bookings } = await toDates();
    // One call carries both the handoff and the delivery windows.
    expect(urls).toHaveLength(1);
    expect(new URL(urls[0], 'http://x').searchParams.get('selfPickup')).toBe(
      'true',
    );
    expect(screen.getByRole('heading', { name: '1. Pick-up' })).toBeTruthy();
    // The region is named for the first stop, never "Delivery".
    expect(screen.getByRole('region', { name: 'Pick-up dates' })).toBeTruthy();
    expect(screen.queryByRole('region', { name: 'Delivery dates' })).toBeNull();
    expect(screen.getByText('Pick-up at Amelia Library lot')).toBeTruthy();
    fireEvent.click(
      screen.getByRole('button', { name: /Saturday, December 5$/ }),
    );
    fireEvent.click(
      screen.getByRole('button', { name: 'Pick-up Sat Dec 5, 9–10 AM' }),
    );
    expect(screen.getByText('Pick-up Sat Dec 5 · 9–10 AM')).toBeTruthy();
    // the collection day uses the delivery schedule, not the handoff one
    fireEvent.click(
      screen.getByRole('button', { name: /Saturday, December 12$/ }),
    );
    fireEvent.click(
      screen.getByRole('button', { name: 'Collection Sat Dec 12, 1–4 PM' }),
    );
    fireEvent.click(screen.getByRole('button', { name: 'Hold these dates' }));
    await screen.findByRole('form', { name: 'Booking details' });
    expect(holds).toHaveLength(1);
    expect(holds[0]).toMatchObject({
      selfPickup: true,
      dropoffWindow: 'pickup-sat-am',
      pickupWindow: 'sat-pm',
    });
    expect(
      screen.getAllByText(/^Pick-up Sat Dec 5 · 9–10 AM/).length,
    ).toBeGreaterThan(0);

    await fillContactAndPay();
    await waitFor(() => expect(bookings).toHaveLength(1));
    expect(bookings[0]).toMatchObject({ selfPickup: true, holdId: 'h1' });
    expect(bookings[0]).not.toHaveProperty('dropoff');
    expect(bookings[0]).toHaveProperty('pickup');
  });
});

async function fillContactAndPay() {
  const form = within(screen.getByRole('form', { name: 'Booking details' }));
  fireEvent.input(form.getByLabelText('Full name'), {
    target: { value: 'Pat Lee' },
  });
  fireEvent.input(form.getByLabelText('Mobile phone'), {
    target: { value: '(513) 555-0142' },
  });
  fireEvent.input(form.getByLabelText('Email'), {
    target: { value: 'pat@example.com' },
  });
  fireEvent.click(form.getByLabelText('I agree to the rental terms'));
  fireEvent.click(form.getByRole('button', { name: 'Text me a code' }));
  const code = await form.findByLabelText('One-time code');
  fireEvent.input(code, { target: { value: '123456' } });
  fireEvent.click(form.getByRole('button', { name: 'Verify code' }));
  await form.findByText('Phone number verified for this hold.');
  fireEvent.click(screen.getByRole('button', { name: /Pay \$25 deposit/ }));
}

describe('self-pickup changed after dates were chosen', () => {
  it('drops a delivery selection when self-pickup is turned on, and holds a handoff window', async () => {
    const { holds } = stub(true);
    render(<App />);
    fireEvent.click(await screen.findByRole('switch', PICKUP_SWITCH));
    fireEvent.click(screen.getByRole('switch', RETURN_SWITCH));
    await pick(DROP, 'drop st');
    await pick(PICK, 'pick rd');
    fireEvent.click(await readyQuoteAction());
    fireEvent.click(
      await screen.findByRole('button', { name: /Saturday, December 5$/ }),
    );
    fireEvent.click(
      screen.getByRole('button', { name: 'Delivery Sat Dec 5, 1–4 PM' }),
    );
    expect(screen.getByText('Delivery Sat Dec 5 · 1–4 PM')).toBeTruthy();
    // back to the options, turn self-pickup on, and return to the dates
    fireEvent.click(screen.getByRole('button', { name: /Back/ }));
    fireEvent.click(await screen.findByRole('switch', PICKUP_SWITCH));
    // the new quote must land before the step action is enabled
    await waitFor(() =>
      expect(
        (
          screen.getByRole('button', {
            name: 'Pick your dates',
          }) as HTMLButtonElement
        ).disabled,
      ).toBe(false),
    );
    fireEvent.click(screen.getByRole('button', { name: 'Pick your dates' }));
    await screen.findByRole('heading', { name: '1. Pick-up' });
    expect(screen.queryByText(/Delivery Sat Dec 5/)).toBeNull();
    expect(
      (
        screen.getByRole('button', {
          name: 'Hold these dates',
        }) as HTMLButtonElement
      ).disabled,
    ).toBe(true);
    fireEvent.click(
      await screen.findByRole('button', { name: /Saturday, December 5$/ }),
    );
    fireEvent.click(
      screen.getByRole('button', { name: 'Pick-up Sat Dec 5, 9–10 AM' }),
    );
    fireEvent.click(
      screen.getByRole('button', { name: /Saturday, December 12$/ }),
    );
    fireEvent.click(
      screen.getByRole('button', { name: 'Collection Sat Dec 12, 1–4 PM' }),
    );
    fireEvent.click(screen.getByRole('button', { name: 'Hold these dates' }));
    await screen.findByRole('form', { name: 'Booking details' });
    expect(holds).toHaveLength(1);
    expect(holds[0]).toMatchObject({
      selfPickup: true,
      dropoffWindow: 'pickup-sat-am',
    });
  });

  it('holds and books with both stops self-service and no addresses', async () => {
    const { holds, bookings } = stub(true);
    render(<App />);
    fireEvent.click(await readyQuoteAction('Pick your dates'));
    fireEvent.click(
      await screen.findByRole('button', { name: /Saturday, December 5$/ }),
    );
    fireEvent.click(
      screen.getByRole('button', { name: 'Pick-up Sat Dec 5, 9–10 AM' }),
    );
    // self-return needs only the day
    fireEvent.click(
      screen.getByRole('button', { name: /Saturday, December 12$/ }),
    );
    fireEvent.click(screen.getByRole('button', { name: 'Hold these dates' }));
    await screen.findByRole('form', { name: 'Booking details' });
    expect(holds[0]).toMatchObject({
      selfPickup: true,
      selfReturn: true,
      dropoffWindow: 'pickup-sat-am',
      pickupWindow: 'return-1000',
    });
    await fillContactAndPay();
    await waitFor(() => expect(bookings).toHaveLength(1));
    expect(bookings[0]).toMatchObject({ selfPickup: true, selfReturn: true });
    expect(bookings[0]).not.toHaveProperty('dropoff');
    expect(bookings[0]).not.toHaveProperty('pickup');
  });
});
