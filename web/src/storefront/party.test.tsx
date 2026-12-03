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
import {
  partyCollectionDays,
  partyOptions,
  partyDeliveryDays,
} from './DatePicker';
import { itemsForGuests } from './PartyPicker';
import { resetSource } from '../source';

vi.mock('../shared/map', () => ({
  createMap: () => ({ setTrips() {}, fitToContent() {}, destroy() {} }),
}));

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status });

const PARTY_PRICING = {
  deliveryZones: [
    {
      maxRoadMiles: 12,
      legCents: 2500,
      standardPairCents: 4500,
      flexPairCents: 3800,
    },
  ],
  perMileCents: 200,
  reviewRoadMiles: 30,
  baseCents: 13900,
  selfPickupAvailable: false,
  depositCents: 2500,
  plans: [{ code: '1w', name: '1-week rental', extraCents: 0, days: 7 }],
  addOns: [],
  party: {
    items: {
      chairs: { label: 'White folding chair', priceCents: 325, max: 48 },
      tables6: { label: '6 ft folding table', priceCents: 1400, max: 8 },
      coolers: { label: 'Large cooler', priceCents: 1500, max: 4 },
      fourInARow: { label: 'Giant Four-in-a-Row', priceCents: 3500, max: 1 },
      stackingBlocks: {
        label: 'Giant Stacking Blocks',
        priceCents: 3500,
        max: 1,
      },
    },
    minOrderCents: 5000,
    pickupMinimumCents: 3500,
  },
  version: 'v',
  termsVersion: '2026-12-01.draft',
};

const QUOTE = {
  lines: [],
  trips: [],
  subtotalCents: 14800,
  taxCents: 0,
  totalCents: 15799,
  depositCents: 2500,
  dueLaterCents: 13299,
  needsReview: false,
  pricingModel: 'visit-zones',
  pricingVersion: 'v1',
};

const day = (date: string, windows: [string, string, number][]) => ({
  date,
  windows: windows.map(([id, label, endMinute]) => ({ id, label, endMinute })),
  available: true,
  fits: true,
  pickupFits: true,
});
// 2026-12-12 is a Saturday.
const DAYS = [
  day('2026-12-11', [['fri-pm', 'Fri 5–8 PM', 1200]]),
  day('2026-12-12', [
    ['sat-am', 'Sat 8–11 AM', 660],
    ['sat-pm', 'Sat 1–4 PM', 960],
  ]),
  day('2026-12-13', [['sun-pm', 'Sun 1–4 PM', 960]]),
  day('2026-12-14', [['mon-pm', 'Mon 5–8 PM', 1200]]),
];

function stub(
  pricing: unknown = PARTY_PRICING,
  days: ((typeof DAYS)[number] & { shortages?: { tables6: number } })[] = DAYS,
) {
  const bodies: Record<string, unknown[]> = {};
  const urls: string[] = [];
  const f = vi.fn((url: string, init?: RequestInit) => {
    urls.push(url);
    if (init?.body) (bodies[url] ??= []).push(JSON.parse(String(init.body)));
    if (url === '/api/events')
      return Promise.resolve(new Response(null, { status: 204 }));
    if (url === '/api/pricing')
      return Promise.resolve(
        typeof pricing === 'function' ? pricing() : json(pricing),
      );
    if (url === '/api/map-config') return Promise.resolve(json({}, 503));
    if (url.startsWith('/api/places/suggest'))
      return Promise.resolve(
        json({
          suggestions: [{ placeId: 'd1', label: '10 Drop St, Batavia' }],
        }),
      );
    if (url.startsWith('/api/places/'))
      return Promise.resolve(
        json({
          placeId: 'd1',
          label: '10 Drop St, Batavia',
          lat: 39.07,
          lng: -84.17,
        }),
      );
    if (url === '/api/quote') return Promise.resolve(json(QUOTE));
    if (url.startsWith('/api/availability'))
      return Promise.resolve(json({ days }));
    if (url === '/api/holds')
      return Promise.resolve(
        json({ holdId: 'h1', expiresAt: '2099-01-01T00:00:00Z' }, 201),
      );
    if (url.startsWith('/api/holds/'))
      return Promise.resolve(new Response(null, { status: 204 }));
    return Promise.reject(new Error(`unexpected ${url}`));
  });
  vi.stubGlobal('fetch', f);
  return { bodies, urls };
}

