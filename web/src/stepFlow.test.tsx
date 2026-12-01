import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/preact';
import { App } from './App';
import { resetTracking } from './api';
import { resetSource } from './source';
import { FALLBACK_PRICING } from './pricing';

vi.mock('./map', () => ({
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
const scrollTo = vi.fn();

// Every API call the flow makes. A booking error code makes /api/bookings answer 409 with it.
// A gate holds a response back until the test opens it, to act while a request is pending.
const gate = () => {
  let open!: () => void;
  const wait = new Promise<void>((r) => (open = r));
  return { wait, open };
};
type Gate = ReturnType<typeof gate>;

function stub(
  opts: {
    bookingError?: string;
    smsUpdatesAvailable?: boolean;
    holdExpiresAt?: string;
    gates?: Partial<Record<'avail' | 'hold' | 'booking', Gate>>;
  } = {},
) {
  const gates = opts.gates ?? {};
  const later = <T,>(g: Gate | undefined, r: T) =>
    g ? g.wait.then(() => r) : Promise.resolve(r);
  const calls: { url: string; method?: string }[] = [];
  const f = vi.fn((url: string, init?: RequestInit) => {
    calls.push({ url, method: init?.method });
    if (url === '/api/events')
      return Promise.resolve(new Response(null, { status: 204 }));
    if (url === '/api/pricing')
      return Promise.resolve(
        opts.smsUpdatesAvailable
          ? json({ ...FALLBACK_PRICING, smsUpdatesAvailable: true })
          : json({}, 503),
      );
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
      return later(gates.avail, json({ days: DAYS }));
    if (url === '/api/holds')
      return later(
        gates.hold,
        json(
          {
            holdId: 'h1',
            expiresAt: opts.holdExpiresAt ?? '2099-01-01T00:00:00Z',
          },
          201,
        ),
      );
    if (url.startsWith('/api/holds/'))
      return Promise.resolve(new Response(null, { status: 204 }));
    if (url === '/api/bookings')
      return later(
        gates.booking,
        opts.bookingError
          ? json({ error: opts.bookingError }, 409)
          : json(
              { bookingId: 'b1', checkoutUrl: 'https://pay.example/s' },
              201,
            ),
      );
    return Promise.reject(new Error(`unexpected ${url}`));
  });
  vi.stubGlobal('fetch', f);
  // Live getters, so the URL the app pushes is the one it reads back; only assign is faked.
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
    assign,
  });
  return { f, calls };
}

const releases = (calls: { url: string; method?: string }[]) =>
  calls.filter((c) => c.method === 'DELETE' && c.url === '/api/holds/h1');

const DROP = "Delivery address (where you're moving from)";
const PICK = "Collection address (where you're moving to)";

async function pick(label: string, typed: string) {
  fireEvent.input(screen.getByLabelText(label), { target: { value: typed } });
  fireEvent.click(await screen.findByRole('option'));
  await waitFor(() =>
    expect((screen.getByLabelText(label) as HTMLInputElement).value).not.toBe(
      typed,
    ),
  );
}

// The step's own primary buttons: the page and the sticky bar, not the landing sections' waitlist form.
const primary = () => [
  ...document.querySelectorAll('main button.cta, .sticky-bar button.cta'),
];
const step = () => new URLSearchParams(window.location.search).get('step');
const heading = (name: string | RegExp) =>
  screen.getByRole('heading', { name });

function nativeSteps() {
  const calls: {
    update: ViewTransitionUpdateCallback;
    finish: () => void;
    abort: () => void;
    skip: () => void;
  }[] = [];
  const start = vi.fn((update: ViewTransitionUpdateCallback) => {
    let resolve!: () => void;
    let reject!: (reason: unknown) => void;
    const finished = new Promise<void>((res, rej) => {
      resolve = res;
      reject = rej;
    });
    const skip = vi.fn();
    calls.push({
      update,
      finish: resolve,
      abort: () =>
        reject(new DOMException('Transition was skipped', 'AbortError')),
      skip,
    });
    return {
      ready: Promise.resolve(),
      updateCallbackDone: Promise.resolve(),
      finished,
      skipTransition: skip,
    };
  });
  Object.defineProperty(document, 'startViewTransition', {
    configurable: true,
    value: start,
  });
  return { start, calls };
}

async function toDates() {
  await pick(DROP, 'drop st');
  await pick(PICK, 'pick rd');
  fireEvent.click(
    await screen.findByRole('button', { name: 'Pick delivery dates' }),
  );
  await screen.findByRole('button', { name: /Saturday, December 5$/ });
}

function chooseDates() {
  fireEvent.click(
    screen.getByRole('button', { name: /Saturday, December 5$/ }),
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
}

// A retry after a partial attempt: re-open a collapsed drop-off so the choices start from the top.
function cleanChoices() {
  const change = screen.queryByRole('button', { name: 'Change delivery' });
  if (change) fireEvent.click(change);
}

async function toDetails() {
  await toDates();
  chooseDates();
  fireEvent.click(screen.getByRole('button', { name: 'Hold these dates' }));
  await screen.findByRole('form', { name: 'Booking details' });
}

const goBackInBrowser = async (expected: string | null) => {
  window.history.back();
  await waitFor(() => expect(step()).toBe(expected));
};

beforeEach(() => {
  vi.stubGlobal('scrollTo', scrollTo);
});

afterEach(async () => {
  cleanup();
  resetTracking();
  resetSource();
  sessionStorage.clear();
  assign.mockReset();
  scrollTo.mockReset();
  // unmount releases run on a later tick; let them land on this test's stub, not the next one's
  await new Promise((r) => setTimeout(r, 20));
  vi.unstubAllGlobals();
  Reflect.deleteProperty(document, 'startViewTransition');
  window.history.replaceState(null, '', '/');
});

function fillContact() {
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
}

describe('step flow', () => {
  it('commits the new heading and history in the native snapshot callback once', async () => {
    const animation = nativeSteps();
    stub();
    render(<App />);
    await pick(DROP, 'drop st');
    await pick(PICK, 'pick rd');
    const cta = await screen.findByRole('button', {
      name: 'Pick delivery dates',
    });
    fireEvent.click(cta);
    fireEvent.click(cta);
    expect(animation.start).toHaveBeenCalledTimes(1);
    expect(step()).toBeNull();
    expect(document.documentElement.dataset.bookingDirection).toBe('forward');

    act(() => {
      void animation.calls[0].update();
      expect(document.activeElement).toBe(heading('Pick your dates'));
      expect(step()).toBe('dates');
      animation.calls[0].finish();
    });
    await waitFor(() =>
      expect(document.documentElement.dataset.bookingDirection).toBeUndefined(),
    );

    fireEvent.click(screen.getByRole('button', { name: /Back/ }));
    await waitFor(() => expect(animation.start).toHaveBeenCalledTimes(2));
    expect(document.documentElement.dataset.bookingDirection).toBe('back');
    act(() => {
      void animation.calls[1].update();
      expect(document.activeElement).toBe(heading('Your price'));
      animation.calls[1].finish();
    });
    expect(step()).toBeNull();
  });

  it('clears the direction and still animates the next Back when a snapshot is aborted', async () => {
    const animation = nativeSteps();
    stub();
    render(<App />);
    await pick(DROP, 'drop st');
    await pick(PICK, 'pick rd');
    fireEvent.click(
      await screen.findByRole('button', { name: 'Pick delivery dates' }),
    );
    expect(document.documentElement.dataset.bookingDirection).toBe('forward');
    act(() => {
      void animation.calls[0].update();
      animation.calls[0].abort();
    });
    await waitFor(() =>
      expect(document.documentElement.dataset.bookingDirection).toBeUndefined(),
    );
    expect(heading('Pick your dates')).toBeTruthy();

    fireEvent.click(screen.getByRole('button', { name: /Back/ }));
    await waitFor(() => expect(animation.start).toHaveBeenCalledTimes(2));
    expect(document.documentElement.dataset.bookingDirection).toBe('back');
    act(() => {
      void animation.calls[1].update();
      animation.calls[1].finish();
    });
    expect(heading('Your price')).toBeTruthy();
  });

  it('skips a pending snapshot and clears the direction when the page unmounts', async () => {
    const animation = nativeSteps();
    stub();
    render(<App />);
    await pick(DROP, 'drop st');
    await pick(PICK, 'pick rd');
    fireEvent.click(
      await screen.findByRole('button', { name: 'Pick delivery dates' }),
    );
    expect(animation.start).toHaveBeenCalledOnce();
    expect(document.documentElement.dataset.bookingDirection).toBe('forward');
    cleanup();
    expect(animation.calls[0].skip).toHaveBeenCalledOnce();
    expect(document.documentElement.dataset.bookingDirection).toBeUndefined();
  });

  it('keeps browser Forward on dates when an earlier Back snapshot is still pending', async () => {
    stub();
    render(<App />);
    await toDates();
    const animation = nativeSteps();
    fireEvent.click(screen.getByRole('button', { name: /Back/ }));
    await waitFor(() => expect(animation.start).toHaveBeenCalledTimes(1));
    window.history.forward();
    await waitFor(() => expect(animation.calls[0].skip).toHaveBeenCalledOnce());
    act(() => {
      void animation.calls[0].update();
      animation.calls[0].finish();
    });
    expect(step()).toBe('dates');
    expect(heading('Pick your dates')).toBeTruthy();
  });

  it('does not redirect from details after browser Back requests an unfinished snapshot', async () => {
    const booking = gate();
    stub({ gates: { booking } });
    render(<App />);
    await toDetails();
    fillContact();
    fireEvent.click(screen.getByRole('button', { name: 'Pay $25 deposit' }));
    await screen.findByRole('button', { name: 'Starting checkout…' });
    const animation = nativeSteps();
    window.history.back();
    await waitFor(() => expect(animation.start).toHaveBeenCalledOnce());
    expect(screen.getByRole('form', { name: 'Booking details' })).toBeTruthy();
    await act(async () => booking.open());
    expect(assign).not.toHaveBeenCalled();
    act(() => {
      void animation.calls[0].update();
      animation.calls[0].finish();
    });
    expect(heading('Pick your dates')).toBeTruthy();
  });

  it('commits held details before the native snapshot callback returns', async () => {
    stub();
    render(<App />);
    await toDates();
    chooseDates();
    const animation = nativeSteps();
    fireEvent.click(screen.getByRole('button', { name: 'Hold these dates' }));
    await waitFor(() => expect(animation.start).toHaveBeenCalledOnce());
    expect(step()).toBe('dates');
    act(() => {
      void animation.calls[0].update();
      expect(
        screen.getByRole('form', { name: 'Booking details' }),
      ).toBeTruthy();
      expect(document.activeElement).toBe(heading('Your details'));
      expect(step()).toBe('details');
      animation.calls[0].finish();
    });
  });

  it('releases a hold that finishes during an unfinished Back snapshot', async () => {
    const hold = gate();
    const { calls } = stub({ gates: { hold } });
    render(<App />);
    await toDates();
    chooseDates();
    fireEvent.click(screen.getByRole('button', { name: 'Hold these dates' }));
    await screen.findByRole('button', { name: 'Holding…' });
    const animation = nativeSteps();
    window.history.back();
    await waitFor(() => expect(animation.start).toHaveBeenCalledOnce());
    await act(async () => hold.open());
    await waitFor(() => expect(releases(calls)).toHaveLength(1));
    act(() => {
      void animation.calls[0].update();
      animation.calls[0].finish();
    });
    expect(step()).toBeNull();
    expect(heading('Your price')).toBeTruthy();
  });

  it('opens the dates immediately with reduced motion even when native transitions exist', async () => {
    vi.stubGlobal('matchMedia', () => ({ matches: true }));
    const animation = nativeSteps();
    stub();
    render(<App />);
    await toDates();
    expect(animation.start).not.toHaveBeenCalled();
    expect(document.activeElement).toBe(heading('Pick your dates'));
  });

  it('shows the landing sections and one primary button on step 1', async () => {
    stub();
    render(<App />);
    await pick(DROP, 'drop st');
    await pick(PICK, 'pick rd');
    await screen.findByRole('button', { name: 'Pick delivery dates' });
    expect(primary()).toHaveLength(1);
    // once a quote is showing, the header's Get a quote button is gone; the section links stay
    expect(document.querySelector('.site-header .nav-quote')).toBeNull();
    expect(document.querySelector('.site-header .nav-extra')).toBeTruthy();
    expect(document.getElementById('how-it-works')).toBeTruthy();
    expect(screen.queryByText(/Step \d of 3/)).toBeNull();
  });

  it('pushes ?step=dates, shows progress and Back, hides the landing, and focuses the heading', async () => {
    window.history.replaceState(null, '', '/?utm_source=fb');
    stub();
    render(<App />);
    await toDates();
    expect(step()).toBe('dates');
    // other parameters survive
    expect(window.location.search).toContain('utm_source=fb');
    expect(screen.getByText('Step 2 of 3 · Dates')).toBeTruthy();
    expect(screen.getByRole('button', { name: /Back/ })).toBeTruthy();
    expect(document.getElementById('how-it-works')).toBeNull();
    expect(document.activeElement).toBe(heading('Pick your dates'));
    expect(scrollTo).toHaveBeenCalledWith(0, 0);
  });

  it('has one primary button on step 2: Hold these dates, disabled and explained until both days are chosen', async () => {
    stub();
    render(<App />);
    await toDates();
    expect(primary()).toHaveLength(1);
    expect(document.querySelector('.site-header .nav-quote')).toBeNull();
    const hold = screen.getByRole('button', {
      name: 'Hold these dates',
    }) as HTMLButtonElement;
    expect(hold.disabled).toBe(true);
    const help = document.getElementById(
      hold.getAttribute('aria-describedby')!,
    )!;
    expect(help.textContent).toBe('Pick a delivery day to hold your dates.');
    fireEvent.click(
      screen.getByRole('button', { name: /Saturday, December 5$/ }),
    );
    fireEvent.click(
      screen.getByRole('button', { name: 'Delivery Sat Dec 5, 8–11 AM' }),
    );
    expect(hold.disabled).toBe(true);
    expect(help.textContent).toBe('Pick a collection day to hold your dates.');
    fireEvent.click(
      screen.getByRole('button', { name: /Saturday, December 12$/ }),
    );
    fireEvent.click(
      screen.getByRole('button', { name: 'Collection Sat Dec 12, 1–4 PM' }),
    );
    expect(hold.disabled).toBe(false);
    expect(hold.hasAttribute('aria-describedby')).toBe(false);
  });

  it('holds the dates from the bar and moves to step 3 with one primary button', async () => {
    const { calls } = stub();
    render(<App />);
    await toDetails();
    expect(calls.filter((c) => c.url === '/api/holds')).toHaveLength(1);
    expect(step()).toBe('details');
    expect(screen.getByText('Step 3 of 3 · Your details')).toBeTruthy();
    await waitFor(() =>
      expect(document.activeElement).toBe(heading('Your details')),
    );
    expect(primary()).toHaveLength(1);
    expect(primary()[0].textContent).toBe('Pay $25 deposit');
    // the header's green Get a quote link is not a second primary button here
    expect(document.querySelector('.site-header .nav-quote')).toBeNull();
    // the button is outside the form and tied to it by the form attribute
    const form = screen.getByRole('form', { name: 'Booking details' });
    expect(form.contains(primary()[0])).toBe(false);
    expect(primary()[0].getAttribute('form')).toBe(form.id);
    expect(screen.getByText(/Held until \d{1,2}:\d{2} [AP]M/)).toBeTruthy();
  });

  it('submits the booking from the sticky bar', async () => {
    const { calls } = stub();
    render(<App />);
    await toDetails();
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
    fireEvent.click(screen.getByRole('button', { name: 'Pay $25 deposit' }));
    await waitFor(() =>
      expect(assign).toHaveBeenCalledWith('https://pay.example/s'),
    );
    expect(calls.filter((c) => c.url === '/api/bookings')).toHaveLength(1);
    await waitFor(() =>
      expect(
        (
          screen.getByRole('button', {
            name: 'Starting checkout…',
          }) as HTMLButtonElement
        ).disabled,
      ).toBe(true),
    );
  });

  it('keeps the hold when going back from details to dates, and forward works', async () => {
    const { calls } = stub();
    render(<App />);
    await toDetails();
    await goBackInBrowser('dates');
    expect(screen.getByText('Step 2 of 3 · Dates')).toBeTruthy();
    // still held: the timer and Change dates show, and the bar offers to continue
    expect(screen.getByText(/Held until \d{1,2}:\d{2} [AP]M/)).toBeTruthy();
    expect(screen.getByRole('button', { name: 'Change dates' })).toBeTruthy();
    expect(primary()).toHaveLength(1);
    expect(primary()[0].textContent).toBe('Continue to details');
    expect(releases(calls)).toHaveLength(0);

    window.history.forward();
    await screen.findByRole('form', { name: 'Booking details' });
    expect(step()).toBe('details');
    expect(releases(calls)).toHaveLength(0);
  });

  it('keeps the typed details and the terms tick across Back and return, and clears them on the quote step', async () => {
    stub();
    render(<App />);
    await toDetails();
    const fill = () => {
      const form = within(
        screen.getByRole('form', { name: 'Booking details' }),
      );
      fireEvent.input(form.getByLabelText('Full name'), {
        target: { value: 'Pat Lee' },
      });
      fireEvent.input(form.getByLabelText('Mobile phone'), {
        target: { value: '5135550142' },
      });
      fireEvent.input(form.getByLabelText('Notes (optional)'), {
        target: { value: 'Gate code 42' },
      });
      fireEvent.click(form.getByLabelText('I agree to the rental terms'));
    };
    fill();
    await goBackInBrowser('dates');
    window.history.forward();
    await screen.findByRole('form', { name: 'Booking details' });
    const val = (l: string) =>
      (screen.getByLabelText(l) as HTMLInputElement).value;
    expect(val('Full name')).toBe('Pat Lee');
    expect(val('Mobile phone')).toBe('5135550142');
    expect(val('Notes (optional)')).toBe('Gate code 42');
    expect(
      (screen.getByLabelText('I agree to the rental terms') as HTMLInputElement)
        .checked,
    ).toBe(true);

    // abandoning the quote clears them
    await goBackInBrowser('dates');
    await goBackInBrowser(null);
    await screen.findByRole('button', { name: 'Pick delivery dates' });
    window.history.forward();
    await screen.findByRole('button', { name: /Saturday, December 5$/ });
    // the list is refetched on re-entry, so retry until the fresh one is there
    await waitFor(() => {
      cleanChoices();
      chooseDates();
    });
    fireEvent.click(screen.getByRole('button', { name: 'Hold these dates' }));
    await screen.findByRole('form', { name: 'Booking details' });
    expect(val('Full name')).toBe('');
    expect(
      (screen.getByLabelText('I agree to the rental terms') as HTMLInputElement)
        .checked,
    ).toBe(false);
  });

  it('goes back from dates to the quote with its state intact, releasing a live hold', async () => {
    const { calls } = stub();
    render(<App />);
    await toDetails();
    await goBackInBrowser('dates');
    await goBackInBrowser(null);
    await screen.findByRole('button', { name: 'Pick delivery dates' });
    expect(document.getElementById('how-it-works')).toBeTruthy();
    // the addresses come back collapsed, as summary rows
    expect(
      [...document.querySelectorAll('.addr-value')].map((e) => e.textContent),
    ).toEqual([PLACES.d1.label, PLACES.p1.label]);
    // the quote step's heading is now "Your price"
    await waitFor(() =>
      expect(document.activeElement).toBe(heading('Your price')),
    );
    await waitFor(() => expect(releases(calls)).toHaveLength(1));
    // forward to the dates shows a fresh selection, not the old hold
    window.history.forward();
    await screen.findByRole('button', { name: 'Hold these dates' });
    expect(
      (
        await screen.findByRole('button', {
          name: /Saturday, December 5$/,
        })
      ).getAttribute('aria-pressed'),
    ).toBe('false');
  });

  it('the Back control steps back like the browser button', async () => {
    const { calls } = stub();
    render(<App />);
    await toDetails();
    fireEvent.click(screen.getByRole('button', { name: /Back/ }));
    await waitFor(() => expect(step()).toBe('dates'));
    expect(releases(calls)).toHaveLength(0);
    fireEvent.click(screen.getByRole('button', { name: /Back/ }));
    await waitFor(() => expect(step()).toBeNull());
    await waitFor(() => expect(releases(calls)).toHaveLength(1));
    expect(
      screen.getByRole('button', { name: 'Pick delivery dates' }),
    ).toBeTruthy();
  });

  it('falls back to step 1 for ?step without a quote, keeping other parameters and explaining the restart', async () => {
    window.history.replaceState(null, '', '/?step=details&utm_source=fb');
    stub();
    render(<App />);
    expect(document.getElementById('how-it-works')).toBeTruthy();
    expect(screen.queryByText(/Step \d of 3/)).toBeNull();
    expect(
      screen.getByText(/Your quote stays in the tab where you started/),
    ).toBeTruthy();
    await waitFor(() => expect(step()).toBeNull());
    expect(window.location.search).toBe('?utm_source=fb');
  });

  it('keeps the quote when ?step=dates is reopened with persisted sessionStorage state', async () => {
    const first = stub();
    const view = render(<App />);
    await toDates();
    expect(first.calls.filter((c) => c.url === '/api/quote')).toHaveLength(1);
    view.unmount();

    // Simulate reload / duplicated tab with ?step=dates and the same sessionStorage.
    window.history.replaceState(null, '', '/?step=dates');
    const second = stub();
    render(<App />);
    expect(await screen.findByText('Step 2 of 3 · Dates')).toBeTruthy();
    await screen.findByRole('button', { name: /Saturday, December 5$/ });
    expect(step()).toBe('dates');
    expect(screen.getByText('$157.00')).toBeTruthy();
    // No redundant paid /api/quote call on restore.
    expect(second.calls.filter((c) => c.url === '/api/quote')).toHaveLength(0);
    // Back returns to step 1 with addresses intact.
    fireEvent.click(screen.getByRole('button', { name: /Back/ }));
    await screen.findByRole('button', { name: 'Pick delivery dates' });
    expect(
      [...document.querySelectorAll('.addr-value')].map((e) => e.textContent),
    ).toEqual([PLACES.d1.label, PLACES.p1.label]);
  });

  it('starts a fresh quote from the booking header without reusing saved addresses', async () => {
    stub();
    const view = render(<App />);
    await toDetails();
    expect(sessionStorage.getItem('rb.quote.v1')).toContain('Drop St');
    const home = screen
      .getByRole('link', { name: 'Home' })
      .getAttribute('href');
    expect(home).toBe('/?home=1');
    view.unmount();
    window.history.replaceState(null, '', home!);
    const next = stub();
    render(<App />);
    await waitFor(() => expect(window.location.search).toBe(''));
    expect(sessionStorage.getItem('rb.quote.v1')).toBeNull();
    expect(screen.queryByText(PLACES.d1.label)).toBeNull();
    expect(screen.queryByRole('form', { name: 'Booking details' })).toBeNull();
    expect(next.calls.filter((c) => c.url === '/api/quote')).toHaveLength(0);
  });

  it.each([false, true])(
    'keeps SMS updates optional and sends consent only if checked (%s)',
    async (optIn) => {
      vi.stubGlobal('location', { ...window.location, assign });
      const { f } = stub({ smsUpdatesAvailable: true });
      render(<App />);
      await toDetails();
      fillContact();
      const sms = screen.getByRole<HTMLInputElement>('checkbox', {
        name: /Send me ReadyBorrow/,
      });
      expect(sms.checked).toBe(false);
      if (optIn) fireEvent.click(sms);
      fireEvent.click(screen.getByRole('button', { name: 'Pay $25 deposit' }));
      await waitFor(() => expect(assign).toHaveBeenCalled());
      const body = f.mock.calls.find(([url]) => url === '/api/bookings')?.[1]
        ?.body;
      expect(JSON.parse(String(body)).smsUpdates).toBe(
        optIn ? true : undefined,
      );
    },
  );

  it('forgets the saved quote and its street addresses once the page leaves for checkout', async () => {
    vi.stubGlobal('location', { ...window.location, assign });
    stub();
    render(<App />);
    await toDetails();
    expect(sessionStorage.getItem('rb.quote.v1')).toContain('Drop St');
    fillContact();
    fireEvent.click(screen.getByRole('button', { name: 'Pay $25 deposit' }));
    await waitFor(() =>
      expect(assign).toHaveBeenCalledWith('https://pay.example/s'),
    );
    expect(sessionStorage.getItem('rb.quote.v1')).toBeNull();
  });

  it('returns to the dates with a notice when the booking finds the hold gone', async () => {
    stub({ bookingError: 'hold_expired' });
    render(<App />);
    await toDetails();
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
    fireEvent.click(screen.getByRole('button', { name: 'Pay $25 deposit' }));
    expect(
      (await screen.findAllByText('Your hold ran out. Pick your dates again.'))
        .length,
    ).toBeGreaterThan(0);
    await waitFor(() => expect(step()).toBe('dates'));
    expect(screen.getByText('Step 2 of 3 · Dates')).toBeTruthy();
    expect(
      (
        screen.getByRole('button', {
          name: 'Hold these dates',
        }) as HTMLButtonElement
      ).disabled,
    ).toBe(true);
    // the details entry was stepped over, not duplicated: one Back reaches the quote
    fireEvent.click(screen.getByRole('button', { name: /Back/ }));
    await waitFor(() => expect(step()).toBeNull());
    await screen.findByRole('button', { name: 'Pick delivery dates' });
  });

  it('releases a hold that lands after the customer went back to the quote', async () => {
    const hold = gate();
    const { calls } = stub({ gates: { hold } });
    render(<App />);
    await toDates();
    chooseDates();
    fireEvent.click(screen.getByRole('button', { name: 'Hold these dates' }));
    await screen.findByRole('button', { name: 'Holding…' });
    fireEvent.click(screen.getByRole('button', { name: /Back/ }));
    await waitFor(() => expect(step()).toBeNull());
    await screen.findByRole('button', { name: 'Pick delivery dates' });
    hold.open();
    await waitFor(() => expect(releases(calls)).toHaveLength(1));
    // not pulled forward to the details
    expect(step()).toBeNull();
    expect(screen.queryByRole('form', { name: 'Booking details' })).toBeNull();
  });

  it('keeps what was typed while the booking request was pending when terms_changed comes back', async () => {
    const booking = gate();
    stub({ bookingError: 'terms_changed', gates: { booking } });
    render(<App />);
    await toDetails();
    fillContact();
    fireEvent.click(screen.getByRole('button', { name: 'Pay $25 deposit' }));
    await screen.findByRole('button', { name: 'Starting checkout…' });
    fireEvent.input(screen.getByLabelText('Notes (optional)'), {
      target: { value: 'typed meanwhile' },
    });
    booking.open();
    await screen.findByText(/rental terms have changed/);
    expect(
      (screen.getByLabelText('Notes (optional)') as HTMLInputElement).value,
    ).toBe('typed meanwhile');
    expect((screen.getByLabelText('Full name') as HTMLInputElement).value).toBe(
      'Pat Lee',
    );
  });

  it('shows Loading dates until fresh availability lands when the step is re-entered', async () => {
    const gates: Parameters<typeof stub>[0] = { gates: {} };
    stub(gates);
    render(<App />);
    await toDates();
    fireEvent.click(screen.getByRole('button', { name: /Back/ }));
    await screen.findByRole('button', { name: 'Pick delivery dates' });
    const avail = gate();
    gates.gates!.avail = avail;
    fireEvent.click(
      screen.getByRole('button', { name: 'Pick delivery dates' }),
    );
    await screen.findByText('Loading dates…');
    expect(
      screen.queryByRole('button', { name: /Saturday, December 5$/ }),
    ).toBeNull();
    avail.open();
    await screen.findByRole('button', { name: /Saturday, December 5$/ });
  });

  it('leaves the state alone when an in-page #anchor is followed on step 1', async () => {
    stub();
    render(<App />);
    await pick(DROP, 'drop st');
    await pick(PICK, 'pick rd');
    await screen.findByRole('button', { name: 'Pick delivery dates' });
    window.history.pushState(null, '', '/#faq');
    window.dispatchEvent(new PopStateEvent('popstate'));
    expect(document.querySelector('.addr-value')?.textContent).toBe(
      PLACES.d1.label,
    );
    expect(
      screen.getByRole('button', { name: 'Pick delivery dates' }),
    ).toBeTruthy();
  });
});

describe('step flow, races and fallbacks', () => {
  it('disables Back while the booking is sent, and never redirects from a page the customer left', async () => {
    const booking = gate();
    const { calls } = stub({ gates: { booking } });
    render(<App />);
    await toDetails();
    fillContact();
    fireEvent.click(screen.getByRole('button', { name: 'Pay $25 deposit' }));
    await waitFor(() =>
      expect(calls.filter((c) => c.url === '/api/bookings')).toHaveLength(1),
    );
    const back = screen.getByRole('button', { name: /Back/ });
    expect((back as HTMLButtonElement).disabled).toBe(true);
    // the browser's back button still works; the late booking must not redirect
    await goBackInBrowser('dates');
    await screen.findByRole('heading', { name: 'Pick your dates' });
    booking.open();
    await new Promise((r) => setTimeout(r, 50));
    expect(assign).not.toHaveBeenCalled();
    expect(step()).toBe('dates');
  });

  it('releases a hold that lands after leaving to the quote and coming back to the dates', async () => {
    const hold = gate();
    const { calls } = stub({ gates: { hold } });
    render(<App />);
    await toDates();
    chooseDates();
    fireEvent.click(screen.getByRole('button', { name: 'Hold these dates' }));
    await screen.findByRole('button', { name: 'Holding…' });
    fireEvent.click(screen.getByRole('button', { name: /Back/ }));
    await waitFor(() => expect(step()).toBeNull());
    fireEvent.click(
      await screen.findByRole('button', { name: 'Pick delivery dates' }),
    );
    await screen.findByRole('button', { name: /Saturday, December 5$/ });
    hold.open();
    await waitFor(() => expect(releases(calls)).toHaveLength(1));
    // still on the dates, with no hold attached and no jump to the details
    expect(step()).toBe('dates');
    expect(screen.queryByRole('form', { name: 'Booking details' })).toBeNull();
    expect(screen.queryByText(/^Held until /)).toBeNull();
  });

  it('forward onto ?step=details after the hold was released lands on the dates', async () => {
    stub();
    render(<App />);
    await toDetails();
    await goBackInBrowser('dates');
    await goBackInBrowser(null);
    window.history.forward();
    await waitFor(() => expect(step()).toBe('dates'));
    window.history.forward();
    await screen.findByRole('button', { name: /Saturday, December 5$/ });
    await waitFor(() => expect(step()).toBe('dates'));
    expect(screen.queryByRole('form', { name: 'Booking details' })).toBeNull();
  });

  it('Back on an entry the app did not push replaces the step instead of calling history.back()', async () => {
    stub();
    render(<App />);
    await toDates();
    window.history.replaceState(null, '', '/?step=dates');
    const back = vi.spyOn(window.history, 'back');
    fireEvent.click(screen.getByRole('button', { name: /Back/ }));
    await screen.findByRole('button', { name: 'Pick delivery dates' });
    expect(back).not.toHaveBeenCalled();
    expect(step()).toBeNull();
    back.mockRestore();
  });

  it('replaces the details with the dates, not history.back(), when the hold is lost on an entry the app did not push', async () => {
    stub({ bookingError: 'hold_expired' });
    render(<App />);
    await toDetails();
    window.history.replaceState(null, '', '/?step=details');
    const back = vi.spyOn(window.history, 'back');
    fillContact();
    fireEvent.click(screen.getByRole('button', { name: /Pay \$25 deposit/ }));
    await screen.findByText('Your hold ran out. Pick your dates again.');
    await waitFor(() => expect(step()).toBe('dates'));
    expect(back).not.toHaveBeenCalled();
    back.mockRestore();
  });

  it('goes back to the dates with the expiry notice when the hold runs out on the clock', async () => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval'] });
    try {
      vi.setSystemTime(new Date('2026-12-01T15:12:00Z'));
      stub({ holdExpiresAt: '2026-12-01T15:42:00Z' });
      render(<App />);
      await toDetails();
      expect(step()).toBe('details');
      await act(() => {
        vi.setSystemTime(new Date('2026-12-01T15:43:00Z'));
      });
      await act(async () => {
        await vi.advanceTimersByTimeAsync(2000);
      });
      expect(
        await screen.findByText('Your hold ran out. Pick your dates again.'),
      ).toBeTruthy();
      await waitFor(() => expect(step()).toBe('dates'));
      expect(
        screen.queryByRole('form', { name: 'Booking details' }),
      ).toBeNull();
    } finally {
      vi.useRealTimers();
    }
  });
});
