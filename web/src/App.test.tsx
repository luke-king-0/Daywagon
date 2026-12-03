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

vi.mock('./shared/map', () => ({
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
        label: 'Starter kit (25 large totes and a dolly)',
        amountCents: 6500,
        why: 'One-week kit rental',
      },
      {
        code: 'dropoff_distance',
        label: 'Delivery (paired rate)',
        amountCents: 1350,
        why: '6-mile zone',
      },
      {
        code: 'pickup_distance',
        label: 'Collection (paired rate)',
        amountCents: 3850,
        why: '21 road mi, 1 mi beyond the 20-mile zone',
      },
    ],
    trips: [
      {
        kind: 'dropoff',
        roadMiles: 5.2,
        billedMiles: 6,
        billableMiles: 0,
        feeCents: 1350,
        needsReview: false,
        path: [],
        zoneMaxRoadMiles: 6,
      },
      {
        kind: 'pickup',
        roadMiles: 20.8,
        billedMiles: 21,
        billableMiles: 1,
        feeCents: 3850,
        needsReview: false,
        path: [],
        zoneMaxRoadMiles: 20,
      },
    ],
    subtotalCents: 11700,
    taxCents: 790,
    totalCents: 12490,
    depositCents: 2500,
    dueLaterCents: 9990,
    needsReview: false,
    pricingModel: 'visit-zones',
    pricingVersion: 'v1',
    ...over,
  };
}

const selfReturnQuote = () =>
  makeQuote({
    lines: [
      { code: 'base', label: 'Starter kit', amountCents: 6500, why: 'x' },
      {
        code: 'dropoff_distance',
        label: 'Delivery visit',
        amountCents: 1500,
        why: '6-mile zone',
      },
    ],
    trips: [{ ...makeQuote().trips[0], feeCents: 1500 }],
    subtotalCents: 8000,
    taxCents: 540,
    totalCents: 8540,
    dueLaterCents: 6040,
  });

type QuoteHandler = (
  body: Record<string, unknown>,
) => Response | Promise<Response>;

const PRICING = {
  deliveryZones: [
    {
      maxRoadMiles: 12,
      legCents: 2500,
      standardPairCents: 4500,
      flexPairCents: 3800,
    },
  ],
  perMileCents: 300,
  reviewRoadMiles: 40,
  baseCents: 12900,
  depositCents: 2500,
  plans: [
    { code: '4d', name: '4-day rental', extraCents: -3000, days: 4 },
    { code: '1w', name: '1-week rental', extraCents: 0, days: 7 },
    { code: '2w', name: '2-week rental', extraCents: 5000, days: 14 },
  ],
  addOns: [
    { key: 'bigTotes', qty: 10, priceCents: 3000, max: 4 },
    { key: 'smallTotes', qty: 5, priceCents: 1250, max: 10 },
    { key: 'dollies', qty: 1, priceCents: 1000, max: 10 },
  ],
  version: 'test',
};