function expectPartyCounts(chairs: number, tables: number, coolers: number) {
  expect(
    (screen.getByLabelText('White folding chair count') as HTMLInputElement)
      .value,
  ).toBe(String(chairs));
  expect(
    (screen.getByLabelText('6 ft folding table count') as HTMLInputElement)
      .value,
  ).toBe(String(tables));
  expect(
    (screen.getByLabelText('Add a cooler count') as HTMLInputElement).value,
  ).toBe(String(coolers));
}

beforeEach(() => {
  resetTracking();
  resetSource();
  window.sessionStorage.clear();
  window.localStorage.clear();
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  window.history.replaceState(null, '', '/');
});

describe('party date rules', () => {
  it('includes a window ending exactly at noon regardless of its label', () => {
    const date = '2026-12-12';
    const options = partyDeliveryDays(
      [
        day(date, [
          ['early', 'Handoff', 720],
          ['late', 'Handoff', 721],
        ]),
      ],
      date,
    );
    expect(options[0].windows.map((w) => w.id)).toEqual(['early']);
  });

  it('offers Friday, Saturday and Sunday parties that fit', () => {
    const opts = partyOptions(DAYS);
    expect(opts.map((o) => o.day.date)).toEqual([
      '2026-12-11',
      '2026-12-12',
      '2026-12-13',
    ]);
    // Saturday can deliver Friday evening and collect Sunday or Monday.
    expect(opts[1].enabled).toBe(true);
    // Friday has no Thursday delivery or Friday-morning window in this data.
    expect(opts[0].enabled).toBe(false);
  });

  it('fills the steppers from a guest count', () => {
    expect(itemsForGuests(16, PARTY_PRICING.party)).toEqual({
      chairs: 16,
      tables6: 4,
      coolers: 0,
      fourInARow: 0,
      stackingBlocks: 0,
    });
    expect(itemsForGuests(80, PARTY_PRICING.party).chairs).toBe(48);
  });
});

