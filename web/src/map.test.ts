import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  createMap,
  createStopsMap,
  type StopPin,
  type TripDraw,
  type TripsDraw,
} from './map';

// A stand-in for maplibre-gl (which needs WebGL): it records handlers, markers and calls.
const gl = vi.hoisted(() => {
  const state = {
    handlers: {} as Record<string, ((e?: unknown) => void)[]>,
    styles: [] as string[],
    markers: [] as { element: HTMLElement }[],
    setData: vi.fn(),
    easeTo: vi.fn(),
    fitBounds: vi.fn(),
    setOffset: vi.fn(),
    project: vi.fn(() => ({ x: 0, y: 0 })),
    addSource: vi.fn(),
    addLayer: vi.fn(),
    markersRemoved: 0,
    mapRemoved: 0,
  };
  class Map {
    constructor(options: { style: string }) {
      state.styles.push(options.style);
    }
    on(name: string, cb: (e?: unknown) => void) {
      (state.handlers[name] ??= []).push(cb);
    }
    addControl() {}
    addSource = state.addSource;
    addLayer = state.addLayer;
    getSource() {
      return { setData: state.setData };
    }
    project = state.project;
    getCenter() {
      return { lng: 0, lat: 0 };
    }
    easeTo = state.easeTo;
    fitBounds = state.fitBounds;
    remove() {
      state.mapRemoved++;
    }
  }
  class Marker {
    constructor(public opts: { element: HTMLElement }) {
      state.markers.push({ element: opts.element });
    }
    setLngLat() {
      return this;
    }
    addTo() {
      return this;
    }
    remove() {
      state.markersRemoved++;
    }
    getElement() {
      return this.opts.element;
    }
    setOffset = state.setOffset;
  }
  class LngLatBounds {
    extend() {
      return this;
    }
  }
  class NavigationControl {}
  return { state, Map, Marker, LngLatBounds, NavigationControl };
});

vi.mock('maplibre-gl', () => ({
  Map: gl.Map,
  Marker: gl.Marker,
  LngLatBounds: gl.LngLatBounds,
  NavigationControl: gl.NavigationControl,
  setWorkerUrl: () => {},
}));
vi.mock('maplibre-gl/dist/maplibre-gl.css', () => ({}));
vi.mock('maplibre-gl/dist/maplibre-gl-worker.mjs?url', () => ({
  default: 'worker.mjs',
}));

const HUB = { lat: 39.03, lng: -84.22 };

function trip(over: Partial<TripDraw> = {}): TripDraw {
  return {
    pin: { lat: 39.1, lng: -84.1 },
    freePath: [
      [-84.2, 39.0],
      [-84.1, 39.1],
    ],
    paidPath: [],
    pill: 'Drop-off · Free',
    pinTone: 'drop',
    pillMuted: false,
    ...over,
  };
}

const draw = (over: Partial<TripsDraw> = {}): TripsDraw => ({
  drop: trip(),
  pickup: null,
  hub: HUB,
  freeMiles: 15,
  needsReview: false,
  ...over,
});

const fire = (name: string, e?: unknown) =>
  gl.state.handlers[name]?.forEach((cb) => cb(e));
const hasSplit = () =>
  gl.state.markers.some((m) => m.element.classList.contains('map-split'));

beforeEach(() => {
  gl.state.handlers = {};
  gl.state.styles.length = 0;
  gl.state.markers.length = 0;
  gl.state.markersRemoved = 0;
  gl.state.mapRemoved = 0;
});

afterEach(() => {
  vi.restoreAllMocks();
  vi.clearAllMocks();
  vi.unstubAllGlobals();
});

