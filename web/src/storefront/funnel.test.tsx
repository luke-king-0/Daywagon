import { readyQuoteAction } from './test-quote-action';
import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/preact';
import { App } from '../App';
import { resetTracking, track } from '../api';
import { TERMS_VERSION } from './pricing';
import { resetSource } from '../source';

vi.mock('../shared/map', () => ({
  createMap: () => ({ setTrips() {}, fitToContent() {}, destroy() {} }),
}));

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status });

const QUOTE = {
  lines: [],
  trips: [],
  subtotalCents: 15700,
  taxCents: 0,
  totalCents: 15700,
  depositCents: 2500,
  dueLaterCents: 13200,
  needsReview: false,
  pricingModel: 'visit-zones',
  pricingVersion: 'v1',
};

const DAYS = Array.from({ length: 25 }, (_, i) => {
  const date = `2026-12-${String(3 + i).padStart(2, '0')}`;
  const sat = new Date(`${date}T12:00:00Z`).getUTCDay() === 6;
  return {
    date,
    windows: sat
      ? [
          { id: 'sat-am', label: 'Sat 8–11 AM' },
          { id: 'sat-pm', label: 'Sat 1–4 PM' },
        ]
      : [],
    available: sat,
    fits: true,
    pickupFits: true,
  };
});

const PLACES: Record<string, { label: string; lat: number; lng: number }> = {
  d1: { label: '10 Drop St, Batavia', lat: 39.07, lng: -84.17 },
  p1: { label: '20 Pick Rd, Mt Orab', lat: 39.02, lng: -83.92 },
};

const assign = vi.fn();

// Every API call the booking flow makes, in order, with events kept apart. failEvents makes /api/events reject.
function stub(opts: { failEvents?: boolean } = {}) {
  const calls: { url: string; body?: Record<string, unknown> }[] = [];
  const f = vi.fn((url: string, init?: RequestInit) => {
    const body = init?.body ? JSON.parse(init.body as string) : undefined;
    calls.push({ url, body });
    if (url === '/api/events') {
      return opts.failEvents
        ? Promise.reject(new TypeError('Failed to fetch'))
        : Promise.resolve(new Response(null, { status: 204 }));
    }
    if (url === '/api/pricing') return Promise.resolve(json({}, 503));
    if (url === '/api/map-config') return Promise.resolve(json({}, 503));
    if (url.startsWith('/api/places/suggest')) {
      const q = new URL(url, 'http://x').searchParams.get('q') ?? '';
      const id = q.startsWith('pick') ? 'p1' : 'd1';
      return Promise.resolve(
        json({ suggestions: [{ placeId: id, label: PLACES[id].label }] }),
      );
    }
    if (url.startsWith('/api/places/')) {
      const id = url.slice('/api/places/'.length);
      return Promise.resolve(json({ placeId: id, ...PLACES[id] }));
    }
    if (url === '/api/quote') return Promise.resolve(json(QUOTE));
    if (url.startsWith('/api/availability'))
      return Promise.resolve(json({ days: DAYS }));
    if (url === '/api/holds')
      return Promise.resolve(
        json({ holdId: 'h1', expiresAt: '2099-01-01T00:00:00Z' }, 201),
      );
    if (url.startsWith('/api/holds/'))
      return Promise.resolve(new Response(null, { status: 204 }));
    if (url.startsWith('/api/bookings/holds/') && url.endsWith('/send-code'))
      return Promise.resolve(
        json({ challengeId: 'ch-1', expiresIn: 600, resendAfter: 30 }, 202),
      );
    if (url.startsWith('/api/bookings/holds/') && url.endsWith('/verify-code'))
      return Promise.resolve(new Response(null, { status: 204 }));
    if (url === '/api/bookings')
      return Promise.resolve(
        json({ bookingId: 'b1', checkoutUrl: 'https://pay.example/s' }, 201),
      );
    return Promise.reject(new Error(`unexpected ${url}`));
  });
  vi.stubGlobal('fetch', f);
  vi.stubGlobal('location', { ...window.location, assign });
  return { f, calls };
}

const names = (calls: { url: string; body?: Record<string, unknown> }[]) =>
  calls.filter((c) => c.url === '/api/events').map((c) => c.body?.name);

async function pick(label: string, typed: string) {
  fireEvent.input(screen.getByLabelText(label), { target: { value: typed } });
  fireEvent.click(await screen.findByRole('option'));
  await waitFor(() =>
    expect((screen.getByLabelText(label) as HTMLInputElement).value).not.toBe(
      typed,
    ),
  );
}