describe('party rentals', () => {
  it('hides the switch when the price list has no party items', async () => {
    stub({ ...PARTY_PRICING, party: undefined });
    window.history.replaceState(null, '', '/?rent=party');
    render(<App />);
    expect(
      await screen.findByRole('heading', {
        level: 1,
        name: /moving tote rentals/i,
      }),
    ).toBeTruthy();
    expect(screen.queryByRole('radiogroup', { name: /renting/ })).toBeNull();
  });

  it('shows the switch and swaps to party from ?rent=party', async () => {
    stub();
    window.history.replaceState(null, '', '/?rent=party');
    render(<App />);
    expect(
      await screen.findByRole('heading', { name: 'Choose your equipment' }),
    ).toBeTruthy();
    const guide = screen.getByRole('region', {
      name: 'Plan your party rental',
    });
    expect(within(guide).getByText(/clear a ground-level spot/)).toBeTruthy();
    expect(within(guide).queryByText(/meet Daywagon at your car/)).toBeNull();
    expect(
      screen
        .getByRole('region', { name: 'Choose your equipment' })
        .compareDocumentPosition(guide) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
    const partyAddress = screen.getByLabelText('Party address');
    expect(partyAddress).toBeTruthy();
    const partyEquipment = screen.getByRole('region', {
      name: 'Choose your equipment',
    });
    expect(
      partyEquipment.compareDocumentPosition(partyAddress) &
        Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
    expect(
      screen
        .getByRole('button', { name: /^16 guests/ })
        .getAttribute('aria-pressed'),
    ).toBe('true');
    expect(
      within(partyEquipment).getByText('Equipment subtotal').parentElement
        ?.textContent,
    ).toBe('Equipment subtotal $108');
    expect(screen.queryByText('$40.00')).toBeNull();
    expect(
      screen.getByText(/Party dates run Friday through Sunday/),
    ).toBeTruthy();
    expect(
      screen.getAllByLabelText(/Collection address/)[0].closest('.slot'),
    ).toHaveProperty('hidden', true);
    fireEvent.click(await screen.findByRole('radio', { name: /Moving totes/ }));
    expect(
      await screen.findByRole('heading', { name: 'Build your moving kit' }),
    ).toBeTruthy();
    expect(
      screen.getByRole('heading', { name: 'Pack and move yourself' }),
    ).toBeTruthy();
    expect(
      screen.queryByRole('region', { name: 'Plan your party rental' }),
    ).toBeNull();
    expect(window.location.search).toContain('rent=moving');
  });

  it('keeps a settled moving quote when party pricing recovers', async () => {
    let pricingFails = true;
    const { bodies } = stub(() =>
      pricingFails ? json({}, 503) : json(PARTY_PRICING),
    );
    render(<App />);
    await screen.findByText(/couldn't load live pricing/);
    fireEvent.click(screen.getByRole('switch', { name: /return it myself/ }));
    fireEvent.input(
      screen.getByRole('combobox', { name: /Delivery address/ }),
      {
        target: { value: '10 Drop' },
      },
    );
    fireEvent.click(await screen.findByRole('option'));
    await screen.findByText('Your total, all in');

    pricingFails = false;
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
    await screen.findByRole('radio', { name: /Party tables & chairs/ });
    expect(
      screen.getByRole('button', { name: /Pick delivery dates/ }),
    ).toHaveProperty('disabled', false);
    expect(screen.queryByText('Updating your price…')).toBeNull();
    expect(bodies['/api/quote']).toHaveLength(1);
  });

  it('adjusts only the short item in the untouched party preset', async () => {
    const { bodies } = stub(PARTY_PRICING, [
      { ...DAYS[1], fits: false, available: false, shortages: { tables6: 2 } },
      DAYS[2],
    ]);
    window.history.replaceState(null, '', '/?rent=party');
    render(<App />);
    fireEvent.input(await screen.findByLabelText('Party address'), {
      target: { value: '10 Drop' },
    });
    fireEvent.click(await screen.findByRole('option'));
    await screen.findByText('Your total, all in');
    fireEvent.click(
      await screen.findByRole('button', { name: /Check dates for/ }),
    );
    await screen.findByText('1. Party day');
    fireEvent.click(
      await screen.findByRole('button', {
        name: /Saturday, December 12 Sold out/,
      }),
    );
    fireEvent.click(screen.getByRole('button', { name: 'Use 2 6 ft tables' }));

    expectPartyCounts(16, 2, 0);
    await waitFor(() => expect(bodies['/api/quote']).toHaveLength(2));
    expect(
      bodies['/api/quote'].map((body) => (body as { items: unknown }).items),
    ).toEqual([
      { chairs: 16, tables6: 4 },
      { chairs: 16, tables6: 2 },
    ]);
  });

  it('prices party games as add-ons and carries them through the hold', async () => {
    const { bodies, urls } = stub();
    window.history.replaceState(null, '', '/?rent=party');
    render(<App />);
    expect(await screen.findAllByText('$35 for the weekend')).toHaveLength(2);
    for (const name of [
      'White folding chair count',
      '6 ft folding table count',
    ]) {
      fireEvent.input(screen.getByLabelText(name), { target: { value: '0' } });
    }
    fireEvent.click(screen.getByRole('radio', { name: /Moving totes/i }));
    fireEvent.click(
      screen.getByRole('radio', { name: /Party tables & chairs/i }),
    );
    expect(screen.getByText('No chairs or tables selected.')).toBeTruthy();
    fireEvent.click(
      screen.getByRole('button', { name: 'Add a giant four-in-a-row set' }),
    );
    fireEvent.click(
      screen.getByRole('button', { name: 'Add a giant stacking block set' }),
    );
    expect(
      screen.getByText('Choose at least one chair or table to continue.'),
    ).toBeTruthy();
    expect(bodies['/api/quote']).toBeUndefined();
    fireEvent.click(await screen.findByRole('button', { name: /^16 guests/ }));
    expect(screen.getByText('$178')).toBeTruthy();
    fireEvent.input(screen.getByLabelText('Party address'), {
      target: { value: '10 Drop' },
    });
    fireEvent.click(await screen.findByRole('option'));

    await waitFor(() => expect(bodies['/api/quote']).toBeTruthy());
    expect(bodies['/api/quote'][0]).toMatchObject({
      product: 'party',
      items: { chairs: 16, tables6: 4, fourInARow: 1, stackingBlocks: 1 },
      plan: 'party-weekend',
      selfReturn: false,
      dropoff: { lat: 39.07, lng: -84.17 },
      dropoffPlaceId: 'd1',
    });
    expect(
      (bodies['/api/quote'][0] as { items: Record<string, number> }).items,
    ).not.toHaveProperty('coolers');

    fireEvent.click(
      await screen.findByRole('button', { name: /Check dates for/ }),
    );
    await screen.findByText('1. Party day');
    const order = screen.getByRole('region', { name: 'Your rental' });
    expect(
      within(order).getByText(
        '16 chairs, 4 6 ft tables, 1 giant four-in-a-row set, 1 giant stacking block set',
      ),
    ).toBeTruthy();
    expect(within(order).getByText(/Fri–Sun party dates/)).toBeTruthy();
    const avail = urls.find((u) => u.startsWith('/api/availability'))!;
    expect(avail).toContain('product=party');
    expect(avail).toContain('chairs=16');
    expect(avail).toContain('tables6=4');
    expect(avail).toContain('fourInARow=1');
    expect(avail).toContain('stackingBlocks=1');
    expect(avail).not.toContain('bigTotes');

    fireEvent.click(
      screen.getByRole('button', { name: 'Saturday, December 12' }),
    );
    fireEvent.click(
      await screen.findByRole('button', {
        name: 'Delivery Fri Dec 11, 5–8 PM',
      }),
    );
    fireEvent.click(
      await screen.findByRole('button', {
        name: 'Collection Sun Dec 13, 1–4 PM',
      }),
    );
    const schedule = within(
      screen.getByRole('region', { name: 'Your schedule' }),
    );
    const [delivery, event, collection] = schedule.getAllByRole('listitem');
    expect(within(delivery).getByText('10 Drop St, Batavia')).toBeTruthy();
    expect(within(event).getByText('Party day · event')).toBeTruthy();
    expect(within(event).getByText('Saturday, December 12')).toBeTruthy();
    expect(within(collection).getByText('10 Drop St, Batavia')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Hold these dates' }));
    await waitFor(() => expect(bodies['/api/holds']).toBeTruthy());
    expect(bodies['/api/holds'][0]).toMatchObject({
      product: 'party',
      items: { chairs: 16, tables6: 4, fourInARow: 1, stackingBlocks: 1 },
      partyDate: '2026-12-12',
      plan: 'party-weekend',
      dropoffDate: '2026-12-11',
      dropoffWindow: 'fri-pm',
      pickupDate: '2026-12-13',
      pickupWindow: 'sun-pm',
    });

    // The details step asks the three party questions.
    expect(
      await screen.findByLabelText('Where should we leave it?'),
    ).toBeTruthy();
    expect(screen.getByLabelText(/Party start time/)).toBeTruthy();
  });

  it('shows unit prices, editable counts, equipment subtotal and visit rates before a route quote', async () => {
    const { bodies } = stub({ ...PARTY_PRICING, selfPickupAvailable: true });
    window.history.replaceState(null, '', '/?rent=party');
    render(<App />);
    expect(
      await screen.findByRole('radio', {
        name: /Moving totes.*\$139 \/ week/,
      }),
    ).toBeTruthy();
    expect(
      screen.getByRole('radio', {
        name: /Party tables & chairs.*Chairs \$3\.25 each.*Tables \$14 each/,
      }),
    ).toBeTruthy();
    expect(screen.getByText('Delivery and collection prices')).toBeTruthy();
    fireEvent.click(screen.getByRole('switch', { name: /pick up and return/ }));
    expect(
      screen.getByText('$50 equipment minimum for delivery.'),
    ).toBeTruthy();
    const equipment = screen.getByRole('region', {
      name: 'Choose your equipment',
    });
    fireEvent.input(screen.getByLabelText('White folding chair count'), {
      target: { value: '0' },
    });
    fireEvent.input(
      within(equipment).getByRole('spinbutton', {
        name: '6 ft folding table count',
      }),
      { target: { value: '2' } },
    );
    fireEvent.input(
      within(equipment).getByRole('spinbutton', { name: 'Add a cooler count' }),
      { target: { value: '1' } },
    );
    expect(within(equipment).getByText('$43')).toBeTruthy();
    expect(screen.getByText('$43.00')).toBeTruthy();
    expect(bodies['/api/quote']).toBeUndefined();
    const summary = screen.getByText(
      'We do both. We deliver to your event address and collect from the same place.',
    );
    fireEvent.click(screen.getByRole('switch', { name: /pick up and return/ }));
    expect(summary.textContent).toMatch(/^You pick up and return at /);
    expect(
      screen.getByText('$35 equipment minimum for pick-up and return.'),
    ).toBeTruthy();
    expect(screen.queryByText(/flat for delivery and collection/)).toBeNull();
    expect(screen.queryByText('View route map')).toBeNull();
  });

  it('defaults to the capped preset from pricing with no extras', async () => {
    stub({
      ...PARTY_PRICING,
      party: {
        ...PARTY_PRICING.party,
        items: {
          ...PARTY_PRICING.party.items,
          chairs: { ...PARTY_PRICING.party.items.chairs, max: 10 },
          tables6: { ...PARTY_PRICING.party.items.tables6, max: 2 },
        },
      },
    });
    window.history.replaceState(null, '', '/?rent=party');
    render(<App />);
    expect(
      (await screen.findByRole('button', { name: /^16 guests/ })).getAttribute(
        'aria-pressed',
      ),
    ).toBe('true');
    expectPartyCounts(10, 2, 0);
    for (const name of [
      'Giant Four-in-a-Row count',
      'Giant Stacking Blocks count',
    ]) {
      expect((screen.getByLabelText(name) as HTMLInputElement).value).toBe('0');
    }
  });

  it('restores a custom party from dates and keeps edits across rental switches', async () => {
    const { bodies } = stub();
    window.history.replaceState(null, '', '/?rent=party');
    const view = render(<App />);
    fireEvent.input(await screen.findByLabelText('White folding chair count'), {
      target: { value: '12' },
    });
    fireEvent.input(screen.getByLabelText('6 ft folding table count'), {
      target: { value: '2' },
    });
    fireEvent.input(screen.getByLabelText('Add a cooler count'), {
      target: { value: '1' },
    });
    fireEvent.input(screen.getByLabelText('Party address'), {
      target: { value: '10 Drop' },
    });
    fireEvent.click(await screen.findByRole('option'));
    await waitFor(() => expect(bodies['/api/quote']).toBeTruthy());
    fireEvent.click(
      await screen.findByRole('button', { name: /Check dates for/ }),
    );
    await screen.findByText('1. Party day');
    view.unmount();

    window.history.replaceState(null, '', '/?step=dates');
    const restored = stub();
    render(<App />);
    await screen.findByText('1. Party day');
    expect(restored.bodies['/api/quote']).toBeUndefined();
    fireEvent.click(screen.getByRole('button', { name: /Back/ }));
    await screen.findByLabelText('White folding chair count');
    expectPartyCounts(12, 2, 1);
    fireEvent.click(screen.getByRole('radio', { name: /Moving totes/i }));
    fireEvent.click(
      screen.getByRole('radio', { name: /Party tables & chairs/i }),
    );
    expectPartyCounts(12, 2, 1);
  });

  it('asks for more items below the delivery minimum', async () => {
    stub();
    window.history.replaceState(null, '', '/?rent=party');
    render(<App />);
    fireEvent.input(await screen.findByLabelText('White folding chair count'), {
      target: { value: '1' },
    });
    fireEvent.input(screen.getByLabelText('6 ft folding table count'), {
      target: { value: '0' },
    });
    expect((await screen.findAllByText(/more for delivery/))[0]).toBeTruthy();
  });

  it('keeps separate moving and party addresses when switching back and forth', async () => {
    const { urls } = stub();
    render(<App />);
    // Pick address A on Moving.
    const moveDrop = (await screen.findByLabelText(
      "Delivery address (where you're moving from)",
    )) as HTMLInputElement;
    fireEvent.input(moveDrop, { target: { value: '10 Drop' } });
    fireEvent.click(await screen.findByRole('option'));
    await screen.findByRole('button', { name: 'Edit delivery address' });

    // Switch to Party: party address is empty, not address A.
    fireEvent.click(
      await screen.findByRole('radio', { name: /Party tables & chairs/i }),
    );
    const partyInput = screen.getByLabelText(
      'Party address',
    ) as HTMLInputElement;
    expect(partyInput.value).toBe('');
    // Pick address in Party mode.
    fireEvent.input(partyInput, { target: { value: '10 Drop' } });
    fireEvent.click(await screen.findByRole('option'));
    await screen.findByRole('button', { name: 'Edit party address' });

    // Switch back to Moving: moving address is preserved, and party page_view was recorded.
    fireEvent.click(screen.getByRole('radio', { name: /Moving totes/i }));
    const savedAddress = screen
      .getByRole('button', { name: 'Edit delivery address' })
      .closest('.addr-row');
    expect(savedAddress?.textContent).toContain('10 Drop St');
    expect(urls.some((u) => u === '/api/events')).toBe(true);
  });

  it('supports Custom chip, direct numeric chair entry, and party page_view on deep link', async () => {
    const { bodies } = stub();
    window.history.replaceState(null, '', '/?rent=party');
    render(<App />);
    const customBtn = await screen.findByRole('button', { name: 'Custom' });
    fireEvent.click(customBtn);
    const chairInput = screen.getByLabelText(
      'White folding chair count',
    ) as HTMLInputElement;
    fireEvent.input(chairInput, { target: { value: '39' } });
    expect(chairInput.value).toBe('39');
    expect(customBtn.getAttribute('aria-pressed')).toBe('true');

    await waitFor(() =>
      expect(
        (bodies['/api/events'] ?? []).some(
          (e) =>
            (e as { name?: string; product?: string }).name === 'page_view' &&
            (e as { product?: string }).product === 'party',
        ),
      ).toBe(true),
    );
  });

  it('uses pick-up day wording on a self-pickup party quote', async () => {
    const selfQuote = {
      ...QUOTE,
      lines: [
        {
          code: 'chairs',
          label: '24 × White folding chair',
          amountCents: 6000,
          why: 'One party period',
        },
      ],
      trips: [],
    };
    vi.stubGlobal(
      'fetch',
      vi.fn((url: string) => {
        if (url === '/api/events')
          return Promise.resolve(new Response(null, { status: 204 }));
        if (url === '/api/pricing')
          return Promise.resolve(
            json({
              ...PARTY_PRICING,
              selfPickupAvailable: true,
              handoffLabel: 'DEV TEST handoff spot',
            }),
          );
        if (url === '/api/map-config') return Promise.resolve(json({}, 503));
        if (url === '/api/quote') return Promise.resolve(json(selfQuote));
        throw new Error(`unexpected ${url}`);
      }),
    );
    window.history.replaceState(null, '', '/?rent=party');
    render(<App />);
    expect(
      await screen.findByText(
        /meet Daywagon at your car at DEV TEST handoff spot/,
      ),
    ).toBeTruthy();
    fireEvent.click(await screen.findByRole('button', { name: /^16 guests/ }));
    expect(
      (
        await screen.findByRole('switch', { name: /I'll pick up and return/i })
      ).getAttribute('aria-checked'),
    ).toBe('true');
    expect(
      await screen.findByText(
        /normally charged within one business day after you pick up your equipment/,
      ),
    ).toBeTruthy();
  });

  it('uses handoff windows rather than deliveryWindows for party self-return days', () => {
    const days = [
      {
        date: '2026-12-13',
        windows: [
          { id: 'handoff-sun', label: 'Sun 11 am–1 pm', available: true },
        ],
        deliveryWindows: [
          { id: 'wke-1400', label: 'Sun 2–4 pm', available: true },
        ],
        available: true,
        fits: true,
        pickupFits: true,
        blocked: false,
      },
    ];
    const ret = partyCollectionDays(days, '2026-12-12');
    expect(ret).toHaveLength(1);
    expect(ret[0].windows.map((w) => w.id)).toEqual(['handoff-sun']);
  });
  it('offers only the fixed return appointment and preserves its full state', () => {
    const [sunday, monday] = ['2026-12-13', '2026-12-14'].map((date) => ({
      date,
      windows: [{ id: 'staffed', label: 'Staffed', available: true }],
      available: true,
      fits: true,
      pickupFits: true,
      blocked: false,
    }));
    expect(partyCollectionDays([sunday, monday], '2026-12-12', true)).toEqual(
      [],
    );
    const ret = partyCollectionDays(
      [
        {
          ...sunday,
          returnWindows: [
            {
              id: 'return-1000',
              label: '10–10:30 am',
              available: false,
              reason: 'full',
            },
          ],
        },
        {
          ...monday,
          returnWindows: [
            { id: 'return-1800', label: '6–6:30 pm', available: true },
          ],
        },
      ],
      '2026-12-12',
      true,
    );
    expect(ret.map((d) => d.windows)).toEqual([
      [
        {
          id: 'return-1000',
          label: '10–10:30 am',
          available: false,
          reason: 'full',
        },
      ],
      [{ id: 'return-1800', label: '6–6:30 pm', available: true }],
    ]);
  });
});