describe('createMap', () => {
  it('selects the light quote map while preserving the key and the admin style', () => {
    const baseStyle = 'https://maps.example.test/v2/styles/Standard/descriptor';
    const configured = `${baseStyle}?key=test%2Bkey&poi-density=Low`;
    createMap(document.createElement('div'), configured, HUB, vi.fn());
    createStopsMap(document.createElement('div'), configured, HUB, vi.fn());

    const quoteStyle = new URL(gl.state.styles[0]);
    expect(`${quoteStyle.origin}${quoteStyle.pathname}`).toBe(baseStyle);
    expect(Object.fromEntries(quoteStyle.searchParams)).toEqual({
      key: 'test+key',
      'poi-density': 'Low',
      'color-scheme': 'Light',
    });
    expect(gl.state.styles[1]).toBe(configured);
  });

  it('queues setTrips before load and applies it on load', () => {
    const map = createMap(document.createElement('div'), 'style', HUB, vi.fn());
    map.setTrips(draw());
    expect(gl.state.setData).not.toHaveBeenCalled();
    expect(gl.state.markers).toHaveLength(0);
    fire('load');
    expect(gl.state.addSource).toHaveBeenCalled();
    expect(gl.state.setData).toHaveBeenCalledTimes(1);
    expect(gl.state.setData.mock.calls[0][0].features).toHaveLength(1);
    expect(gl.state.markers.length).toBeGreaterThan(0);
    expect(gl.state.fitBounds).toHaveBeenCalled();
  });

  it('draws the split marker with the free miles only when there is a paid part', () => {
    const map = createMap(document.createElement('div'), 'style', HUB, vi.fn());
    fire('load');
    map.setTrips(draw());
    expect(hasSplit()).toBe(false);

    gl.state.markers.length = 0;
    map.setTrips(
      draw({
        drop: trip({
          paidPath: [
            [-84.1, 39.1],
            [-84.0, 39.2],
          ],
        }),
      }),
    );
    expect(hasSplit()).toBe(true);
    const split = gl.state.markers.find((m) =>
      m.element.classList.contains('map-split'),
    )!;
    expect(split.element.textContent).toBe('15 mi included');
  });

  it('eases to the hub when there are no trips', () => {
    const map = createMap(document.createElement('div'), 'style', HUB, vi.fn());
    fire('load');
    map.setTrips(draw({ drop: null }));
    map.fitToContent();
    expect(gl.state.easeTo).toHaveBeenCalledWith({
      center: [HUB.lng, HUB.lat],
      zoom: 11,
      duration: 180,
    });
    expect(gl.state.fitBounds).not.toHaveBeenCalled();
  });

  it('refits on resize and resets the label offset when zoom separates pins', () => {
    vi.spyOn(HTMLElement.prototype, 'offsetWidth', 'get').mockReturnValue(160);
    vi.spyOn(HTMLElement.prototype, 'offsetHeight', 'get').mockReturnValue(24);
    vi.stubGlobal('matchMedia', vi.fn().mockReturnValue({ matches: true }));
    const map = createMap(document.createElement('div'), 'style', HUB, vi.fn());
    fire('load');
    map.setTrips(draw({ pickup: trip({ pinTone: 'pickup' }) }));
    expect(gl.state.setOffset).toHaveBeenLastCalledWith([0, -64]);

    fire('resize');
    expect(gl.state.fitBounds).toHaveBeenCalledWith(
      expect.anything(),
      expect.objectContaining({
        padding: { top: 100, bottom: 72, left: 92, right: 140 },
        duration: 0,
      }),
    );

    gl.state.project
      .mockReturnValueOnce({ x: 0, y: 0 })
      .mockReturnValueOnce({ x: 180, y: 0 })
      .mockReturnValueOnce({ x: 90, y: 90 });
    fire('zoom');
    expect(gl.state.setOffset).toHaveBeenLastCalledWith([0, -36]);
  });

  it('separates co-located delivery and collection pins and nudges a pin off the hub', () => {
    const map = createMap(document.createElement('div'), 'style', HUB, vi.fn());
    fire('load');
    gl.state.project
      .mockReturnValueOnce({ x: 50, y: 50 })
      .mockReturnValueOnce({ x: 52, y: 51 })
      .mockReturnValueOnce({ x: 200, y: 200 });
    map.setTrips(draw({ pickup: trip({ pinTone: 'pickup' }) }));
    expect(gl.state.setOffset).toHaveBeenCalledWith([-10, 0]);
    expect(gl.state.setOffset).toHaveBeenCalledWith([10, 0]);

    gl.state.setOffset.mockClear();
    gl.state.project
      .mockReturnValueOnce({ x: 100, y: 100 })
      .mockReturnValueOnce({ x: 102, y: 100 });
    map.setTrips(draw({ pickup: null }));
    expect(gl.state.setOffset).toHaveBeenCalledWith([14, 0]);
  });

  it('styles review pills with map-pill--review and their stop tone instead of map-pill--muted', () => {
    const map = createMap(document.createElement('div'), 'style', HUB, vi.fn());
    fire('load');
    map.setTrips(
      draw({
        pickup: trip({
          pinTone: 'pickup',
          pill: "Collection · We'll confirm",
          pillMuted: false,
          pillReview: true,
        }),
      }),
    );
    const review = gl.state.markers.find(
      (m) => m.element.textContent === "Collection · We'll confirm",
    )!;
    expect(review.element.classList.contains('map-pill--review')).toBe(true);
    expect(review.element.classList.contains('map-pill--pickup')).toBe(true);
    expect(review.element.classList.contains('map-pill--muted')).toBe(false);
  });

  it('calls onFail for an error before load, but not for a tile error or after load', () => {
    const onFail = vi.fn();
    createMap(document.createElement('div'), 'style', HUB, onFail);
    fire('error', { tile: {} });
    expect(onFail).not.toHaveBeenCalled();
    fire('error', { error: new Error('style 403') });
    expect(onFail).toHaveBeenCalledTimes(1);
    fire('load');
    fire('error', { error: new Error('late') });
    expect(onFail).toHaveBeenCalledTimes(1);
  });
});

