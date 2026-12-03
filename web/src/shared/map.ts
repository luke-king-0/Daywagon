import * as maplibregl from 'maplibre-gl';
import 'maplibre-gl/dist/maplibre-gl.css';
import workerUrl from 'maplibre-gl/dist/maplibre-gl-worker.mjs?url';
import { prefersReducedMotion } from './motion';

// Serve the worker from our own origin. MapLibre's default blob: worker sends no Referer, so the map key's
// referer restriction rejects every tile it fetches.
maplibregl.setWorkerUrl(workerUrl);

export interface LngLat {
  lat: number;
  lng: number;
}

export type PinTone = 'drop' | 'pickup' | 'muted';

// One trip as the map draws it. Paths are [lng, lat] lists; the pill text is already formatted.
export interface TripDraw {
  pin: LngLat;
  freePath: [number, number][];
  paidPath: [number, number][];
  pill: string;
  pinTone: PinTone;
  // The pill is grey on white instead of the trip colour (self-return).
  pillMuted: boolean;
  // The pill is an amber review badge tied to its stop colour ("We'll confirm").
  pillReview?: boolean;
}

export interface TripsDraw {
  drop: TripDraw | null;
  pickup: TripDraw | null;
  hub: LngLat;
  // Road miles each trip gets free, for the split marker label.
  freeMiles: number;
  needsReview: boolean;
}

// The only module that touches MapLibre, so tests can mock it (it needs WebGL, which jsdom lacks).
export interface MapHandle {
  setTrips(trips: TripsDraw): void;
  fitToContent(): void;
  destroy(): void;
}

// Colours come from the CSS tokens in styles.css; the fallbacks are the same hex values.
export const COLOR_FALLBACKS = {
  '--surface': '#ffffff',
  '--green': '#1e5b3e',
  '--pickup': '#c2410c',
  '--drop': '#1e5b3e',
  '--muted-pin': '#697874',
  '--map-drop': '#1e5b3e',
  '--map-free': '#24754b',
  '--map-paid': '#ae461c',
  '--map-casing': '#ffffff',
} as const;

function color(name: keyof typeof COLOR_FALLBACKS): string {
  const v = getComputedStyle(document.documentElement)
    .getPropertyValue(name)
    .trim();
  return v || COLOR_FALLBACKS[name];
}

const SVG_NS = 'http://www.w3.org/2000/svg';
const PIN_W = 26;
const PIN_H = 32;
const PILL_GAP = 4;
const LABEL_MARGIN = 12;
const HUB_ZOOM = 11;

function el(tag: string, cls: string, text?: string): HTMLElement {
  const e = document.createElement(tag);
  e.className = cls;
  if (text !== undefined) e.textContent = text;
  return e;
}

function pinElement(fill: string): HTMLElement {
  const wrap = el('div', 'map-pin');
  const casing = color('--map-casing');
  const svg = document.createElementNS(SVG_NS, 'svg');
  svg.setAttribute('width', String(PIN_W));
  svg.setAttribute('height', String(PIN_H));
  svg.setAttribute('viewBox', '0 0 26 32');
  svg.setAttribute('aria-hidden', 'true');
  const path = document.createElementNS(SVG_NS, 'path');
  path.setAttribute(
    'd',
    'M13 31s11-11 11-18A11 11 0 0 0 2 13c0 7 11 18 11 18z',
  );
  path.setAttribute('fill', fill);
  path.setAttribute('stroke', casing);
  path.setAttribute('stroke-width', '2');
  const dot = document.createElementNS(SVG_NS, 'circle');
  dot.setAttribute('cx', '13');
  dot.setAttribute('cy', '13');
  dot.setAttribute('r', '4');
  dot.setAttribute('fill', casing);
  svg.append(path, dot);
  wrap.append(svg);
  return wrap;
}

function hubElement(fill: string): HTMLElement {
  const wrap = el('div', 'map-hub');
  wrap.style.background = fill;
  const svg = document.createElementNS(SVG_NS, 'svg');
  svg.setAttribute('width', '10');
  svg.setAttribute('height', '10');
  svg.setAttribute('viewBox', '0 0 24 24');
  svg.setAttribute('aria-hidden', 'true');
  for (const d of ['M3 11l9-7 9 7', 'M6 10v10h12V10']) {
    const p = document.createElementNS(SVG_NS, 'path');
    p.setAttribute('d', d);
    svg.append(p);
  }
  wrap.append(svg);
  return wrap;
}

