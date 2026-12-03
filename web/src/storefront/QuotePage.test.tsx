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

vi.mock('../shared/map', () => ({
  createMap: () => ({ setTrips() {}, fitToContent() {}, destroy() {} }),
}));

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status });

const PLACES: Record<string, { label: string; lat: number; lng: number }> = {
  d1: { label: '10 Drop St, Batavia', lat: 39.07, lng: -84.17 },
  d2: { label: '12 New Dr, Amelia', lat: 39.0, lng: -84.2 },
  p1: { label: '20 Pick Rd, Mt Orab', lat: 39.02, lng: -83.92 },
};

const QUOTE = {
  lines: [
    { code: 'base', label: 'Starter kit', amountCents: 13900, why: 'Kit' },
  ],
  trips: [
    {
      kind: 'dropoff',
      roadMiles: 5.2,
      billedMiles: 6,
      billableMiles: 0,
      feeCents: 0,
      needsReview: false,
      path: [],
      zoneMaxRoadMiles: 6,
    },
  ],
  subtotalCents: 13900,
  taxCents: 0,
  totalCents: 11500,
  depositCents: 2500,
  dueLaterCents: 9000,
  needsReview: false,
  pricingModel: 'visit-zones',
  pricingVersion: 'v1',
};

const PRICING = {
  cancelFreeHours: { moving: 72, party: 48 },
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
  addOns: [{ key: 'bigTotes', qty: 5, priceCents: 2000, max: 10 }],
  version: 'test',
};

// quote: what /api/quote answers, given the request body. A promise holds the response back.
function stub(
  quote: (b: Record<string, unknown>) => Response | Promise<Response> = () =>
    json(QUOTE),
) {
  const bodies: Record<string, unknown>[] = [];
  vi.stubGlobal(
    'fetch',
    vi.fn((url: string, init?: RequestInit) => {
      if (url === '/api/events')
        return Promise.resolve(new Response(null, { status: 204 }));
      if (url === '/api/pricing') return Promise.resolve(json(PRICING));
      if (url === '/api/map-config')
        return Promise.resolve(new Response('{}', { status: 503 }));
      if (url.startsWith('/api/places/suggest')) {
        const q = new URL(url, 'http://x').searchParams.get('q') ?? '';
        const id = q.startsWith('pick')
          ? 'p1'
          : q.startsWith('new')
            ? 'd2'
            : 'd1';
        return Promise.resolve(
          json({ suggestions: [{ placeId: id, label: PLACES[id].label }] }),
        );
      }
      if (url.startsWith('/api/places/')) {
        const id = url.slice('/api/places/'.length);
        return Promise.resolve(json({ placeId: id, ...PLACES[id] }));
      }
      if (url === '/api/quote') {
        const body = JSON.parse(init!.body as string);
        bodies.push(body);
        return Promise.resolve(quote(body));
      }
      return Promise.reject(new Error(`unexpected ${url}`));
    }),
  );
  return bodies;
}

const DROP = "Delivery address (where you're moving from)";
const PICK = "Collection address (where you're moving to)";

async function pick(label: string, typed: string) {
  fireEvent.input(screen.getByLabelText(label), { target: { value: typed } });
  fireEvent.click(await screen.findByRole('option'));
  await waitFor(() => expect(screen.queryByLabelText(label)).toBeNull());
}

const priceHeading = async () => {
  await screen.findByText('Your total, all in');
  return screen.getByRole('heading', { name: 'Your price' });
};
const follows = (a: Node, b: Node) =>
  !!(a.compareDocumentPosition(b) & Node.DOCUMENT_POSITION_FOLLOWING);

beforeEach(() => {
  window.history.replaceState(null, '', '/');
});

afterEach(() => {
  cleanup();
  resetTracking();
  sessionStorage.clear();
  vi.unstubAllGlobals();
  window.history.replaceState(null, '', '/');
});

