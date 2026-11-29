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

import type { Quote } from './api';

vi.mock('./map', () => ({
  createMap: () => ({ setTrips() {}, fitToContent() {}, destroy() {} }),
}));

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status });

const places: Record<
  string,
  { placeId: string; label: string; lat: number; lng: number }
> = {
  d1: { placeId: 'd1', label: '10 Drop St, Batavia', lat: 39.07, lng: -84.17 },
  p1: { placeId: 'p1', label: '20 Pick Rd, Mt Orab', lat: 39.02, lng: -83.92 },
};

function makeQuote(over: Partial<Quote> = {}): Quote {
  return {
    lines: [
      {
        code: 'base',
        label: 'Starter kit (20 big + 5 small totes, dolly)',
        amountCents: 13900,
        why: 'Includes delivery within the free miles',
      },
      {
        code: 'pickup_distance',
        label: 'Pickup distance fee',
        amountCents: 1800,
        why: 'Pickup: 21 road mi, 9 mi past free delivery',
      },
    ],
    trips: [
      {
        kind: 'dropoff',
        roadMiles: 5.2,
        billedMiles: 6,
        billableMiles: 0,
        feeCents: 0,
        needsReview: false,
        freePath: [],
        paidPath: [],
      },
      {
        kind: 'pickup',
        roadMiles: 20.8,
        billedMiles: 21,
        billableMiles: 9,
        feeCents: 1800,
        needsReview: false,
        freePath: [],
        paidPath: [],
      },
    ],
    subtotalCents: 15700,
    taxCents: 1060,
    totalCents: 16760,
    depositCents: 2500,
    dueLaterCents: 14260,
    needsReview: false,
    pricingVersion: 'v1',
    ...over,
  };
}

const selfReturnQuote = () =>
  makeQuote({
    lines: [
      { code: 'base', label: 'Starter kit', amountCents: 13900, why: 'x' },
      {
        code: 'self_return',
        label: 'Return it yourself',
        amountCents: -2000,
        why: 'No pickup trip',
      },
    ],
    trips: [makeQuote().trips[0]],
    totalCents: 12000,
  });

type QuoteHandler = (
  body: Record<string, unknown>,
) => Response | Promise<Response>;

function stubFetch(quoteHandler: QuoteHandler = () => json(makeQuote())) {
  const fetchMock = vi.fn((url: string, init?: RequestInit) => {
    if (url.startsWith('/api/places/suggest')) {
      const q = new URL(url, 'http://x').searchParams.get('q') ?? '';
      if (q.startsWith('nomatch'))
        return Promise.resolve(json({ suggestions: [] }));
      if (q.startsWith('down'))
        return Promise.resolve(new Response('x', { status: 500 }));
      const id = q.startsWith('pick')
        ? 'p1'
        : q.startsWith('lost')
          ? 'lost'
          : 'd1';
      const label = id === 'p1' ? places.p1.label : places.d1.label;
      return Promise.resolve(json({ suggestions: [{ placeId: id, label }] }));
    }
    if (url.startsWith('/api/places/')) {
      const id = decodeURIComponent(url.slice('/api/places/'.length));
      const p = places[id];
      return Promise.resolve(p ? json(p) : new Response('{}', { status: 404 }));
    }
    if (url === '/api/map-config') {
      return Promise.resolve(new Response('{}', { status: 503 }));
    }
    if (url === '/api/quote') {
      return Promise.resolve(quoteHandler(JSON.parse(init!.body as string)));
    }
    return Promise.reject(new Error(`unexpected ${url}`));
  });
  vi.stubGlobal('fetch', fetchMock);
  return fetchMock;
}

const quoteBodies = (f: ReturnType<typeof stubFetch>) =>
  f.mock.calls
    .filter(([u]) => u === '/api/quote')
    .map(([, init]) => JSON.parse(init!.body as string));

const DROP_LABEL = "Drop-off address (where you're moving from)";
const PICK_LABEL = "Pickup address (where you're moving to)";