// /api/pricing answers 503 unless a response is given, so most tests run on the fallback numbers.
function stubFetch(
  quoteHandler: QuoteHandler = () => json(makeQuote()),
  pricing: () => Response = () => new Response('{}', { status: 503 }),
) {
  const fetchMock = vi.fn((url: string, init?: RequestInit) => {
    if (url === '/api/pricing') return Promise.resolve(pricing());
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

const DROP_LABEL = "Delivery address (where you're moving from)";
const PICK_LABEL = "Collection address (where you're moving to)";

async function pickAddress(label: string, typed: string) {
  fireEvent.input(screen.getByLabelText(label), { target: { value: typed } });
  fireEvent.click(await screen.findByRole('option'));
  await waitFor(() => expect(screen.queryByLabelText(label)).toBeNull());
}

async function fillBoth() {
  await pickAddress(DROP_LABEL, 'drop st');
  await pickAddress(PICK_LABEL, 'pick rd');
}

// Both addresses, then wait for the estimate to settle into an actual quote.
async function fillAndReveal() {
  await fillBoth();
  await screen.findByText('Your total, all in');
}

const card = () => screen.getByRole('region', { name: 'Your price' });
const findCard = async () => {
  await screen.findByText('Your total, all in');
  return card();
};

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('quote page', () => {
  it('renders the headline, both address fields and an estimate before quoting', async () => {
    stubFetch();
    render(<App />);
    expect(
      await screen.findByRole('heading', {
        name: 'Reusable moving tote rentals',
      }),
    ).toBeTruthy();
    expect(screen.getByLabelText(DROP_LABEL)).toBeTruthy();
    expect(screen.getByLabelText(PICK_LABEL).getAttribute('autocomplete')).toBe(
      'street-address',
    );
    expect(
      screen.getByRole('button', { name: 'Enter delivery address' }),
    ).toHaveProperty('disabled', false);
    fireEvent.click(
      screen.getByRole('button', { name: 'Enter delivery address' }),
    );
    expect(document.activeElement?.id).toBe('dropoff');
  });

  it('suggests, resolves a picked address and quotes with the right body', async () => {
    const f = stubFetch();
    render(<App />);
    await fillBoth();
    // once quoted, the addresses collapse to summary rows
    const rows = await screen.findAllByRole('button', { name: /^Edit / });
    expect(rows).toHaveLength(2);
    expect(document.querySelector('.addr-value')?.textContent).toBe(
      places.d1.label,
    );
    await within(await findCard()).findByText('$124.90');
    expect(quoteBodies(f)).toEqual([
      {
        pricingModel: 'visit-zones',
        dropoff: { lat: 39.07, lng: -84.17 },
        dropoffPlaceId: 'd1',
        pickup: { lat: 39.02, lng: -83.92 },
        selfReturn: false,
        plan: '1w',
        addOns: { bigTotes: 0, smallTotes: 0, dollies: 0 },
      },
    ]);
    const c = card();
    expect(screen.getByText('View route map')).toBeTruthy();
    expect(c.textContent).toContain('Collection (paired rate)');
    expect(c.textContent).toContain('$25 deposit today');
    expect(c.textContent).toContain(
      '$99.90 normally charged within one business day after we deliver',
    );
    expect(c.textContent).not.toContain('Booking opens soon');
    expect(
      within(c).getByRole('button', { name: 'Pick delivery dates' }),
    ).toBeTruthy();
    const bar = screen.getAllByRole('button', { name: 'Pick delivery dates' });
    expect(bar).toHaveLength(1);
    expect(bar[0].hasAttribute('disabled')).toBe(false);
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
    await within(await findCard()).findByText('$85.40');
    expect(screen.getByLabelText(PICK_LABEL).closest('[hidden]')).toBeTruthy();
    expect(screen.getByRole('switch').getAttribute('aria-checked')).toBe(
      'true',
    );
    expect(quoteBodies(f)).toEqual([
      {
        pricingModel: 'visit-zones',
        dropoff: { lat: 39.07, lng: -84.17 },
        dropoffPlaceId: 'd1',
        selfReturn: true,
        plan: '1w',
        addOns: { bigTotes: 0, smallTotes: 0, dollies: 0 },
      },
    ]);
    expect(card().textContent).toContain('Delivery visit');
  });

  it('moves the checked plan with the arrow keys and keeps one tab stop', async () => {
    const f = stubFetch();
    render(<App />);
    await fillBoth();
    await findCard();
    expect(screen.getAllByRole('heading', { level: 1 })).toHaveLength(1);
    expect(
      within(
        screen.getByRole('complementary', { name: 'Booking summary' }),
      ).getByText('$124.90'),
    ).toBeTruthy();
    const one = screen.getByRole('radio', { name: '1 week $65' });
    const two = screen.getByRole('radio', { name: '2 weeks $95' });
    expect([one.tabIndex, two.tabIndex]).toEqual([0, -1]);
    one.focus();
    fireEvent.keyDown(one, { key: 'ArrowRight' });
    await waitFor(() => expect(quoteBodies(f)).toHaveLength(2));
    expect(quoteBodies(f)[1].plan).toBe('2w');
    expect(two.getAttribute('aria-checked')).toBe('true');
    expect(document.activeElement).toBe(two);
    expect([one.tabIndex, two.tabIndex]).toEqual([-1, 0]);
    fireEvent.keyDown(two, { key: 'ArrowLeft' });
    await waitFor(() => expect(one.getAttribute('aria-checked')).toBe('true'));
    expect(document.activeElement).toBe(one);

    // The ends wrap, and Up/Down mirror Left/Right.
    const radios = screen
      .getAllByRole('radio')
      .filter((r) => /week|day/i.test(r.textContent ?? ''));
    const first = radios[0];
    const last = radios[radios.length - 1];
    fireEvent.keyDown(one, { key: 'ArrowLeft' });
    await waitFor(() =>
      expect(first.getAttribute('aria-checked')).toBe('true'),
    );
    fireEvent.keyDown(first, { key: 'ArrowLeft' });
    await waitFor(() => expect(last.getAttribute('aria-checked')).toBe('true'));
    expect(document.activeElement).toBe(last);
    fireEvent.keyDown(last, { key: 'ArrowDown' });
    await waitFor(() =>
      expect(first.getAttribute('aria-checked')).toBe('true'),
    );
    fireEvent.keyDown(first, { key: 'ArrowDown' });
    await waitFor(() => expect(one.getAttribute('aria-checked')).toBe('true'));
    expect(document.activeElement).toBe(one);
    fireEvent.keyDown(one, { key: 'ArrowDown' });
    await waitFor(() => expect(two.getAttribute('aria-checked')).toBe('true'));
    fireEvent.keyDown(two, { key: 'ArrowUp' });
    await waitFor(() => expect(one.getAttribute('aria-checked')).toBe('true'));
    expect(document.activeElement).toBe(one);

    // Other keys change nothing.
    const quotes = quoteBodies(f).length;
    fireEvent.keyDown(one, { key: 'a' });
    await new Promise((r) => setTimeout(r, 50));
    expect(quoteBodies(f)).toHaveLength(quotes);
    expect(one.getAttribute('aria-checked')).toBe('true');
    expect(document.activeElement).toBe(one);
  });

  it('plan and steppers change the request body', async () => {
    const f = stubFetch();
    render(<App />);
    await fillBoth();
    await waitFor(() => expect(quoteBodies(f)).toHaveLength(1));
    fireEvent.click(screen.getByRole('radio', { name: '2 weeks $95' }));
    await waitFor(() => expect(quoteBodies(f)).toHaveLength(2));
    expect(quoteBodies(f)[1].plan).toBe('2w');
    fireEvent.click(screen.getByRole('button', { name: 'Add 5 big totes' }));
    await waitFor(() => expect(quoteBodies(f)).toHaveLength(3));
    expect(quoteBodies(f)[2].addOns).toEqual({
      bigTotes: 1,
      smallTotes: 0,
      dollies: 0,
    });
    fireEvent.click(screen.getByRole('button', { name: 'Add a dolly' }));
    await waitFor(() => expect(quoteBodies(f)).toHaveLength(4));
    expect(quoteBodies(f)[3].addOns).toEqual({
      bigTotes: 1,
      smallTotes: 0,
      dollies: 1,
    });
  });

  it('caps a stepper at 10 packs', async () => {
    stubFetch();
    render(<App />);
    await fillAndReveal();
    const add = screen.getByRole('button', { name: 'Add 5 big totes' });
    for (let i = 0; i < 12; i++) fireEvent.click(add);
    await waitFor(() => expect(add.hasAttribute('disabled')).toBe(true));
    expect(
      screen.getByRole('spinbutton', { name: 'Big tote packs count' }),
    ).toHaveProperty('value', '10');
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
    // the options appear with the first quote
    resolvers[0](json(makeQuote({ totalCents: 11111 })));
    await within(await findCard()).findByText('$111.11');
    fireEvent.click(screen.getByRole('radio', { name: '2 weeks $95' }));
    await waitFor(() => expect(resolvers).toHaveLength(2));
    // a third request: the newest answers first and the older one lands late
    fireEvent.click(screen.getByRole('radio', { name: '1 week $65' }));
    await waitFor(() => expect(resolvers).toHaveLength(3));
    expect(quoteBodies(f)).toHaveLength(3);
    resolvers[2](json(makeQuote({ totalCents: 20000 })));
    await within(await findCard()).findByText('$200.00');
    resolvers[1](json(makeQuote({ totalCents: 22222 })));
    await new Promise((r) => setTimeout(r, 50));
    expect(within(card()).queryByText('$222.22')).toBeNull();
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
      screen.getByText(/Nothing is charged until we confirm\./),
    ).toBeTruthy();
  });
});

describe('per-visit pricing', () => {
  it('shows the three prices for each visit and both visits before an address is entered', () => {
    stubFetch();
    render(<App />);
    const table = within(screen.getByText('Both in zone').closest('table')!);
    for (const label of ['$15', '$25', '$40', '$27', '$45', '$72'])
      expect(table.getByText(label)).toBeTruthy();
    expect(screen.getByText(/add \$2.50 per started road mile/)).toBeTruthy();
    expect(
      screen.getByRole('switch', { name: /return it myself/ }).textContent,
    ).toContain('for free');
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
  it('renders the landing sections and published content without placeholders', () => {
    stubFetch();
    render(<App />);
    for (const name of ['Plan your moving rental', 'FAQ']) {
      expect(screen.getByRole('heading', { name })).toBeTruthy();
    }
    expect(
      document.querySelectorAll('.faq summary').length,
    ).toBeGreaterThanOrEqual(4);
    expect(screen.queryByText('Equipment photo coming soon')).toBeNull();
    expect(
      screen.queryByText(/\[FOUNDER TO CONFIRM|\[Owner name\]/),
    ).toBeNull();
    expect(screen.queryByText('What if a tote is damaged or lost?')).toBeNull();
    expect(
      screen.queryByRole('heading', { name: 'Local and owner-run in Amelia' }),
    ).toBeNull();
    expect(
      screen.getByText(
        'Contact Daywagon before your return date to ask for extra days. We’ll check availability and confirm the price before you decide.',
      ),
    ).toBeTruthy();
    // FAQ must not refer landing visitors to a hidden "under the map" control before quoting.
    expect(screen.queryByText(/under the map/i)).toBeNull();
  });

  it('header links point to existing section ids', () => {
    stubFetch();
    render(<App />);
    const nav = screen.getByRole('navigation', { name: 'Page sections' });
    const links = within(nav).getAllByRole('link');
    expect(links.map((a) => a.textContent)).toEqual(['How it works', 'FAQ']);
    for (const a of links) {
      const id = a.getAttribute('href')!.slice(1);
      expect(document.getElementById(id)).not.toBeNull();
    }
  });

  it('choosing 3 bedrooms sets the steppers and re-quotes', async () => {
    const f = stubFetch();
    render(<App />);
    await fillAndReveal();
    await waitFor(() => expect(quoteBodies(f)).toHaveLength(1));
    fireEvent.click(screen.getByRole('button', { name: /^3 bedrooms/ }));
    await waitFor(() => expect(quoteBodies(f)).toHaveLength(2));
    expect(quoteBodies(f)[1].addOns).toEqual({
      bigTotes: 2,
      smallTotes: 0,
      dollies: 0,
    });
    expect(screen.getByText('35 large totes, 1 dolly')).toBeTruthy();
  });
});

describe('quote errors', () => {
  const GENERIC =
    "We couldn't price that. Check your addresses and options, then try again.";
  const ROUTE =
    "We couldn't price that route right now. Try again in a moment.";

  it('treats a non-JSON 502 like route_unavailable', async () => {
    stubFetch(() => new Response('<html>Bad Gateway</html>', { status: 502 }));
    render(<App />);
    await fillBoth();
    expect(await screen.findByText(ROUTE)).toBeTruthy();
  });

  it('keeps the generic message for a 400 code', async () => {
    stubFetch(() => json({ error: 'invalid_plan' }, 400));
    render(<App />);
    await fillBoth();
    expect(await screen.findByText(GENERIC)).toBeTruthy();
  });

  it('shows the no-route message', async () => {
    stubFetch(() => json({ error: 'no_route' }, 422));
    render(<App />);
    await fillBoth();
    expect(
      await screen.findByText(
        "We couldn't find a driving route to that address. Check the address or try a nearby one.",
      ),
    ).toBeTruthy();
  });

  it('shows the out-of-area message', async () => {
    stubFetch(() => json({ error: 'out_of_area' }, 400));
    render(<App />);
    await fillBoth();
    expect(
      await screen.findByText('That address is outside our delivery area.'),
    ).toBeTruthy();
  });

  it('clears the old total when a later quote fails', async () => {
    let n = 0;
    stubFetch(() =>
      ++n === 1 ? json(makeQuote()) : json({ error: 'route_unavailable' }, 502),
    );
    render(<App />);
    await fillBoth();
    await within(await findCard()).findByText('$124.90');
    fireEvent.click(screen.getByRole('radio', { name: '2 weeks $95' }));
    expect(await screen.findByText(ROUTE)).toBeTruthy();
    expect(screen.queryByText('$124.90')).toBeNull();
    // the price area holds the error instead of the old total, and the options stay to retry
    expect(within(card()).getByRole('alert').textContent).toContain(
      "couldn't price that route",
    );
    expect(screen.getByRole('radio', { name: '2 weeks $95' })).toBeTruthy();
  });

  it('words the due line as deposit today and the rest on delivery day', async () => {
    stubFetch();
    render(<App />);
    await fillBoth();
    const price = await findCard();
    expect(within(price).getByText('$25 deposit today')).toBeTruthy();
    expect(price.querySelector('.price-payment')?.textContent).toContain(
      '$99.90 normally charged within one business day after we deliver',
    );
  });
});

describe('home-size presets', () => {
  it('fills 4+ bedroom add-ons directly, then resets them to the starter kit', () => {
    stubFetch();
    render(<App />);
    const sizes = screen.getByRole('group', { name: 'Pick a home size' });
    const kit = screen.getByRole('region', { name: 'Build your moving kit' });
    const counts = () =>
      within(kit)
        .getAllByRole<HTMLInputElement>('spinbutton')
        .map((input) => input.value);
    fireEvent.click(
      within(sizes).getByRole('button', { name: /^4\+ bedrooms/ }),
    );
    expect(counts()).toEqual(['4', '1']);
    expect(within(sizes).getByText('45 large totes, 2 dollies')).toBeTruthy();
    fireEvent.click(within(sizes).getByRole('button', { name: /^Studio/ }));
    expect(counts()).toEqual(['0', '0']);
  });
});

describe('pricing from the API', () => {
  it('drives every label that states a number', async () => {
    stubFetch(
      () => json(makeQuote({ needsReview: true })),
      () => json(PRICING),
    );
    render(<App />);
    // before any address: the hero price and the trust line come from the config
    expect(await screen.findByText('$129.00')).toBeTruthy();
    expect(
      screen.getByText('Choose delivery and collection separately'),
    ).toBeTruthy();
    await fillBoth();
    expect(
      await screen.findByRole('radio', { name: '2 weeks $179' }),
    ).toBeTruthy();
    expect(
      screen.getByText('10 per pack · $30 per pack · 25 big totes total'),
    ).toBeTruthy();
    expect(screen.queryByText('Small tote packs')).toBeNull();
    expect(
      screen.getByRole('button', { name: 'Add 10 big totes' }),
    ).toBeTruthy();
    expect(screen.getByRole('radio', { name: '4 days $99' })).toBeTruthy();
    expect(screen.getByRole('radio', { name: '1 week $129' })).toBeTruthy();
    expect(
      screen.getByText("What if I'm more than 40 road miles away?"),
    ).toBeTruthy();
    // a stepper stops at the API's max
    const add = screen.getByRole('button', { name: 'Add 10 big totes' });
    for (let i = 0; i < 6; i++) fireEvent.click(add);
    await waitFor(() => expect(add.hasAttribute('disabled')).toBe(true));
    expect(
      within(add.closest('.stepper')!).getByRole('spinbutton'),
    ).toHaveProperty('value', '4');
    expect(await screen.findByText(/Over 40 road miles/)).toBeTruthy();
  });

  it('keeps the fallback numbers when the fetch fails', async () => {
    stubFetch();
    render(<App />);
    expect(
      await screen.findByText('Choose delivery and collection separately'),
    ).toBeTruthy();
    await fillAndReveal();
    expect(screen.getByRole('radio', { name: '2 weeks $95' })).toBeTruthy();
    expect(
      screen.getByText('5 per pack · $20 per pack · 25 big totes total'),
    ).toBeTruthy();
  });
});