describe('quote screen, empty state', () => {
  it('shows the fields, kit options and an estimate before an address quote', async () => {
    stub();
    render(<App />);
    expect(screen.getByRole('heading', { level: 1 })).toBeTruthy();
    expect(screen.getByLabelText(DROP)).toBeTruthy();
    expect(screen.getByLabelText(PICK)).toBeTruthy();
    expect(
      screen.getByRole('switch', { name: /return it myself/ }),
    ).toBeTruthy();
    // N comes from the pricing config, not a literal
    expect(
      await screen.findByRole('radio', { name: '1 week $129' }),
    ).toBeTruthy();
    expect(
      screen.getByText('Full deposit back if you cancel 72 hours ahead'),
    ).toBeTruthy();
    expect(screen.getByText('Every tote cleaned between rentals')).toBeTruthy();

    expect(
      screen.getByRole('region', { name: 'Build your moving kit' }),
    ).toBeTruthy();
    expect(screen.getAllByRole('radio')).toHaveLength(3);
    expect(
      screen.getByRole('spinbutton', { name: 'Big tote packs count' }),
    ).toBeTruthy();
    expect(screen.getByRole('button', { name: /3 bedrooms/ })).toBeTruthy();
    expect(screen.getByText('Equipment rental')).toBeTruthy();
    expect(
      screen.getByRole('button', { name: 'Enter delivery address' }),
    ).toHaveProperty('disabled', false);
    fireEvent.click(
      screen.getByRole('button', { name: 'Enter delivery address' }),
    );
    expect(document.activeElement?.id).toBe('dropoff');
    expect(document.querySelector('.map-box')).toBeNull();
    expect(screen.queryByText('Equipment photo coming soon')).toBeNull();
    expect(
      follows(
        screen.getByRole('region', { name: 'Build your moving kit' }),
        screen.getByLabelText(DROP),
      ),
    ).toBe(true);
    expect(screen.getByRole('radio', { name: '4 days $99' })).toBeTruthy();
    expect(screen.getByRole('radio', { name: '1 week $129' })).toBeTruthy();
    expect(screen.getAllByRole('button', { name: /bedrooms/ })).toHaveLength(3);

    // the landing sections and the header links are there
    expect(document.getElementById('how-it-works')).toBeTruthy();
    const nav = screen.getByRole('navigation', { name: 'Page sections' });
    expect(within(nav).getAllByRole('link')).toHaveLength(2);
    expect(within(nav).queryByRole('link', { name: 'Get a quote' })).toBeNull();
  });
});