async function pickAddress(label: string, typed: string) {
  fireEvent.input(screen.getByLabelText(label), { target: { value: typed } });
  fireEvent.click(await screen.findByRole('option'));
  await waitFor(() =>
    expect((screen.getByLabelText(label) as HTMLInputElement).value).not.toBe(
      typed,
    ),
  );
}

async function fillBoth() {
  await pickAddress(DROP_LABEL, 'drop st');
  await pickAddress(PICK_LABEL, 'pick rd');
}

const card = () => screen.getByRole('region', { name: 'Your price' });

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('quote page', () => {
  it('renders the headline, both address fields and the empty price card', () => {
    stubFetch();
    render(<App />);
    expect(
      screen.getByRole('heading', {
        name: 'Moving totes, delivered to your door in Amelia & Batavia',
      }),
    ).toBeTruthy();
    expect(screen.getByLabelText(DROP_LABEL)).toBeTruthy();
    expect(screen.getByLabelText(PICK_LABEL).getAttribute('autocomplete')).toBe(
      'street-address',
    );
    expect(
      screen.getByText('Enter your addresses to see your total'),
    ).toBeTruthy();
    expect(screen.queryByText('Pick delivery dates')).toBeNull();
  });

  it('suggests, resolves a picked address and quotes with the right body', async () => {
    const f = stubFetch();
    render(<App />);
    await fillBoth();
    expect((screen.getByLabelText(DROP_LABEL) as HTMLInputElement).value).toBe(
      places.d1.label,
    );
    await within(card()).findByText('$167.60');
    expect(quoteBodies(f)).toEqual([
      {
        dropoff: { lat: 39.07, lng: -84.17 },
        pickup: { lat: 39.02, lng: -83.92 },
        selfReturn: false,
        plan: '1w',
        addOns: { bigTotes: 0, smallTotes: 0, dollies: 0 },
      },
    ]);
    const c = card();
    expect(c.textContent).toContain('Amelia → Drop-off6 road mi · Free');
    expect(c.textContent).toContain(
      'Amelia → Pickup21 road mi · first 12 free + 9 × $2 · +$18.00',
    );
    expect(c.textContent).toContain('Pickup distance fee');
    expect(c.textContent).toContain(
      '$25.00 today · $142.60 charged on drop-off day',
    );
    expect(c.textContent).toContain('Booking opens soon');
    expect(
      within(c)
        .getByRole('button', { name: 'Pick delivery dates' })
        .hasAttribute('disabled'),
    ).toBe(true);
    // the phone bar appears once a quote exists
    expect(
      screen.getAllByRole('button', { name: 'Pick delivery dates' }),
    ).toHaveLength(2);
  });

  it('self-return hides pickup, sends selfReturn and shows the return row', async () => {
    const f = stubFetch((b) =>
      json(b.selfReturn ? selfReturnQuote() : makeQuote()),
    );
    render(<App />);
    await pickAddress(DROP_LABEL, 'drop st');
    expect(f.mock.calls.some(([u]) => u === '/api/quote')).toBe(false);
    fireEvent.click(
      screen.getByRole('switch', { name: /I'll return it myself/ }),
    );
    await within(card()).findByText('$120.00');
    expect(screen.getByLabelText(PICK_LABEL).closest('[hidden]')).toBeTruthy();
    expect(screen.getByRole('switch').getAttribute('aria-checked')).toBe(
      'true',
    );
    expect(quoteBodies(f)).toEqual([
      {
        dropoff: { lat: 39.07, lng: -84.17 },
        selfReturn: true,
        plan: '1w',
        addOns: { bigTotes: 0, smallTotes: 0, dollies: 0 },
      },
    ]);
    expect(card().textContent).toContain('PickupYou return it · −$20.00');
  });

  it('plan and steppers change the request body', async () => {
    const f = stubFetch();
    render(<App />);
    await fillBoth();
    await waitFor(() => expect(quoteBodies(f)).toHaveLength(1));
    fireEvent.click(screen.getByRole('radio', { name: '2 weeks (+$40)' }));
    await waitFor(() => expect(quoteBodies(f)).toHaveLength(2));
    expect(quoteBodies(f)[1].plan).toBe('2w');
    fireEvent.click(screen.getByRole('button', { name: 'Add 5 small totes' }));
    await waitFor(() => expect(quoteBodies(f)).toHaveLength(3));
    expect(quoteBodies(f)[2].addOns).toEqual({
      bigTotes: 0,
      smallTotes: 1,
      dollies: 0,
    });
    fireEvent.click(screen.getByRole('button', { name: 'Add a dolly' }));
    await waitFor(() => expect(quoteBodies(f)).toHaveLength(4));
    expect(quoteBodies(f)[3].addOns).toEqual({
      bigTotes: 0,
      smallTotes: 1,
      dollies: 1,
    });
  });

  it('caps a stepper at 10 packs', async () => {
    stubFetch();
    render(<App />);
    const add = screen.getByRole('button', { name: 'Add 5 big totes' });
    for (let i = 0; i < 12; i++) fireEvent.click(add);
    await waitFor(() => expect(add.hasAttribute('disabled')).toBe(true));
    expect(screen.getByText('10')).toBeTruthy();
  });

  it('debounces rapid stepper clicks into one request', async () => {
    const f = stubFetch();
    render(<App />);
    await fillBoth();
    await waitFor(() => expect(quoteBodies(f)).toHaveLength(1));
    const add = screen.getByRole('button', { name: 'Add 5 big totes' });
    fireEvent.click(add);
    fireEvent.click(add);
    fireEvent.click(add);
    await waitFor(() => expect(quoteBodies(f)).toHaveLength(2));
    await new Promise((r) => setTimeout(r, 450));
    expect(quoteBodies(f)).toHaveLength(2);
    expect(quoteBodies(f)[1].addOns.bigTotes).toBe(3);
  });

  it('ignores a stale quote response that arrives after a newer one', async () => {
    const resolvers: ((r: Response) => void)[] = [];
    const f = stubFetch(
      () => new Promise<Response>((resolve) => resolvers.push(resolve)),
    );
    render(<App />);
    await fillBoth();
    await waitFor(() => expect(resolvers).toHaveLength(1));
    fireEvent.click(screen.getByRole('radio', { name: '2 weeks (+$40)' }));
    await waitFor(() => expect(resolvers).toHaveLength(2));
    expect(quoteBodies(f)).toHaveLength(2);
    resolvers[1](json(makeQuote({ totalCents: 20000 })));
    await within(card()).findByText('$200.00');
    resolvers[0](json(makeQuote({ totalCents: 11111 })));
    await new Promise((r) => setTimeout(r, 50));
    expect(within(card()).queryByText('$111.11')).toBeNull();
    expect(within(card()).getByText('$200.00')).toBeTruthy();
  });

  it('shows the route message on route_unavailable', async () => {
    stubFetch(() => json({ error: 'route_unavailable' }, 502));
    render(<App />);
    await fillBoth();
    expect(
      await screen.findByText(
        "We couldn't price that route right now. Try again in a moment.",
      ),
    ).toBeTruthy();
  });

  it('shows the route message on a network failure', async () => {
    stubFetch(
      () => Promise.reject(new TypeError('offline')) as unknown as Response,
    );
    render(<App />);
    await fillBoth();
    expect(
      await screen.findByText(
        "We couldn't price that route right now. Try again in a moment.",
      ),
    ).toBeTruthy();
  });

  it('shows the review banner when needsReview', async () => {
    stubFetch(() => json(makeQuote({ needsReview: true })));
    render(<App />);
    await fillBoth();
    expect(await screen.findByText(/Over 30 road miles/)).toBeTruthy();
    expect(
      screen.getByText('Nothing is charged until we confirm.'),
    ).toBeTruthy();
  });
});

describe('address field states', () => {
  it('shows no matches', async () => {
    stubFetch();
    render(<App />);
    fireEvent.input(screen.getByLabelText(DROP_LABEL), {
      target: { value: 'nomatch' },
    });
    expect(await screen.findByText(/No matches/)).toBeTruthy();
  });

  it('shows lookup unavailable', async () => {
    stubFetch();
    render(<App />);
    fireEvent.input(screen.getByLabelText(DROP_LABEL), {
      target: { value: 'down st' },
    });
    expect(
      await screen.findByText(/Address lookup is unavailable/),
    ).toBeTruthy();
  });

  it('shows address not found when resolving 404s', async () => {
    stubFetch();
    render(<App />);
    fireEvent.input(screen.getByLabelText(DROP_LABEL), {
      target: { value: 'lost st' },
    });
    fireEvent.click(await screen.findByRole('option'));
    expect(
      await screen.findByText('Address not found. Try another suggestion.'),
    ).toBeTruthy();
  });

  it('does not search under 3 characters and exposes a listbox once it does', async () => {
    const f = stubFetch();
    render(<App />);
    const input = screen.getByLabelText(DROP_LABEL);
    fireEvent.input(input, { target: { value: 'ab' } });
    await new Promise((r) => setTimeout(r, 350));
    expect(
      f.mock.calls.filter(([u]) => u.startsWith('/api/places')),
    ).toHaveLength(0);
    fireEvent.input(input, { target: { value: 'drop' } });
    expect(
      await screen.findByRole('listbox', { name: `${DROP_LABEL} suggestions` }),
    ).toBeTruthy();
    expect(input.getAttribute('role')).toBe('combobox');
  });
});

describe('landing and home-size helper', () => {
  it('renders the landing sections and six FAQ questions', () => {
    stubFetch();
    render(<App />);
    for (const name of [
      'How it works',
      "What's included",
      'FAQ',
      'Local and owner-run in Amelia',
    ]) {
      expect(screen.getByRole('heading', { name })).toBeTruthy();
    }
    expect(document.querySelectorAll('.faq summary')).toHaveLength(6);
    expect(
      screen.getByText('Photo: kit at a front door (coming soon)'),
    ).toBeTruthy();
  });

  it('header links point to existing section ids', () => {
    stubFetch();
    render(<App />);
    const nav = screen.getByRole('navigation', { name: 'Page sections' });
    const links = within(nav).getAllByRole('link');
    expect(links.map((a) => a.textContent)).toEqual([
      'How it works',
      'FAQ',
      'Get a quote',
    ]);
    for (const a of links) {
      const id = a.getAttribute('href')!.slice(1);
      expect(document.getElementById(id)).not.toBeNull();
    }
  });

  it('opens, closes with Escape and returns focus', () => {
    stubFetch();
    render(<App />);
    const trigger = screen.getByRole('button', {
      name: 'Not sure how many totes? Tell us your home size',
    });
    fireEvent.click(trigger);
    const dlg = screen.getByRole('dialog');
    expect(dlg.getAttribute('aria-modal')).toBe('true');
    expect(dlg.contains(document.activeElement)).toBe(true);
    fireEvent.keyDown(dlg, { key: 'Escape' });
    expect(screen.queryByRole('dialog')).toBeNull();
    expect(document.activeElement).toBe(trigger);
    fireEvent.click(trigger);
    fireEvent.click(screen.getByRole('button', { name: 'Close' }));
    expect(screen.queryByRole('dialog')).toBeNull();
    expect(document.activeElement).toBe(trigger);
  });

  it('choosing 3 bedrooms sets the steppers and re-quotes', async () => {
    const f = stubFetch();
    render(<App />);
    await fillBoth();
    await waitFor(() => expect(quoteBodies(f)).toHaveLength(1));
    fireEvent.click(
      screen.getByRole('button', {
        name: 'Not sure how many totes? Tell us your home size',
      }),
    );
    fireEvent.click(screen.getByRole('button', { name: '3 bedrooms' }));
    expect(screen.queryByRole('dialog')).toBeNull();
    await waitFor(() => expect(quoteBodies(f)).toHaveLength(2));
    expect(quoteBodies(f)[1].addOns).toEqual({
      bigTotes: 2,
      smallTotes: 1,
      dollies: 0,
    });
    expect(
      screen.getByText(
        "We've added 10 big and 5 small totes for a 3-bedroom home. Adjust anytime.",
      ),
    ).toBeTruthy();
  });
});
