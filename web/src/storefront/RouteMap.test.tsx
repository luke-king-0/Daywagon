import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/preact';
import {
  buildTrips,
  RouteMap,
  summaryText,
  type QuotedSpots,
} from './RouteMap';
import type { Quote, QuoteTrip } from '../api';

const handle = vi.hoisted(() => ({
  setTrips: vi.fn(),
  fitToContent: vi.fn(),
  destroy: vi.fn(),
}));
const createMap = vi.hoisted(() => vi.fn());
vi.mock('../shared/map', () => ({ createMap }));

const HUB = { lat: 39.03, lng: -84.22 };
const CFG = { styleUrl: 'https://style', stage: 'dev', hub: HUB };

const drop: QuoteTrip = {
  kind: 'dropoff',
  roadMiles: 5.2,
  billedMiles: 6,
  billableMiles: 0,
  feeCents: 0,
  needsReview: false,
  freePath: [
    [-84.2, 39.0],
    [-84.1, 39.1],
  ],
  paidPath: [],
};
const pick: QuoteTrip = {
  kind: 'pickup',
  roadMiles: 20.8,
  billedMiles: 21,
  billableMiles: 9,
  feeCents: 1800,
  needsReview: false,
  freePath: [
    [-84.2, 39.0],
    [-84.0, 39.0],
  ],
  paidPath: [
    [-84.0, 39.0],
    [-83.9, 39.0],
  ],
};

function quote(over: Partial<Quote> = {}): Quote {
  return {
    lines: [],
    trips: [drop, pick],
    subtotalCents: 0,
    taxCents: 0,
    totalCents: 0,
    depositCents: 0,
    dueLaterCents: 0,
    needsReview: false,
    pricingVersion: 'v1',
    ...over,
  };
}

const spots: QuotedSpots = {
  dropoff: { lat: 39.07, lng: -84.17 },
  pickup: { lat: 39.02, lng: -83.92 },
  selfReturn: false,
};

function stubConfig(ok = true) {
  vi.stubGlobal(
    'fetch',
    vi.fn(() =>
      Promise.resolve(
        ok
          ? new Response(JSON.stringify(CFG))
          : new Response('{}', { status: 503 }),
      ),
    ),
  );
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.clearAllMocks();
  createMap.mockReset();
});

describe('summaryText', () => {
  it('says the drop-off is picked up by the customer when only the pickup trip remains', () => {
    const text = summaryText(quote({ trips: [pick] }), false, true);
    expect(text).toContain('Pick-up: you pick it up at our spot.');
    expect(text).toContain('Collection 21 road miles');
  });

  it('does not mention a skipped drop-off without self-pickup', () => {
    expect(summaryText(quote({ trips: [pick] }), false)).not.toContain(
      'you pick it up',
    );
  });
});

const openMap = () => {
  const details = screen.getByText('View route map').closest('details')!;
  details.open = true;
  fireEvent(details, new Event('toggle'));
  return details;
};

describe('RouteMap', () => {
  it('loads on demand and tears down after closing', async () => {
    stubConfig();
    createMap.mockReturnValue(handle);
    render(<RouteMap freeMiles={12} quote={quote()} spots={spots} />);
    expect(fetch).not.toHaveBeenCalled();
    expect(document.querySelector('.map-box')).toBeNull();
    const details = openMap();
    await waitFor(() => expect(handle.setTrips).toHaveBeenCalled());
    expect(createMap).toHaveBeenCalledWith(
      expect.any(HTMLElement),
      'https://style',
      HUB,
      expect.any(Function),
    );
    expect(handle.fitToContent).toHaveBeenCalled();
    expect(
      screen.getByText(
        'Delivery 6 road miles, no distance fee. Collection 21 road miles, plus $18.00 in distance fees.',
      ),
    ).toBeTruthy();
    details.open = false;
    fireEvent(details, new Event('toggle'));
    await waitFor(() => expect(handle.destroy).toHaveBeenCalledTimes(1));
    expect(document.querySelector('.map-box')).toBeNull();
  });

  it('shows a single party location without a free delivery badge or duplicate path', () => {
    const q = quote({ trips: [drop, { ...drop, kind: 'pickup' }] });
    const drawn = buildTrips(
      q,
      { ...spots, pickup: spots.dropoff },
      HUB,
      12,
      true,
    );
    expect(drawn.drop).toMatchObject({
      pin: spots.dropoff,
      freePath: drop.freePath,
      pill: 'Party location',
    });
    expect(drawn.pickup).toBeNull();
    expect(summaryText(q, false, false, true)).toBe(
      'Party location, 6 road miles each way.',
    );
  });

  it('labels only the flagged moving trip as awaiting confirmation', () => {
    const drawn = buildTrips(
      quote({
        needsReview: true,
        trips: [drop, { ...pick, needsReview: true }],
      }),
      spots,
      HUB,
      12,
    );
    expect(drawn.drop?.pill).toBe('Delivery');
    expect(drawn.pickup?.pill).toBe("Collection · We'll confirm");
    expect(drawn.pickup?.pillReview).toBe(true);
  });

  it('hides the map for fully self-served rentals and omits a skipped moving leg', () => {
    stubConfig();
    render(
      <RouteMap
        freeMiles={12}
        quote={quote({ trips: [] })}
        spots={{ ...spots, selfReturn: true, selfPickup: true }}
      />,
    );
    expect(screen.queryByText('View route map')).toBeNull();
    expect(fetch).not.toHaveBeenCalled();
    const drawn = buildTrips(
      quote({ trips: [drop] }),
      { ...spots, selfReturn: true },
      HUB,
      12,
    );
    expect(drawn.pickup).toBeNull();
  });

  it('reports an unavailable map when its config fails', async () => {
    stubConfig(false);
    render(<RouteMap freeMiles={12} quote={quote()} spots={spots} />);
    openMap();
    expect(await screen.findByText('Map unavailable')).toBeTruthy();
    expect(createMap).not.toHaveBeenCalled();
  });

  it('keeps the quote usable when WebGL initialization throws', async () => {
    stubConfig();
    createMap.mockImplementationOnce(() => {
      throw new Error('WebGL unavailable');
    });
    render(<RouteMap freeMiles={12} quote={quote()} spots={spots} />);
    openMap();
    expect(await screen.findByText('Map unavailable')).toBeTruthy();
  });

  it('reports an unavailable map when its style or WebGL fails', async () => {
    stubConfig();
    createMap.mockReturnValue(handle);
    render(<RouteMap freeMiles={12} quote={quote()} spots={spots} />);
    openMap();
    await waitFor(() => expect(createMap).toHaveBeenCalled());
    createMap.mock.calls[0][3]();
    expect(await screen.findByText('Map unavailable')).toBeTruthy();
  });
});