describe('quote screen, pricing and revealed', () => {
  it('keeps the estimate visible while awaiting the first route price', async () => {
    let release: (() => void) | undefined;
    stub(
      () =>
        new Promise<Response>((r) => {
          release = () => r(json(QUOTE));
        }),
    );
    render(<App />);
    await pick(DROP, 'drop st');
    await pick(PICK, 'pick rd');
    expect(await screen.findByText('Updating your price…')).toBeTruthy();
    expect(screen.getAllByRole('button', { name: /^Edit / })).toHaveLength(2);
    expect(screen.getByText('Equipment rental')).toBeTruthy();
    expect(
      screen.getByRole('button', { name: 'Pick delivery dates' }),
    ).toHaveProperty('disabled', true);
    expect(document.querySelector('.map-box')).toBeNull();
    await waitFor(() => expect(release).toBeDefined());
    release!();
    await priceHeading();
    expect(screen.queryByText('Updating your price…')).toBeNull();
  });

  it('keeps the controls in place and reveals a price with an optional map and itemized breakdown', async () => {
    stub();
    render(<App />);
    const options = screen.getByRole('region', {
      name: 'Build your moving kit',
    });
    const homeSize = within(options).getByRole('button', {
      name: /3 bedrooms/,
    });
    const checkout = screen.getByRole('button', {
      name: 'Enter delivery address',
    });
    await pick(DROP, 'drop st');
    await pick(PICK, 'pick rd');
    homeSize.focus();
    const heading = await priceHeading();
    expect(document.activeElement).toBe(homeSize);
    expect(screen.getByRole('region', { name: 'Build your moving kit' })).toBe(
      options,
    );
    expect(screen.getByRole('button', { name: 'Pick delivery dates' })).toBe(
      checkout,
    );
    expect(checkout).toHaveProperty('disabled', false);
    expect(screen.getByText('$115.00')).toBeTruthy();
    expect(
      screen.getByText('$25 deposit today').closest('.price-payment')
        ?.textContent,
    ).toContain(
      '$90 normally charged within one business day after we deliver',
    );
    expect(
      screen.getByText('View route map').closest('details'),
    ).toHaveProperty('open', false);
    expect(screen.getByText('Tax').closest('details')).toBeNull();
    expect(screen.getByText('Starter kit').closest('.price-card')).toBeTruthy();
    expect(document.querySelector('.map-box')).toBeNull();
    expect(follows(options, heading)).toBe(true);
    expect(follows(checkout, document.querySelector('.landing')!)).toBe(true);
  });

  it('fills editable pack counts from a priced home-size preset before quoting', async () => {
    stub();
    render(<App />);
    await screen.findByRole('radio', { name: '1 week $129' });
    const preset = screen.getByRole('button', {
      name: /3 bedrooms.*35 large totes.*\+\$40/,
    });
    fireEvent.click(preset);
    const count = screen.getByRole('spinbutton', {
      name: 'Big tote packs count',
    }) as HTMLInputElement;
    expect(count.value).toBe('2');
    expect(count.closest('.addon')?.textContent).toContain('35 big totes');
    expect(preset.getAttribute('aria-pressed')).toBe('true');
    expect(screen.getByText('$169.00')).toBeTruthy();
    fireEvent.input(count, { target: { value: '3' } });
    expect(preset.getAttribute('aria-pressed')).toBe('false');
    expect(count.closest('.addon')?.textContent).toContain('40 big totes');
    expect(screen.getByText('$189.00')).toBeTruthy();
  });

  it('has no header Get a quote button on the quote step, keeping the section links', async () => {
    stub();
    render(<App />);
    const nav = screen.getByRole('navigation', { name: 'Page sections' });
    expect(within(nav).queryByRole('link', { name: 'Get a quote' })).toBeNull();
    expect(within(nav).getAllByRole('link')).toHaveLength(2);
    await pick(DROP, 'drop st');
    await pick(PICK, 'pick rd');
    await priceHeading();
    expect(within(nav).queryByRole('link', { name: 'Get a quote' })).toBeNull();
    expect(within(nav).getAllByRole('link')).toHaveLength(2);
  });

  it('Edit re-opens the field in place, prefilled, and a new address re-prices', async () => {
    const bodies = stub((b) =>
      json({
        ...QUOTE,
        totalCents: (b.dropoff as { lat: number }).lat === 39.0 ? 20000 : 11500,
      }),
    );
    render(<App />);
    await pick(DROP, 'drop st');
    await pick(PICK, 'pick rd');
    await priceHeading();
    expect(bodies).toHaveLength(1);

    fireEvent.click(
      screen.getByRole('button', { name: 'Edit delivery address' }),
    );
    const field = screen.getByLabelText(DROP) as HTMLInputElement;
    expect(field.value).toBe(PLACES.d1.label);
    expect(document.activeElement).toBe(field);
    // the pickup stays collapsed
    expect(
      screen.getByRole('button', { name: 'Edit collection address' }),
    ).toBeTruthy();

    await pick(DROP, 'new dr');
    await within(
      await screen.findByRole('region', { name: 'Your price' }),
    ).findByText('$200.00');
    expect(bodies).toHaveLength(2);
    expect(bodies[1].dropoff).toEqual({ lat: 39.0, lng: -84.2 });
    // collapsed again with the new address
    expect(screen.queryByLabelText(DROP)).toBeNull();
    expect(document.querySelector('.addr-value')?.textContent).toBe(
      PLACES.d2.label,
    );
  });

  it('collapses an opened field again when focus leaves it with the address unchanged', async () => {
    stub();
    render(<App />);
    await pick(DROP, 'drop st');
    await pick(PICK, 'pick rd');
    await priceHeading();
    fireEvent.click(
      screen.getByRole('button', { name: 'Edit collection address' }),
    );
    const field = screen.getByLabelText(PICK);
    fireEvent.focusOut(field, { relatedTarget: null });
    await waitFor(() => expect(screen.queryByLabelText(PICK)).toBeNull());
    expect(
      screen.getByRole('button', { name: 'Edit collection address' }),
    ).toBeTruthy();
  });

  it('with self-return, reveals after the drop-off alone and shows one summary row', async () => {
    const bodies = stub();
    render(<App />);
    fireEvent.click(screen.getByRole('switch', { name: /return it myself/ }));
    expect(bodies).toHaveLength(0);
    await pick(DROP, 'drop st');
    await priceHeading();
    expect(bodies).toHaveLength(1);
    expect(bodies[0]).toMatchObject({ selfReturn: true });
    expect(bodies[0]).not.toHaveProperty('pickup');
    const visible = [...document.querySelectorAll('.addr-row')].filter(
      (r) => !r.closest('[hidden]'),
    );
    expect(visible).toHaveLength(1);
    expect(visible[0].textContent).toContain('Delivery');
    const sw = screen.getByRole('switch', { name: /return it myself/ });
    expect(sw.getAttribute('aria-checked')).toBe('true');
  });

  it('keeps the out_of_area message, with the addresses collapsed', async () => {
    stub(() => json({ error: 'out_of_area' }, 422));
    render(<App />);
    await pick(DROP, 'drop st');
    await pick(PICK, 'pick rd');
    expect(
      await screen.findByText('That address is outside our delivery area.'),
    ).toBeTruthy();
    expect(screen.getAllByRole('button', { name: /^Edit / })).toHaveLength(2);
    expect(screen.getByText('Equipment rental')).toBeTruthy();
    // Edit still works to fix the address
    fireEvent.click(
      screen.getByRole('button', { name: 'Edit delivery address' }),
    );
    expect((screen.getByLabelText(DROP) as HTMLInputElement).value).toBe(
      PLACES.d1.label,
    );
  });
});