describe('createStopsMap', () => {
  const pin = (n: number, over: Partial<StopPin> = {}): StopPin => ({
    n,
    at: { lat: 39 + n / 100, lng: -84 },
    tone: 'drop',
    label: `Drop-off, Ann ${n}`,
    href: `#/admin/booking/b${n}`,
    ...over,
  });

  it('holds the stops until the style loads, then draws numbered links', () => {
    const handle = createStopsMap(
      document.createElement('div'),
      'https://style',
      HUB,
      () => {},
    );
    handle.setStops([pin(1), pin(2, { tone: 'pickup' })]);
    expect(gl.state.markers).toHaveLength(0);
    fire('load');
    expect(gl.state.markers).toHaveLength(2);
    const a = gl.state.markers[1].element as HTMLAnchorElement;
    expect(a.textContent).toBe('2');
    expect(a.getAttribute('href')).toBe('#/admin/booking/b2');
    expect(a.getAttribute('aria-label')).toBe('Stop 2: Drop-off, Ann 2');
    expect(gl.state.fitBounds).toHaveBeenCalledTimes(1);
  });

  it('replaces the markers when the stops change', () => {
    const handle = createStopsMap(
      document.createElement('div'),
      'https://style',
      HUB,
      () => {},
    );
    fire('load');
    handle.setStops([pin(1), pin(2)]);
    handle.setStops([pin(3)]);
    expect(gl.state.markersRemoved).toBe(2);
    expect(gl.state.markers).toHaveLength(3);
    handle.setStops([]);
    expect(gl.state.markersRemoved).toBe(3);
  });

  it('fails on a style error but not on a tile error or after load', () => {
    const onFail = vi.fn();
    createStopsMap(document.createElement('div'), 'https://style', HUB, onFail);
    fire('error', { tile: {} });
    expect(onFail).not.toHaveBeenCalled();
    fire('error', { error: new Error('style') });
    expect(onFail).toHaveBeenCalledTimes(1);
    fire('load');
    fire('error', { error: new Error('later') });
    expect(onFail).toHaveBeenCalledTimes(1);
  });

  it('removes its markers and the map on destroy', () => {
    const handle = createStopsMap(
      document.createElement('div'),
      'https://style',
      HUB,
      () => {},
    );
    fire('load');
    handle.setStops([pin(1)]);
    handle.destroy();
    expect(gl.state.markersRemoved).toBe(1);
    expect(gl.state.mapRemoved).toBe(1);
  });
});
