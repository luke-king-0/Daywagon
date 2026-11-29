import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/preact';
import { App } from './App';
import { DatePicker, useDateSelection } from './DatePicker';
import type { AvailabilityDay, QuoteRequest } from './api';

vi.mock('./map', () => ({
  createMap: () => ({ setTrips() {}, fitToContent() {}, destroy() {} }),
}));

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status });

const NO_ADD_ONS = { bigTotes: 0, smallTotes: 0, dollies: 0 };

// 2026-12-03 (Thu) through 2026-12-27 (Sun). Saturdays have two windows, Sundays one, other days none.
function makeDays(
  over: Record<string, Partial<AvailabilityDay>> = {},
): AvailabilityDay[] {
  const out: AvailabilityDay[] = [];
  for (let i = 0; i < 25; i++) {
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
    out.push({
      date,
      windows,
      available: windows.length > 0,
      fits: true,
      pickupFits: true,
      ...over[date],
    });
  }
  return out;
}

function stub(opts: {
  days?: () => AvailabilityDay[];
  hold?: (body: Record<string, unknown>) => Response | Promise<Response>;
}) {
  const f = vi.fn((url: string, init?: RequestInit) => {
    if (url.startsWith('/api/availability'))
      return Promise.resolve(json({ days: (opts.days ?? makeDays)() }));
    if (url.startsWith('/api/holds/') && init?.method === 'DELETE')
      return Promise.resolve(new Response(null, { status: 204 }));
    if (url === '/api/holds')
      return Promise.resolve(
        opts.hold?.(JSON.parse(init!.body as string)) ??
          json({ holdId: 'h1', expiresAt: '2026-12-01T15:42:00Z' }, 201),
      );
    return Promise.reject(new Error(`unexpected ${url}`));
  });
  vi.stubGlobal('fetch', f);
  return f;
}

const holdBodies = (f: ReturnType<typeof stub>) =>
  f.mock.calls
    .filter(([u]) => u === '/api/holds')
    .map(([, init]) => JSON.parse(init!.body as string));
const releaseCalls = (f: ReturnType<typeof stub>) =>
  f.mock.calls.filter(([, init]) => init?.method === 'DELETE');
const availCalls = (f: ReturnType<typeof stub>) =>
  f.mock.calls.filter(([u]) => String(u).startsWith('/api/availability'));

// The dates step as the quote page wires it: the selection hook, the picker, and the hold action the sticky bar
// carries there.
function Harness(props: {
  plan: QuoteRequest['plan'];
  planDays: number;
  selfReturn: boolean;
}) {
  const sel = useDateSelection({
    plan: props.plan,
    planDays: props.planDays,
    selfReturn: props.selfReturn,
    addOns: NO_ADD_ONS,
    active: true,
    resetKey: '',
  });
  return (
    <>
      <DatePicker sel={sel} />
      <button
        type="button"
        disabled={!sel.canHold}
        onClick={() => void sel.submit()}
      >
        Hold these dates
      </button>
    </>
  );
}

function picker(over: { selfReturn?: boolean; planDays?: number } = {}) {
  return render(
    <Harness
      plan={over.planDays === 14 ? '2w' : '1w'}
      planDays={over.planDays ?? 7}
      selfReturn={over.selfReturn ?? false}
    />,
  );
}