describe('quote screen, re-pricing', () => {
  const region = () => screen.getByRole('region', { name: 'Your price' });

  it('keeps the price, map and options on screen while a re-price loads', async () => {
    let hold: ((r: Response) => void) | undefined;
    let n = 0;
    stub(() => {
      if (++n === 1) return json(QUOTE);
      return new Promise<Response>((r) => (hold = r));
    });
    render(<App />);
    await pick(DROP, 'drop st');
    await pick(PICK, 'pick rd');
    await priceHeading();
    const map = screen.getByText('View route map');
    const total = within(region()).getByText('$115.00');
    fireEvent.click(screen.getByRole('radio', { name: '2 weeks $179' }));
    await waitFor(() => expect(hold).toBeDefined());
    // still there, same nodes and marked busy, with a note
    expect(screen.getByText('View route map')).toBe(map);
    expect(within(region()).getByText('$115.00')).toBe(total);
    expect(screen.getByText('Last quoted total')).toBeTruthy();
    expect(screen.getByText('Updating your price…')).toBeTruthy();
    expect(
      screen.getByRole('region', { name: 'Build your moving kit' }),
    ).toBeTruthy();
    hold!(json({ ...QUOTE, totalCents: 15000 }));
    await within(region()).findByText('$150.00');
    expect(screen.queryByText('Updating your price…')).toBeNull();
    expect(screen.getByText('View route map')).toBe(map);
  });

  it('keeps the old price while an address is edited and re-prices on the new one', async () => {
    stub();
    render(<App />);
    await pick(DROP, 'drop st');
    await pick(PICK, 'pick rd');
    await priceHeading();
    const map = screen.getByText('View route map');
    fireEvent.click(
      screen.getByRole('button', { name: 'Edit delivery address' }),
    );
    fireEvent.input(screen.getByLabelText(DROP), { target: { value: 'new' } });
    expect(within(region()).getByText('$115.00')).toBeTruthy();
    expect(screen.getByText('Last quoted total')).toBeTruthy();
    expect(screen.getByText('View route map')).toBe(map);
    expect(screen.queryByText('Updating your price…')).toBeNull();
  });

  it('keeps the options and shows the error, not the old total, when a re-price fails', async () => {
    let n = 0;
    const bodies = stub(() => {
      n++;
      if (n === 2) return json({ error: 'out_of_area' }, 422);
      return json(QUOTE);
    });
    render(<App />);
    await pick(DROP, 'drop st');
    await pick(PICK, 'pick rd');
    await priceHeading();
    fireEvent.click(screen.getByRole('radio', { name: '2 weeks $179' }));
    expect(
      await screen.findByText('That address is outside our delivery area.'),
    ).toBeTruthy();
    expect(within(region()).queryByText('$115.00')).toBeNull();
    expect(document.querySelector('.map-box')).toBeNull();
    // no stale total in the sticky bar either
    expect(
      screen.getByRole('button', { name: 'Pick delivery dates' }),
    ).toHaveProperty('disabled', true);
    // the options stay, so the plan can be changed back and priced again
    fireEvent.click(screen.getByRole('radio', { name: '1 week $129' }));
    await within(region()).findByText('$115.00');
    expect(bodies).toHaveLength(3);
    expect(
      screen.queryByText('That address is outside our delivery area.'),
    ).toBeNull();
  });
});

