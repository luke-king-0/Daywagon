import { useEffect, useId, useRef, useState } from 'preact/hooks';
import { getMapConfig, type LatLng, type Quote, type QuoteTrip } from './api';
import type { MapHandle, TripDraw, TripsDraw } from './map';
import { formatMoney } from './money';
import { prefersReducedMotion } from './motion';
import { firstStopLabel } from './wording';

// What the quote was priced for. The pins use the addresses, the paths come from the quote.
export interface QuotedSpots {
  // Null when the customer picks the kit up themselves.
  dropoff: LatLng | null;
  // The entered pickup address, if any. Kept in self-return mode so the grey pin can show.
  pickup: LatLng | null;
  selfReturn: boolean;
  selfPickup?: boolean;
}

interface Props {
  quote: Quote | null;
  spots: QuotedSpots | null;
  freeMiles: number;
}

function feeText(t: QuoteTrip): string {
  return t.billableMiles === 0 ? 'Free' : `+${formatMoney(t.feeCents)}`;
}

function miles(t: QuoteTrip): string {
  return `${t.billedMiles} road ${t.billedMiles === 1 ? 'mile' : 'miles'}`;
}

export function summaryText(
  q: Quote,
  selfReturn: boolean,
  selfPickup = false,
): string {
  const parts: string[] = [];
  const part = (name: string, t: QuoteTrip) => {
    const price = t.needsReview
      ? "we'll confirm the price"
      : t.billableMiles === 0
        ? 'free'
        : `plus ${formatMoney(t.feeCents)}`;
    parts.push(`${name} ${miles(t)}, ${price}.`);
  };
  const drop = q.trips.find((t) => t.kind === 'dropoff');
  const pick = q.trips.find((t) => t.kind === 'pickup');
  if (drop) part('Delivery', drop);
  else if (selfPickup)
    parts.push(`${firstStopLabel(selfPickup)}: you pick it up at our spot.`);
  if (pick) part('Collection', pick);
  else if (selfReturn) parts.push('Collection: you return it to our spot.');
  return parts.join(' ');
}

export function buildTrips(
  q: Quote | null,
  spots: QuotedSpots | null,
  hub: LatLng,
  freeMiles: number,
): TripsDraw {
  const empty: TripsDraw = {
    drop: null,
    pickup: null,
    hub,
    freeMiles,
    needsReview: false,
  };
  if (!q || !spots) return empty;
  const drop = q.trips.find((t) => t.kind === 'dropoff');
  const pick = q.trips.find((t) => t.kind === 'pickup');
  const out: TripsDraw = { ...empty, needsReview: q.needsReview };
  if (drop && spots.dropoff) {
    out.drop = {
      pin: spots.dropoff,
      freePath: drop.freePath,
      paidPath: drop.paidPath,
      pill: `Delivery · ${drop.needsReview ? "We'll confirm" : feeText(drop)}`,
      pinTone: 'drop',
      pillMuted: false,
      ...(drop.needsReview ? { pillReview: true } : {}),
    };
  }
  if (pick && spots.pickup) {
    const confirm = pick.needsReview;
    out.pickup = {
      pin: spots.pickup,
      freePath: pick.freePath,
      paidPath: pick.paidPath,
      pill: `Collection · ${confirm ? "We'll confirm" : feeText(pick)}`,
      pinTone: 'pickup',
      pillMuted: false,
      ...(confirm ? { pillReview: true } : {}),
    };
  } else if (!pick && spots.selfReturn && spots.pickup) {
    const grey: TripDraw = {
      pin: spots.pickup,
      freePath: [],
      paidPath: [],
      pill: 'Collection · You return it',
      pinTone: 'muted',
      pillMuted: true,
    };
    out.pickup = grey;
  }
  return out;
}

export function RouteMap({ quote, spots, freeMiles }: Props) {
  const mapId = useId();
  const wrapRef = useRef<HTMLDivElement>(null);
  const box = useRef<HTMLDivElement>(null);
  const handle = useRef<MapHandle | null>(null);
  const hubRef = useRef<LatLng | null>(null);
  const [ready, setReady] = useState(false);
  const [failed, setFailed] = useState(false);
  const [expanded, setExpanded] = useState(false);

  useEffect(() => {
    let cancelled = false;
    (async () => {
      try {
        const cfg = await getMapConfig();
        const { createMap } = await import('./map');
        if (cancelled || !box.current) return;
        hubRef.current = cfg.hub;
        handle.current = createMap(box.current, cfg.styleUrl, cfg.hub, () =>
          setFailed(true),
        );
        setReady(true);
      } catch {
        if (!cancelled) setFailed(true);
      }
    })();
    return () => {
      cancelled = true;
      handle.current?.destroy();
      handle.current = null;
    };
  }, []);

  useEffect(() => {
    const h = handle.current;
    const hub = hubRef.current;
    if (!ready || !h || !hub) return;
    h.setTrips(buildTrips(quote, spots, hub, freeMiles));
    h.fitToContent();
  }, [ready, quote, spots, freeMiles]);

  useEffect(() => {
    if (!expanded) return;
    wrapRef.current?.scrollIntoView?.({
      behavior: prefersReducedMotion() ? 'auto' : 'smooth',
      block: 'nearest',
    });
  }, [expanded]);

  return (
    <div class="route-map" ref={wrapRef}>
      {ready && !failed && (
        <button
          type="button"
          class="map-toggle"
          aria-expanded={expanded}
          aria-controls={mapId}
          onClick={() => setExpanded((value) => !value)}
        >
          {expanded ? 'Collapse map' : 'Expand map'}
        </button>
      )}
      <div
        class={expanded && !failed ? 'map-box map-box--expanded' : 'map-box'}
        id={mapId}
      >
        <div class="map-canvas" ref={box} />
        {failed && <p class="map-failed">Map unavailable</p>}
      </div>
      <p class="sr-only" aria-live="polite">
        {quote && spots
          ? summaryText(quote, spots.selfReturn, spots.selfPickup)
          : ''}
      </p>
    </div>
  );
}