interface LineFeature {
  type: 'Feature';
  properties: { part: 'free' | 'paid' };
  geometry: { type: 'LineString'; coordinates: [number, number][] };
}

function lineFeature(
  coords: [number, number][],
  part: 'free' | 'paid',
): LineFeature {
  return {
    type: 'Feature',
    properties: { part },
    geometry: { type: 'LineString', coordinates: coords },
  };
}

// AWS basemap tiles omit optional numeric properties such as population and z_level.
// Exclude features missing those values before MapLibre evaluates a numeric comparison.
function guardNumericFilter(expression: unknown): unknown {
  if (!Array.isArray(expression) || expression[0] === 'literal')
    return expression;
  const [op, field, threshold] = expression;
  if (
    ['>', '>=', '<', '<='].includes(op) &&
    Array.isArray(field) &&
    field[0] === 'get' &&
    typeof threshold === 'number'
  ) {
    return ['case', ['==', ['typeof', field], 'number'], expression, false];
  }
  return expression.map(guardNumericFilter);
}

const prepareBasemap: maplibregl.TransformStyleFunction = (_old, style) => ({
  ...style,
  layers: style.layers.map((layer) =>
    'filter' in layer && layer.filter
      ? {
          ...layer,
          filter: guardNumericFilter(layer.filter) as typeof layer.filter,
        }
      : layer,
  ),
});

