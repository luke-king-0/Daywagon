import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/preact';
import { RouteMap, summaryText, type QuotedSpots } from './RouteMap';
import type { Quote, QuoteTrip } from './api';

const handle = vi.hoisted(() => ({
  setTrips: vi.fn(),
  fitToContent: vi.fn(),
  destroy: vi.fn(),
}));
const createMap = vi.hoisted(() => vi.fn());
vi.mock('./map', () => ({ createMap }));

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
    expect(text).toContain('Delivery: you pick it up at our spot.');
    expect(text).toContain('Collection 21 road miles');
  });

  it('does not mention a skipped drop-off without self-pickup', () => {
    expect(summaryText(quote({ trips: [pick] }), false)).not.toContain(
      'you pick it up',
    );
  });
});

describe('RouteMap', () => {
  it('creates the map with the style URL and hub, and shows only the hub before a quote', async () => {
    stubConfig();
    createMap.mockReturnValue(handle);
    render(<RouteMap freeMiles={12} quote={null} spots={null} />);
    await waitFor(() => expect(handle.setTrips).toHaveBeenCalled());
    expect(createMap).toHaveBeenCalledWith(
      expect.any(HTMLElement),
      'https://style',
      HUB,
      expect.any(Function),
    );
    expect(handle.setTrips).toHaveBeenCalledWith({
      drop: null,
      pickup: null,
      hub: HUB,
      freeMiles: 12,
      needsReview: false,
    });
  });

  it('passes paths, pill text and the review flag after a quote', async () => {
    stubConfig();
    createMap.mockReturnValue(handle);
    render(<RouteMap freeMiles={12} quote={quote()} spots={spots} />);
    await waitFor(() => expect(handle.setTrips).toHaveBeenCalled());
    const arg = handle.setTrips.mock.calls[0][0];
    expect(arg.drop).toMatchObject({
      pin: spots.dropoff,
      freePath: drop.freePath,
      paidPath: [],
      pill: 'Delivery · Free',
      pinTone: 'drop',
    });
    expect(arg.pickup).toMatchObject({
      pin: spots.pickup,
      freePath: pick.freePath,
      paidPath: pick.paidPath,
      pill: 'Collection · +$18.00',
      pinTone: 'pickup',
      pillMuted: false,
    });
    expect(arg.needsReview).toBe(false);
    expect(handle.fitToContent).toHaveBeenCalled();
  });

  it('expands and collapses the same map without reloading the selection', async () => {
    stubConfig();
    createMap.mockReturnValue(handle);
    render(<RouteMap freeMiles={12} quote={quote()} spots={spots} />);
    const toggle = await screen.findByRole('button', { name: 'Expand map' });
    const map = document.getElementById(toggle.getAttribute('aria-controls')!);
    expect(toggle.getAttribute('aria-expanded')).toBe('false');
    expect(map?.classList.contains('map-box--expanded')).toBe(false);

    fireEvent.click(toggle);
    expect(screen.getByRole('button', { name: 'Collapse map' })).toBe(toggle);
    expect(toggle.getAttribute('aria-expanded')).toBe('true');
    expect(map?.classList.contains('map-box--expanded')).toBe(true);

    fireEvent.click(toggle);
    expect(toggle.getAttribute('aria-expanded')).toBe('false');
    expect(map?.classList.contains('map-box--expanded')).toBe(false);
    expect(handle.setTrips).toHaveBeenCalledTimes(1);
    expect(createMap).toHaveBeenCalledTimes(1);
    expect(fetch).toHaveBeenCalledTimes(1);
  });

  it('labels only the flagged trip "We\'ll confirm"', async () => {
    stubConfig();
    createMap.mockReturnValue(handle);
    render(
      <RouteMap
        freeMiles={12}
        quote={quote({
          needsReview: true,
          trips: [drop, { ...pick, needsReview: true }],
        })}
        spots={spots}
      />,
    );
    await waitFor(() => expect(handle.setTrips).toHaveBeenCalled());
    const arg = handle.setTrips.mock.calls[0][0];
    expect(arg.needsReview).toBe(true);
    expect(arg.pickup.pill).toBe("Collection · We'll confirm");
    expect(arg.pickup.pillReview).toBe(true);
    expect(arg.pickup.pillMuted).toBe(false);
    expect(arg.drop.pill).toBe('Delivery · Free');
    expect(arg.drop.pillReview).toBeUndefined();
    expect(
      screen.getByText(/Collection 21 road miles, we'll confirm/),
    ).toBeTruthy();
  });

  it('draws a grey pickup pin on self-return when a pickup address exists', async () => {
    stubConfig();
    createMap.mockReturnValue(handle);
    render(
      <RouteMap
        freeMiles={12}
        quote={quote({ trips: [drop] })}
        spots={{ ...spots, selfReturn: true }}
      />,
    );
    await waitFor(() => expect(handle.setTrips).toHaveBeenCalled());
    expect(handle.setTrips.mock.calls[0][0].pickup).toEqual({
      pin: spots.pickup,
      freePath: [],
      paidPath: [],
      pill: 'Collection · You return it',
      pinTone: 'muted',
      pillMuted: true,
    });
  });

  it('draws no pickup pin on self-return without a pickup address', async () => {
    stubConfig();
    createMap.mockReturnValue(handle);
    render(
      <RouteMap
        freeMiles={12}
        quote={quote({ trips: [drop] })}
        spots={{ ...spots, pickup: null, selfReturn: true }}
      />,
    );
    await waitFor(() => expect(handle.setTrips).toHaveBeenCalled());
    expect(handle.setTrips.mock.calls[0][0].pickup).toBeNull();
  });

  it('shows "Map unavailable" when the config fails', async () => {
    stubConfig(false);
    render(<RouteMap freeMiles={12} quote={quote()} spots={spots} />);
    expect(await screen.findByText('Map unavailable')).toBeTruthy();
    expect(createMap).not.toHaveBeenCalled();
  });

  it('shows "Map unavailable" when the map cannot be created', async () => {
    stubConfig();
    createMap.mockImplementation(() => {
      throw new Error('no webgl');
    });
    render(<RouteMap freeMiles={12} quote={quote()} spots={spots} />);
    expect(await screen.findByText('Map unavailable')).toBeTruthy();
  });

  it('shows "Map unavailable" when the map reports a style failure', async () => {
    stubConfig();
    createMap.mockReturnValue(handle);
    render(<RouteMap freeMiles={12} quote={null} spots={null} />);
    await waitFor(() => expect(createMap).toHaveBeenCalled());
    createMap.mock.calls[0][3]();
    expect(await screen.findByText('Map unavailable')).toBeTruthy();
  });

  it('writes the aria-live summary', () => {
    stubConfig(false);
    render(<RouteMap freeMiles={12} quote={quote()} spots={spots} />);
    const live = document.querySelector('[aria-live="polite"]')!;
    expect(live.textContent).toBe(
      'Delivery 6 road miles, free. Collection 21 road miles, plus $18.00.',
    );
  });

  it('destroys the map on unmount', async () => {
    stubConfig();
    createMap.mockReturnValue(handle);
    const { unmount } = render(
      <RouteMap freeMiles={12} quote={null} spots={null} />,
    );
    await waitFor(() => expect(handle.setTrips).toHaveBeenCalled());
    unmount();
    await waitFor(() => expect(handle.destroy).toHaveBeenCalled());
  });
});