describe('quote screen, step action and edit focus', () => {
  const dates = () =>
    screen.getByRole('button', { name: 'Pick delivery dates' });

  it('disables Pick delivery dates, with a reason, while an address is edited or the price loads', async () => {
    let hold: ((r: Response) => void) | undefined;
    let n = 0;
    stub(() => {
      if (++n === 1) return json(QUOTE);
      return new Promise<Response>((r) => (hold = r));
    });
    render(<App />);
    await pick(DROP, 'drop st');
    await pick(PICK, 'pick rd');
    await priceHeading();
    await waitFor(() => expect(dates().hasAttribute('disabled')).toBe(false));

    // re-pricing
    fireEvent.click(screen.getByRole('radio', { name: '2 weeks $179' }));
    await waitFor(() => expect(hold).toBeDefined());
    expect(dates().hasAttribute('disabled')).toBe(true);
    const help = document.getElementById(
      dates().getAttribute('aria-describedby')!,
    );
    expect(help?.textContent).toBe('Updating your price…');
    fireEvent.click(dates());
    expect(window.location.search).toBe('');
    hold!(json(QUOTE));
    await waitFor(() => expect(dates().hasAttribute('disabled')).toBe(false));
    expect(
      document.getElementById(dates().getAttribute('aria-describedby')!)
        ?.textContent,
    ).toBe('$115.00');

    // editing an address
    fireEvent.click(
      screen.getByRole('button', { name: 'Edit delivery address' }),
    );
    expect(dates().hasAttribute('disabled')).toBe(true);
    expect(
      document.getElementById(dates().getAttribute('aria-describedby')!)
        ?.textContent,
    ).toBe('Choose or cancel the address change to continue.');
    fireEvent.click(dates());
    expect(window.location.search).toBe('');
  });

  it('keeps an opened field open when focus moves inside its own slot', async () => {
    stub();
    render(<App />);
    await pick(DROP, 'drop st');
    await pick(PICK, 'pick rd');
    await priceHeading();
    fireEvent.click(
      screen.getByRole('button', { name: 'Edit collection address' }),
    );
    const field = screen.getByLabelText(PICK);
    const slot = field.closest('.slot')!;
    fireEvent.blur(field, { relatedTarget: slot.querySelector('ul') ?? slot });
    await new Promise((r) => setTimeout(r, 30));
    expect(screen.getByLabelText(PICK)).toBeTruthy();
  });

  it('keeps an opened field open on blur once its address was cleared', async () => {
    stub();
    render(<App />);
    await pick(DROP, 'drop st');
    await pick(PICK, 'pick rd');
    await priceHeading();
    fireEvent.click(
      screen.getByRole('button', { name: 'Edit collection address' }),
    );
    fireEvent.input(screen.getByLabelText(PICK), { target: { value: '' } });
    fireEvent.focusOut(screen.getByLabelText(PICK), { relatedTarget: null });
    await new Promise((r) => setTimeout(r, 30));
    expect(screen.getByLabelText(PICK)).toBeTruthy();
  });

  it('while editing, says to choose the new address, not that the price is updating', async () => {
    stub();
    render(<App />);
    await pick(DROP, 'drop st');
    await pick(PICK, 'pick rd');
    await priceHeading();
    fireEvent.click(
      screen.getByRole('button', { name: 'Edit delivery address' }),
    );
    fireEvent.input(screen.getByLabelText(DROP), { target: { value: 'new' } });
    expect(
      screen.getByText('Choose or cancel the address change to continue.'),
    ).toBeTruthy();
    expect(screen.queryByText('Updating your price…')).toBeNull();
  });

  it('keeps the edited field open even if blur fires from the removed Edit button', async () => {
    stub();
    render(<App />);
    await pick(DROP, 'drop st');
    await pick(PICK, 'pick rd');
    await priceHeading();
    const editBtn = screen.getByRole('button', {
      name: 'Edit delivery address',
    });
    const slot = editBtn.closest('.slot')!;
    editBtn.focus();
    fireEvent.click(editBtn);
    // Simulate Chromium firing a capture-phase blur with relatedTarget=null when .addr-edit unmounts.
    slot.dispatchEvent(new FocusEvent('blur', { relatedTarget: null }));
    const field = screen.getByLabelText(DROP) as HTMLInputElement;
    expect(field).toBeTruthy();
    expect(document.activeElement).toBe(field);
  });

  it('leaves edit mode when focus Tabs from the unchanged address to Cancel and then out', async () => {
    stub();
    render(<App />);
    await pick(DROP, 'drop st');
    await pick(PICK, 'pick rd');
    await priceHeading();
    fireEvent.click(
      screen.getByRole('button', { name: 'Edit delivery address' }),
    );
    const field = screen.getByLabelText(DROP);
    const cancel = screen.getByRole('button', { name: 'Cancel' });
    const outside = screen.getByRole('button', {
      name: 'Edit collection address',
    });
    // Tab from the input to Cancel stays inside the editor.
    field.focus();
    fireEvent.focusOut(field, { relatedTarget: cancel });
    cancel.focus();
    expect(screen.getByLabelText(DROP)).toBeTruthy();
    // Tab on out of Cancel closes the editor, with the address unchanged.
    fireEvent.focusOut(cancel, { relatedTarget: outside });
    await waitFor(() => expect(screen.queryByLabelText(DROP)).toBeNull());
    expect(document.querySelector('.addr-value')?.textContent).toBe(
      PLACES.d1.label,
    );
  });

  it('Cancel while editing restores the previous address and closes the field', async () => {
    stub();
    render(<App />);
    await pick(DROP, 'drop st');
    await pick(PICK, 'pick rd');
    await priceHeading();
    fireEvent.click(
      screen.getByRole('button', { name: 'Edit delivery address' }),
    );
    fireEvent.input(screen.getByLabelText(DROP), { target: { value: 'typo' } });
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(screen.queryByLabelText(DROP)).toBeNull();
    expect(
      screen.getByRole('button', { name: 'Edit delivery address' }),
    ).toBeTruthy();
    expect(document.querySelector('.addr-value')?.textContent).toBe(
      PLACES.d1.label,
    );
  });

  it('offers a working Try again button when a quote fails transiently', async () => {
    let n = 0;
    const bodies = stub(() =>
      ++n === 1 ? json({ error: 'route_unavailable' }, 502) : json(QUOTE),
    );
    render(<App />);
    await pick(DROP, 'drop st');
    await pick(PICK, 'pick rd');
    expect(
      await screen.findByText(
        "We couldn't price that route right now. Try again in a moment.",
      ),
    ).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
    await priceHeading();
    expect(bodies).toHaveLength(2);
  });

  it('blocks an older quote before exposing a total, map or dates', async () => {
    stub(() =>
      json({
        ...QUOTE,
        pricingModel: undefined,
        trips: [{ kind: 'dropoff', freePath: [], paidPath: [] }],
      }),
    );
    render(<App />);
    await pick(DROP, 'drop st');
    await pick(PICK, 'pick rd');
    expect(
      await screen.findByText(/Reload this page to get a current quote/),
    ).toBeTruthy();
    expect(screen.queryByText('Your total, all in')).toBeNull();
    expect(screen.queryByText('View route map')).toBeNull();
    expect(
      screen.getByRole('button', { name: 'Pick delivery dates' }),
    ).toHaveProperty('disabled', true);
  });

  it('shows the fallback when an older server omits delivery zones', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn((url: string) =>
        Promise.resolve(
          url === '/api/pricing'
            ? json({ ...PRICING, deliveryZones: undefined })
            : new Response(null, { status: 204 }),
        ),
      ),
    );
    render(<App />);
    expect(await screen.findByText(/couldn't load live pricing/)).toBeTruthy();
    expect(screen.getByRole('radio', { name: '1 week $65' })).toBeTruthy();
  });

  it('shows an error and Retry button when /api/pricing fails, restoring self-pickup on retry', async () => {
    let pricingFails = true;
    vi.stubGlobal(
      'fetch',
      vi.fn((url: string) => {
        if (url === '/api/events')
          return Promise.resolve(new Response(null, { status: 204 }));
        if (url === '/api/pricing') {
          if (pricingFails)
            return Promise.resolve(json({ error: 'down' }, 500));
          return Promise.resolve(
            json({
              ...PRICING,
              selfPickupAvailable: true,
              handoffLabel: 'Amelia lot',
            }),
          );
        }
        return Promise.reject(new Error(`unexpected ${url}`));
      }),
    );
    render(<App />);
    expect(
      await screen.findByText(/couldn't load live pricing or self-pickup/),
    ).toBeTruthy();
    expect(
      screen.queryByRole('switch', { name: /pick it up myself/ }),
    ).toBeNull();
    pricingFails = false;
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
    expect(
      await screen.findByRole('switch', { name: /pick it up myself/ }),
    ).toBeTruthy();
    expect(
      screen.queryByText(/couldn't load live pricing or self-pickup/),
    ).toBeNull();
  });
});

describe('quote screen, saved snapshot', () => {
  const saved = () => {
    const raw = sessionStorage.getItem('rb.quote.v2');
    return raw ? (JSON.parse(raw) as Record<string, unknown>) : null;
  };

  it('saves only a settled quote for the current inputs, never one priced for another plan', async () => {
    let hold: ((r: Response) => void) | undefined;
    let n = 0;
    stub(() => {
      if (++n === 1) return json(QUOTE);
      return new Promise<Response>((r) => (hold = r));
    });
    render(<App />);
    await pick(DROP, 'drop st');
    await pick(PICK, 'pick rd');
    await priceHeading();
    await waitFor(() => expect(saved()?.plan).toBe('1w'));
    // The plan is switched and its price is in flight: the old plan's snapshot must not be restorable.
    fireEvent.click(screen.getByRole('radio', { name: '2 weeks $179' }));
    await waitFor(() => expect(hold).toBeDefined());
    await waitFor(() => expect(saved()).toBeNull());
    hold!(json({ ...QUOTE, totalCents: 15000 }));
    await waitFor(() => expect(saved()?.plan).toBe('2w'));
    expect((saved()?.result as { totalCents: number }).totalCents).toBe(15000);
  });

  it.each(['1w', '4d'])(
    'restores a fresh %s quote and drops it once expired',
    async (plan) => {
      stub();
      const first = render(<App />);
      await pick(DROP, 'drop st');
      await pick(PICK, 'pick rd');
      await priceHeading();
      await waitFor(() => expect(saved()).not.toBeNull());
      if (plan === '4d') {
        fireEvent.click(screen.getByRole('radio', { name: '4 days $99' }));
        await waitFor(() => expect(saved()?.plan).toBe('4d'));
      }
      const old = { ...saved(), savedAt: Date.now() - 31 * 60 * 1000 };
      sessionStorage.setItem('rb.quote.v2', JSON.stringify(old));
      first.unmount();
      window.history.replaceState(null, '', '/?step=dates');
      stub();
      render(<App />);
      await screen.findByText(/Your quote stays in the tab where you started/);
      // The expired entry is deleted, not just ignored.
      expect(sessionStorage.getItem('rb.quote.v2')).toBeNull();
      // A fresh one is restored.
      cleanup();
      window.history.replaceState(null, '', '/?step=dates');
      sessionStorage.setItem(
        'rb.quote.v2',
        JSON.stringify({ ...old, savedAt: Date.now() - 5 * 60 * 1000 }),
      );
      render(<App />);
      expect(await screen.findByText('Step 2 of 3 · Dates')).toBeTruthy();
    },
  );

  it('keeps the original timestamp of a restored quote, so it still expires 30 minutes after it was quoted', async () => {
    stub();
    const first = render(<App />);
    await pick(DROP, 'drop st');
    await pick(PICK, 'pick rd');
    await priceHeading();
    await waitFor(() => expect(saved()).not.toBeNull());
    const quotedAt = Date.now() - 25 * 60 * 1000;
    sessionStorage.setItem(
      'rb.quote.v2',
      JSON.stringify({ ...saved(), savedAt: quotedAt }),
    );
    first.unmount();
    cleanup();
    window.history.replaceState(null, '', '/?step=dates');
    stub();
    render(<App />);
    expect(await screen.findByText('Step 2 of 3 · Dates')).toBeTruthy();
    // Restoring and re-saving (pricing lands, the page re-renders) never re-stamps it with the current time.
    await new Promise((r) => setTimeout(r, 50));
    expect(saved()?.savedAt).toBe(quotedAt);
  });
});