const btn = (name: string) => screen.findByRole('button', { name });
const pickDropSat5 = async () =>
  fireEvent.click(await btn('Drop-off Sat Dec 5, 8–11 AM'));

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe('date picker', () => {
  it('asks for availability from today for the current packs and lists weekend days by week', async () => {
    const f = stub({});
    picker();
    await btn('Drop-off Sat Dec 5, 8–11 AM');
    const url = new URL(String(availCalls(f)[0][0]), 'http://x');
    expect(url.searchParams.get('bigTotes')).toBe('0');
    expect(url.searchParams.get('dollies')).toBe('0');
    const span =
      (Date.parse(url.searchParams.get('to')!) -
        Date.parse(url.searchParams.get('from')!)) /
      86_400_000;
    expect(span).toBe(61);
    expect(screen.getByText('Week of Nov 30')).toBeTruthy();
    expect(screen.getByText('Sat Dec 5')).toBeTruthy();
    expect(screen.getByText('Sun Dec 6')).toBeTruthy();
    expect(screen.queryByText('Mon Dec 7')).toBeNull();
    expect(
      screen.getByRole('button', { name: 'Drop-off Sat Dec 5, 1–4 PM' }),
    ).toBeTruthy();
  });

  it('disables booked drop-off days and labels them', async () => {
    stub({
      days: () => makeDays({ '2026-12-12': { available: false, fits: false } }),
    });
    picker();
    const booked = await btn('Drop-off Sat Dec 12, 8–11 AM');
    expect(booked.hasAttribute('disabled')).toBe(true);
    expect(
      screen
        .getByRole('button', { name: 'Drop-off Sat Dec 12, 1–4 PM' })
        .hasAttribute('disabled'),
    ).toBe(true);
    // Dec 12, and Sun Dec 27, which has no later day in the data to be picked up on
    expect(screen.getAllByText('Booked')).toHaveLength(2);
    expect(
      screen
        .getByRole('button', { name: 'Drop-off Sat Dec 5, 8–11 AM' })
        .hasAttribute('disabled'),
    ).toBe(false);
  });

  it('books a Sunday drop-off whose following Saturday does not fit', async () => {
    // Sun Dec 6's first pickup window is Sat Dec 12; it does not fit, so no pickup in the 7 days works.
    // Sat Dec 5 still has Sun Dec 6 to be picked up on.
    stub({
      days: () =>
        makeDays({
          '2026-12-12': { fits: false, pickupFits: false },
        }),
    });
    picker();
    const sun = await btn('Drop-off Sun Dec 6, 1–4 PM');
    expect(sun.hasAttribute('disabled')).toBe(true);
    expect(
      screen
        .getByRole('button', { name: 'Drop-off Sat Dec 5, 8–11 AM' })
        .hasAttribute('disabled'),
    ).toBe(false);
  });

  it('limits pickup days to the plan length', async () => {
    stub({});
    const { unmount } = picker();
    await pickDropSat5();
    // 1 week: Sun Dec 6 and Sat Dec 12 are in range, Sun Dec 13 is day 8
    expect(
      screen.getByRole('button', { name: 'Pickup Sun Dec 6, 1–4 PM' }),
    ).toBeTruthy();
    expect(
      screen.getByRole('button', { name: 'Pickup Sat Dec 12, 1–4 PM' }),
    ).toBeTruthy();
    expect(
      screen.queryByRole('button', { name: 'Pickup Sun Dec 13, 1–4 PM' }),
    ).toBeNull();
    unmount();
    picker({ planDays: 14 });
    await pickDropSat5();
    expect(
      screen.getByRole('button', { name: 'Pickup Sat Dec 19, 1–4 PM' }),
    ).toBeTruthy();
    expect(
      screen.queryByRole('button', { name: 'Pickup Sun Dec 20, 1–4 PM' }),
    ).toBeNull();
  });

  it('makes later pickups infeasible after a day that does not fit', async () => {
    stub({
      days: () =>
        makeDays({
          '2026-12-08': { fits: false, pickupFits: false },
          '2026-12-09': { pickupFits: false },
        }),
    });
    picker({ planDays: 14 });
    await pickDropSat5();
    const pickups = screen.getByRole('heading', { name: '2. Pickup day' })
      .nextElementSibling as HTMLElement;
    // before the gap
    expect(
      within(pickups)
        .getByRole('button', { name: 'Pickup Sun Dec 6, 1–4 PM' })
        .hasAttribute('disabled'),
    ).toBe(false);
    // the gap day itself is skipped, and everything after it is booked even though those days fit
    for (const name of [
      'Pickup Sat Dec 12, 8–11 AM',
      'Pickup Sun Dec 13, 1–4 PM',
      'Pickup Sat Dec 19, 1–4 PM',
    ]) {
      expect(
        within(pickups).getByRole('button', { name }).hasAttribute('disabled'),
      ).toBe(true);
    }
    expect(within(pickups).getAllByText('Booked')).toHaveLength(3);
  });

  it('explains when no pickup day fits', async () => {
    stub({
      days: () =>
        makeDays({ '2026-12-06': { fits: false, pickupFits: false } }),
    });
    picker();
    await pickDropSat5();
    // Sun Dec 6 does not fit, so no pickup in the 7 days works
    expect(
      screen.getByText(
        'No pickup days fit this plan. Try the 2-week plan or another drop-off day.',
      ),
    ).toBeTruthy();
  });

  it('marks the chosen window, shows the summary and holds the dates', async () => {
    vi.useFakeTimers({ toFake: ['Date'] });
    vi.setSystemTime(new Date('2026-12-01T15:12:00Z'));
    const f = stub({});
    picker();
    const hold = await btn('Hold these dates');
    expect(hold.hasAttribute('disabled')).toBe(true);
    await pickDropSat5();
    expect(
      screen
        .getByRole('button', { name: 'Drop-off Sat Dec 5, 8–11 AM' })
        .getAttribute('aria-pressed'),
    ).toBe('true');
    fireEvent.click(
      screen.getByRole('button', { name: 'Pickup Sat Dec 12, 1–4 PM' }),
    );
    expect(
      screen.getByText(
        'Drop-off Sat Dec 5, 8–11 AM · Pickup Sat Dec 12, 1–4 PM',
      ),
    ).toBeTruthy();
    fireEvent.click(hold);
    const status = await screen.findByRole('status');
    await waitFor(() =>
      expect(status.textContent).toBe('Held for 30 minutes (until 10:42 AM).'),
    );
    expect(screen.getByRole('timer').textContent).toBe('30:00 left');
    expect(holdBodies(f)).toEqual([
      {
        dropoffDate: '2026-12-05',
        dropoffWindow: 'sat-am',
        pickupDate: '2026-12-12',
        pickupWindow: 'sat-pm',
        plan: '1w',
        selfReturn: false,
        addOns: NO_ADD_ONS,
      },
    ]);
  });

  it('releases the hold on Change dates, and on unmount', async () => {
    const f = stub({});
    const { unmount } = picker();
    await pickDropSat5();
    fireEvent.click(
      screen.getByRole('button', { name: 'Pickup Sat Dec 12, 1–4 PM' }),
    );
    fireEvent.click(screen.getByRole('button', { name: 'Hold these dates' }));
    await screen.findByRole('timer');
    expect(releaseCalls(f)).toHaveLength(0);
    fireEvent.click(screen.getByRole('button', { name: 'Change dates' }));
    await waitFor(() => expect(releaseCalls(f)).toHaveLength(1));
    expect(releaseCalls(f)[0][0]).toBe('/api/holds/h1');

    await pickDropSat5();
    fireEvent.click(
      screen.getByRole('button', { name: 'Pickup Sat Dec 12, 1–4 PM' }),
    );
    fireEvent.click(screen.getByRole('button', { name: 'Hold these dates' }));
    await screen.findByRole('timer');
    // let the hold's passive effect run before the picker goes away
    await new Promise((r) => setTimeout(r, 50));
    unmount();
    await waitFor(() => expect(releaseCalls(f)).toHaveLength(2));
  });

  it('releases the hold when the plan changes, and ignores a failed release', async () => {
    const f = stub({});
    f.mockImplementation((url: string, init?: RequestInit) => {
      if (init?.method === 'DELETE') return Promise.reject(new Error('net'));
      if (url.startsWith('/api/availability'))
        return Promise.resolve(json({ days: makeDays() }));
      return Promise.resolve(
        json({ holdId: 'h1', expiresAt: '2026-12-01T15:42:00Z' }, 201),
      );
    });
    const { rerender } = render(
      <Harness plan="1w" planDays={7} selfReturn={false} />,
    );
    await pickDropSat5();
    fireEvent.click(
      screen.getByRole('button', { name: 'Pickup Sat Dec 12, 1–4 PM' }),
    );
    fireEvent.click(screen.getByRole('button', { name: 'Hold these dates' }));
    await screen.findByRole('timer');
    rerender(<Harness plan="2w" planDays={14} selfReturn={false} />);
    await waitFor(() => expect(releaseCalls(f)).toHaveLength(1));
    expect(screen.getByRole('timer')).toBeTruthy();
  });

  it('tells the customer when the hold expires and refetches', async () => {
    vi.useFakeTimers({ toFake: ['Date'] });
    vi.setSystemTime(new Date('2026-12-01T15:12:00Z'));
    const f = stub({});
    picker();
    await pickDropSat5();
    fireEvent.click(
      screen.getByRole('button', { name: 'Pickup Sat Dec 12, 1–4 PM' }),
    );
    fireEvent.click(screen.getByRole('button', { name: 'Hold these dates' }));
    await screen.findByRole('timer');
    expect(availCalls(f)).toHaveLength(1);
    vi.setSystemTime(new Date('2026-12-01T15:43:00Z'));
    expect(
      await screen.findByText(
        'Your hold expired. Pick your dates again.',
        {},
        { timeout: 3000 },
      ),
    ).toBeTruthy();
    expect(screen.queryByRole('timer')).toBeNull();
    await waitFor(() => expect(availCalls(f)).toHaveLength(2));
  });

  it('shows the taken message on 409, clears the selection and refetches', async () => {
    const f = stub({ hold: () => json({ error: 'sold_out' }, 409) });
    picker();
    await pickDropSat5();
    fireEvent.click(
      screen.getByRole('button', { name: 'Pickup Sat Dec 12, 1–4 PM' }),
    );
    fireEvent.click(screen.getByRole('button', { name: 'Hold these dates' }));
    await waitFor(() =>
      expect(screen.getByRole('status').textContent).toBe(
        'Those dates just got taken. Pick another day.',
      ),
    );
    await waitFor(() => expect(availCalls(f)).toHaveLength(2));
    expect(screen.queryByRole('heading', { name: '2. Pickup day' })).toBeNull();
    expect(
      (await btn('Drop-off Sat Dec 5, 8–11 AM')).getAttribute('aria-pressed'),
    ).toBe('false');
  });

  it('shows try-again on 503 and on a network failure, keeping the selection', async () => {
    let fail: 'busy' | 'net' = 'busy';
    stub({
      hold: () => {
        if (fail === 'net') throw new TypeError('network');
        return json({ error: 'hold_busy' }, 503);
      },
    });
    picker();
    await pickDropSat5();
    fireEvent.click(
      screen.getByRole('button', { name: 'Pickup Sat Dec 12, 1–4 PM' }),
    );
    const msg =
      "We couldn't hold those dates right now. Try again in a moment.";
    fireEvent.click(screen.getByRole('button', { name: 'Hold these dates' }));
    await waitFor(() =>
      expect(screen.getByRole('status').textContent).toBe(msg),
    );
    expect(
      screen
        .getByRole('button', { name: 'Pickup Sat Dec 12, 1–4 PM' })
        .getAttribute('aria-pressed'),
    ).toBe('true');
    fail = 'net';
    fireEvent.click(screen.getByRole('button', { name: 'Hold these dates' }));
    await waitFor(() =>
      expect(screen.getByRole('status').textContent).toBe(msg),
    );
  });

  it('with self-return asks for a return-by day', async () => {
    const f = stub({});
    picker({ selfReturn: true });
    await pickDropSat5();
    fireEvent.click(
      screen.getByRole('button', { name: 'Return by Sat Dec 12' }),
    );
    expect(
      screen.getByText('Drop-off Sat Dec 5, 8–11 AM · Return by Sat Dec 12'),
    ).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Hold these dates' }));
    await waitFor(() => expect(holdBodies(f)).toHaveLength(1));
    expect(holdBodies(f)[0]).toMatchObject({
      selfReturn: true,
      pickupDate: '2026-12-12',
      pickupWindow: 'sat-am',
    });
  });

  it('says so when open dates cannot be loaded, and retries', async () => {
    let ok = false;
    const f = vi.fn(() =>
      Promise.resolve(ok ? json({ days: makeDays() }) : json({}, 503)),
    );
    vi.stubGlobal('fetch', f);
    picker();
    expect((await screen.findByRole('alert')).textContent).toContain(
      "couldn't load open dates",
    );
    ok = true;
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
    await btn('Drop-off Sat Dec 5, 8–11 AM');
  });
});