export function createMap(
  container: HTMLElement,
  styleUrl: string,
  hub: LngLat,
  onFail: () => void,
): MapHandle {
  const style = new URL(styleUrl, document.baseURI);
  style.searchParams.set('color-scheme', 'Light');
  const map = new maplibregl.Map({
    container,
    style: style.href,
    transformStyle: prepareBasemap,
    center: [hub.lng, hub.lat],
    zoom: HUB_ZOOM,
    // Two-finger / ctrl+scroll, so the map never hijacks page scroll.
    cooperativeGestures: true,
  });
  map.addControl(new maplibregl.NavigationControl({ showCompass: false }));

  const free = color('--map-free');
  const paid = color('--map-paid');
  const markers: maplibregl.Marker[] = [];
  let dropPin: maplibregl.Marker | undefined;
  let pickupPin: maplibregl.Marker | undefined;
  let dropPill: maplibregl.Marker | undefined;
  let pickupPill: maplibregl.Marker | undefined;
  let loaded = false;
  let pending: TripsDraw | null = null;
  let drawn: TripsDraw | null = null;
  let points: [number, number][] = [];

  function clearMarkers() {
    for (const m of markers) m.remove();
    markers.length = 0;
    dropPin = undefined;
    pickupPin = undefined;
    dropPill = undefined;
    pickupPill = undefined;
  }

  function addMarker(
    element: HTMLElement,
    at: LngLat,
    anchor: maplibregl.PositionAnchor,
    offset: [number, number] = [0, 0],
  ): maplibregl.Marker {
    const m = new maplibregl.Marker({ element, anchor, offset })
      .setLngLat([at.lng, at.lat])
      .addTo(map);
    markers.push(m);
    return m;
  }

  // Separate co-located or near-hub pins and stack overlapping pills vertically within the fit padding.
  function placePills() {
    if (!drawn) return;
    const a = drawn.drop
      ? map.project([drawn.drop.pin.lng, drawn.drop.pin.lat])
      : null;
    const b = drawn.pickup
      ? map.project([drawn.pickup.pin.lng, drawn.pickup.pin.lat])
      : null;
    const h = map.project([drawn.hub.lng, drawn.hub.lat]);

    const closePins =
      a !== null && b !== null && Math.hypot(a.x - b.x, a.y - b.y) < 22;

    if (dropPin && a) {
      if (closePins) dropPin.setOffset([-10, 0]);
      else if (Math.hypot(a.x - h.x, a.y - h.y) < 20)
        dropPin.setOffset([14, 0]);
      else dropPin.setOffset([0, 0]);
    }
    if (pickupPin && b) {
      if (closePins) pickupPin.setOffset([10, 0]);
      else if (Math.hypot(b.x - h.x, b.y - h.y) < 20)
        pickupPin.setOffset([-14, 0]);
      else pickupPin.setOffset([0, 0]);
    }

    if (!a || !b || !dropPill || !pickupPill) return;
    const drop = dropPill.getElement();
    const pickup = pickupPill.getElement();
    const overlap =
      Math.abs(a.x - b.x) < (drop.offsetWidth + pickup.offsetWidth) / 2 &&
      Math.abs(a.y - b.y) < Math.max(drop.offsetHeight, pickup.offsetHeight);
    const lift = overlap
      ? drop.offsetHeight + PILL_GAP + Math.max(0, b.y - a.y)
      : 0;
    pickupPill.setOffset([0, -PIN_H - PILL_GAP - lift]);
  }

  function apply(t: TripsDraw) {
    drawn = t;
    clearMarkers();
    points = [[t.hub.lng, t.hub.lat]];

    const features: LineFeature[] = [];
    for (const trip of [t.drop, t.pickup]) {
      if (!trip) continue;
      if (trip.freePath.length > 1)
        features.push(lineFeature(trip.freePath, 'free'));
      if (trip.paidPath.length > 1)
        features.push(lineFeature(trip.paidPath, 'paid'));
      points.push(...trip.freePath, ...trip.paidPath);
      points.push([trip.pin.lng, trip.pin.lat]);
    }
    (map.getSource('trips') as maplibregl.GeoJSONSource).setData({
      type: 'FeatureCollection',
      features,
    });

    // Hub marker and its label.
    addMarker(hubElement(color('--green')), t.hub, 'center');
    addMarker(
      el('div', 'map-label map-label--hub', 'Beechmont Ave · we start here'),
      t.hub,
      'top',
      [0, 14],
    );

    for (const [key, trip] of [
      ['drop', t.drop],
      ['pickup', t.pickup],
    ] as const) {
      if (!trip) continue;
      const fill =
        trip.pinTone === 'drop'
          ? color('--map-drop')
          : trip.pinTone === 'pickup'
            ? paid
            : color('--muted-pin');
      const pinMarker = addMarker(pinElement(fill), trip.pin, 'bottom');
      if (key === 'drop') dropPin = pinMarker;
      else pickupPin = pinMarker;
      const pill = el('div', 'map-pill', trip.pill);
      if (trip.pillReview) {
        pill.classList.add('map-pill--review', `map-pill--${key}`);
      } else if (trip.pillMuted) {
        pill.classList.add('map-pill--muted');
      } else {
        pill.style.background = color(key === 'drop' ? '--drop' : '--pickup');
        pill.style.color = color('--surface');
      }
      const m = addMarker(pill, trip.pin, 'bottom', [0, -PIN_H - PILL_GAP]);
      if (key === 'drop') dropPill = m;
      else pickupPill = m;

      // The split marker only exists when there is a paid part.
      if (trip.paidPath.length > 1 && trip.freePath.length > 0) {
        const [lng, lat] = trip.freePath[trip.freePath.length - 1];
        const wrap = el('div', 'map-split');
        wrap.append(
          el('span', 'map-split-dot'),
          el('span', 'map-label', `${t.freeMiles} mi included`),
        );
        addMarker(wrap, { lat, lng }, 'center');
      }
    }
    placePills();
  }

  map.on('load', () => {
    map.addSource('trips', {
      type: 'geojson',
      data: { type: 'FeatureCollection', features: [] },
    });
    const round = { 'line-cap': 'round', 'line-join': 'round' } as const;
    map.addLayer({
      id: 'trips-casing',
      type: 'line',
      source: 'trips',
      layout: round,
      paint: {
        'line-color': color('--map-casing'),
        'line-width': 7,
        'line-opacity': 0.95,
      },
    });
    map.addLayer({
      id: 'trips-free',
      type: 'line',
      source: 'trips',
      filter: ['==', ['get', 'part'], 'free'],
      layout: round,
      paint: { 'line-color': free, 'line-width': 4 },
    });
    map.addLayer({
      id: 'trips-paid',
      type: 'line',
      source: 'trips',
      filter: ['==', ['get', 'part'], 'paid'],
      layout: round,
      paint: { 'line-color': paid, 'line-width': 4 },
    });
    loaded = true;
    if (pending) {
      apply(pending);
      pending = null;
      handle.fitToContent();
    }
  });
  // A style that cannot load never fires 'load'. Tile errors are not fatal, so they are ignored.
  map.on('error', (e) => {
    if (!loaded && !('tile' in e)) onFail();
  });
  map.on('zoom', placePills);

  const handle: MapHandle = {
    setTrips(t) {
      if (!loaded) {
        pending = t;
        return;
      }
      apply(t);
    },
    fitToContent() {
      if (!loaded) return;
      const duration = prefersReducedMotion() ? 0 : 180;
      if (points.length < 2 || !drawn || (!drawn.drop && !drawn.pickup)) {
        map.easeTo({
          center: [
            drawn?.hub.lng ?? map.getCenter().lng,
            drawn?.hub.lat ?? map.getCenter().lat,
          ],
          zoom: HUB_ZOOM,
          duration,
        });
        return;
      }
      const b = new maplibregl.LngLatBounds(points[0], points[0]);
      for (const p of points) b.extend(p);
      const widest = Math.max(
        ...markers.map((m) => m.getElement().offsetWidth),
      );
      const side = Math.ceil(widest / 2) + LABEL_MARGIN;
      const dropHeight = dropPill?.getElement().offsetHeight ?? 0;
      const pickupHeight = pickupPill?.getElement().offsetHeight ?? 0;
      map.fitBounds(b, {
        padding: {
          top: PIN_H + PILL_GAP * 2 + dropHeight + pickupHeight + LABEL_MARGIN,
          // Clear both the hub label below the marker and MapLibre's attribution bar.
          bottom: 72,
          left: side,
          // Leave room for the 44px zoom controls on the right.
          right: side + 48,
        },
        maxZoom: 13,
        duration,
      });
    },
    destroy() {
      clearMarkers();
      map.remove();
    },
  };
  // MapLibre observes the container, including the inline expand/collapse control.
  map.on('resize', handle.fitToContent);
  return handle;
}