// From the landing page to the pay button on the details step.
async function reachForm() {
  await pick("Delivery address (where you're moving from)", 'drop st');
  await pick("Collection address (where you're moving to)", 'pick rd');
  // the sticky bar carries the step's one action
  fireEvent.click(await readyQuoteAction());
  fireEvent.click(
    await screen.findByRole('button', { name: /Saturday, December 5$/ }),
  );
  fireEvent.click(
    screen.getByRole('button', { name: 'Delivery Sat Dec 5, 8–11 AM' }),
  );
  fireEvent.click(
    screen.getByRole('button', { name: /Saturday, December 12$/ }),
  );
  fireEvent.click(
    screen.getByRole('button', { name: 'Collection Sat Dec 12, 1–4 PM' }),
  );
  fireEvent.click(screen.getByRole('button', { name: 'Hold these dates' }));
  await screen.findByRole('form', { name: 'Booking details' });
}

async function pay() {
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

function setReferrer(value: string) {
  Object.defineProperty(document, 'referrer', { value, configurable: true });
}

afterEach(() => {
  cleanup();
  resetTracking();
  resetSource();
  sessionStorage.clear();
  setReferrer('');
  assign.mockReset();
  vi.unstubAllGlobals();
  window.history.replaceState(null, '', '/');
});

describe('funnel events', () => {
  it('fires each step once, in order, ending with checkout_started', async () => {
    const { calls } = stub();
    render(<App />);
    await reachForm();
    await pay();
    await waitFor(() => expect(assign).toHaveBeenCalled());
    expect(names(calls)).toEqual([
      'page_view',
      'quote_shown',
      'dates_opened',
      'hold_created',
      'booking_form_opened',
      'checkout_started',
    ]);
    const checkout = calls.findIndex(
      (c) => c.body?.name === 'checkout_started',
    );
    const booking = calls.findIndex((c) => c.url === '/api/bookings');
    expect(checkout).toBeGreaterThan(booking);
  });

  it('sends events with keepalive and only the name', async () => {
    const { f } = stub();
    render(<App />);
    const [, init] = f.mock.calls.find(([u]) => u === '/api/events')!;
    expect(init?.method).toBe('POST');
    expect(init?.keepalive).toBe(true);
    expect(JSON.parse(init?.body as string)).toEqual({ name: 'page_view' });
  });

  it('counts a repeated step once per page load', () => {
    const { calls } = stub();
    track('dates_opened');
    track('dates_opened');
    track('quote_shown');
    track('dates_opened');
    expect(names(calls)).toEqual(['dates_opened', 'quote_shown']);
  });

  it('keeps working when every event fails', async () => {
    const { f, calls } = stub({ failEvents: true });
    render(<App />);
    await reachForm();
    await pay();
    await waitFor(() =>
      expect(assign).toHaveBeenCalledWith('https://pay.example/s'),
    );
    expect(names(calls).length).toBeGreaterThan(3);
    expect(f).toHaveBeenCalled();
  });

  it('keeps working when fetch throws synchronously', () => {
    vi.stubGlobal('fetch', () => {
      throw new Error('no fetch');
    });
    expect(() => track('page_view')).not.toThrow();
  });
});

describe('source forwarding', () => {
  it('sends the first touch with the quote and the booking', async () => {
    window.history.replaceState(
      null,
      '',
      '/?utm_source=fb&utm_medium=social&utm_campaign=spring',
    );
    setReferrer('https://news.example.com/story');
    const { calls } = stub();
    render(<App />);
    await reachForm();
    await pay();
    await waitFor(() => expect(assign).toHaveBeenCalled());
    const source = {
      utmSource: 'fb',
      utmMedium: 'social',
      utmCampaign: 'spring',
      referrer: 'news.example.com',
    };
    expect(calls.find((c) => c.url === '/api/quote')?.body?.source).toEqual(
      source,
    );
    const booking = calls.find((c) => c.url === '/api/bookings')?.body;
    expect(booking?.source).toEqual(source);
    expect(booking?.agreedTerms).toBe(true);
    expect(booking?.termsVersion).toBe(TERMS_VERSION);
  });

  it('omits source for a direct visit or our own referrer', async () => {
    setReferrer(`${window.location.origin}/?page=terms`);
    const { calls } = stub();
    render(<App />);
    await reachForm();
    await pay();
    await waitFor(() => expect(assign).toHaveBeenCalled());
    expect(calls.find((c) => c.url === '/api/quote')?.body).not.toHaveProperty(
      'source',
    );
    expect(
      calls.find((c) => c.url === '/api/bookings')?.body,
    ).not.toHaveProperty('source');
  });
});