describe('quote page dates', () => {
  const places = {
    d1: {
      placeId: 'd1',
      label: '10 Drop St, Batavia',
      lat: 39.07,
      lng: -84.17,
    },
  };
  const quote = (needsReview = false) => ({
    lines: [
      { code: 'base', label: 'Starter kit', amountCents: 13900, why: 'x' },
    ],
    trips: [],
    subtotalCents: 13900,
    taxCents: 973,
    totalCents: 14873,
    depositCents: 2500,
    dueLaterCents: 12373,
    needsReview,
    pricingVersion: 'v1',
  });

  function stubPage(needsReview = false) {
    const f = vi.fn((url: string) => {
      if (url === '/api/pricing') return Promise.resolve(json({}, 503));
      if (url === '/api/map-config') return Promise.resolve(json({}, 503));
      if (url.startsWith('/api/places/suggest'))
        return Promise.resolve(
          json({ suggestions: [{ placeId: 'd1', label: places.d1.label }] }),
        );
      if (url.startsWith('/api/places/'))
        return Promise.resolve(json(places.d1));
      if (url === '/api/quote')
        return Promise.resolve(json(quote(needsReview)));
      if (url.startsWith('/api/availability'))
        return Promise.resolve(json({ days: makeDays() }));
      return Promise.reject(new Error(`unexpected ${url}`));
    });
    vi.stubGlobal('fetch', f);
    return f;
  }

  async function quoted() {
    const label = "Drop-off address (where you're moving from)";
    fireEvent.input(screen.getByLabelText(label), {
      target: { value: 'drop' },
    });
    fireEvent.click(await screen.findByRole('option'));
    fireEvent.click(
      screen.getByRole('switch', { name: /I'll return it myself/ }),
    );
    await screen.findAllByText('$148.73');
  }

  const card = () => screen.getByRole('region', { name: 'Your price' });

  it('enables the CTA after a quote and opens the picker', async () => {
    const f = stubPage();
    render(<App />);
    expect(
      screen.queryByRole('button', { name: 'Pick delivery dates' }),
    ).toBeNull();
    await quoted();
    expect(card().textContent).not.toContain('Booking opens soon');
    expect(
      within(card()).queryByRole('button', { name: 'Pick delivery dates' }),
    ).toBeNull();
    const cta = screen.getByRole('button', { name: 'Pick delivery dates' });
    expect(cta.hasAttribute('disabled')).toBe(false);
    expect(screen.queryByRole('region', { name: 'Delivery dates' })).toBeNull();
    fireEvent.click(cta);
    expect(screen.getByRole('region', { name: 'Delivery dates' })).toBeTruthy();
    await btn('Drop-off Sat Dec 5, 8–11 AM');
    expect(availCalls(f as never)).toHaveLength(1);
  });

  it('labels the CTA for a quote that needs review', async () => {
    stubPage(true);
    render(<App />);
    await quoted();
    expect(
      screen.getByRole('button', { name: "Pick dates (we'll confirm)" }),
    ).toBeTruthy();
  });

  it('refetches availability and clears the selection when the packs change', async () => {
    const f = stubPage();
    render(<App />);
    await quoted();
    fireEvent.click(
      screen.getByRole('button', { name: 'Pick delivery dates' }),
    );
    await pickDropSat5();
    expect(
      screen
        .getByRole('button', { name: 'Drop-off Sat Dec 5, 8–11 AM' })
        .getAttribute('aria-pressed'),
    ).toBe('true');
    // packs are changed on the quote step, so go back to it and forward again
    fireEvent.click(screen.getByRole('button', { name: /Back/ }));
    fireEvent.click(
      await screen.findByRole('button', {
        name: /Add 10 big totes|Add 5 big totes/,
      }),
    );
    await screen.findAllByText('$148.73');
    fireEvent.click(
      await screen.findByRole('button', { name: 'Pick delivery dates' }),
    );
    await waitFor(() => expect(availCalls(f as never)).toHaveLength(2));
    const url = new URL(String(availCalls(f as never)[1][0]), 'http://x');
    expect(url.searchParams.get('bigTotes')).toBe('1');
    expect(
      (await btn('Drop-off Sat Dec 5, 8–11 AM')).getAttribute('aria-pressed'),
    ).toBe('false');
    expect(screen.queryByRole('heading', { name: '2. Return by' })).toBeNull();
  });
});