// A numbered pin on the admin day map. Tapping it opens the booking.
export interface StopPin {
  n: number;
  at: LngLat;
  tone: 'drop' | 'pickup';
  label: string;
  href: string;
}

export interface StopsMapHandle {
  setStops(stops: StopPin[]): void;
  destroy(): void;
}

export function createStopsMap(
  container: HTMLElement,
  styleUrl: string,
  hub: LngLat,
  onFail: () => void,
): StopsMapHandle {
  const map = new maplibregl.Map({
    container,
    style: styleUrl,
    center: [hub.lng, hub.lat],
    zoom: HUB_ZOOM,
    cooperativeGestures: true,
  });
  map.addControl(new maplibregl.NavigationControl({ showCompass: false }));
  const markers: maplibregl.Marker[] = [];
  let loaded = false;
  let pending: StopPin[] | null = null;

  function apply(stops: StopPin[]) {
    for (const m of markers) m.remove();
    markers.length = 0;
    for (const s of stops) {
      const a = el('a', 'map-num', String(s.n)) as HTMLAnchorElement;
      a.href = s.href;
      a.setAttribute('aria-label', `Stop ${s.n}: ${s.label}`);
      a.style.background = color(s.tone === 'drop' ? '--drop' : '--pickup');
      markers.push(
        new maplibregl.Marker({ element: a, anchor: 'center' })
          .setLngLat([s.at.lng, s.at.lat])
          .addTo(map),
      );
    }
    if (stops.length === 0) return;
    const b = new maplibregl.LngLatBounds(
      [stops[0].at.lng, stops[0].at.lat],
      [stops[0].at.lng, stops[0].at.lat],
    );
    for (const s of stops) b.extend([s.at.lng, s.at.lat]);
    map.fitBounds(b, {
      padding: 48,
      maxZoom: 14,
      duration: prefersReducedMotion() ? 0 : 180,
    });
  }

  map.on('load', () => {
    loaded = true;
    if (pending) apply(pending);
    pending = null;
  });
  map.on('error', (e) => {
    if (!loaded && !('tile' in e)) onFail();
  });

  return {
    setStops(stops) {
      if (!loaded) pending = stops;
      else apply(stops);
    },
    destroy() {
      for (const m of markers) m.remove();
      markers.length = 0;
      map.remove();
    },
  };
}
