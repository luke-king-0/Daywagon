import { useEffect, useRef, useState } from 'preact/hooks';
import { getMapConfig, type LatLng, type Quote, type QuoteTrip } from '../api';
import type { MapHandle, TripsDraw } from '../shared/map';
import { formatMoney } from '../shared/money';
import { firstStopLabel } from '../shared/wording';

// The addresses a settled quote was priced for.
export interface QuotedSpots {
  dropoff: LatLng | null;
  pickup: LatLng | null;
  selfReturn: boolean;
  selfPickup?: boolean;
}

interface Props {
  quote: Quote;
  spots: QuotedSpots;
  party?: boolean;
  lastQuoted?: boolean;
}

function miles(t: QuoteTrip): string {
  return `${t.billedMiles} road ${t.billedMiles === 1 ? 'mile' : 'miles'}`;
}

export function summaryText(
  q: Quote,
  selfReturn: boolean,
  selfPickup = false,
  party = false,
): string {
  const drop = q.trips.find((t) => t.kind === 'dropoff');
  const pick = q.trips.find((t) => t.kind === 'pickup');
  if (party)
    return drop
      ? `Party location, ${miles(drop)} each way. Delivery ${formatMoney(drop.feeCents)}${pick ? `, collection ${formatMoney(pick.feeCents)}` : ''}.${q.needsReview ? " We'll confirm your route." : ''}`
      : '';

  const parts: string[] = [];
  const part = (name: string, t: QuoteTrip) => {
    parts.push(
      `${name} ${miles(t)}, ${formatMoney(t.feeCents)}${t.needsReview ? ' pending confirmation' : ''}.`,
    );
  };
  if (drop) part('Delivery', drop);
  else if (selfPickup)
    parts.push(`${firstStopLabel(selfPickup)}: you pick it up at our spot.`);
  if (pick) part('Collection', pick);
  else if (selfReturn) parts.push('Collection: you return it to our spot.');
  return parts.join(' ');
}

export function buildTrips(
  q: Quote,
  spots: QuotedSpots,
  hub: LatLng,
  party = false,
): TripsDraw {
  const drop = q.trips.find((t) => t.kind === 'dropoff');
  const pick = party ? undefined : q.trips.find((t) => t.kind === 'pickup');
  const out: TripsDraw = {
    drop: null,
    pickup: null,
    hub,
    needsReview: q.needsReview,
  };
  if (drop && spots.dropoff) {
    const review = party ? q.needsReview : drop.needsReview;
    const label = party ? 'Party location' : 'Delivery';
    out.drop = {
      pin: spots.dropoff,
      path: drop.path,
      pill: review ? `${label} · We'll confirm` : label,
      pinTone: 'drop',
      pillMuted: false,
      ...(review ? { pillReview: true } : {}),
    };
  }
  if (pick && spots.pickup) {
    out.pickup = {
      pin: spots.pickup,
      path: pick.path,
      pill: pick.needsReview ? "Collection · We'll confirm" : 'Collection',
      pinTone: 'pickup',
      pillMuted: false,
      ...(pick.needsReview ? { pillReview: true } : {}),
    };
  }
  return out;
}

function RouteCanvas({ quote, spots, party, lastQuoted }: Props) {
  const box = useRef<HTMLDivElement>(null);
  const handle = useRef<MapHandle | null>(null);
  const hubRef = useRef<LatLng | null>(null);
  const [ready, setReady] = useState(false);
  const [failed, setFailed] = useState(false);

  useEffect(() => {
    let cancelled = false;
    (async () => {
      try {
        const cfg = await getMapConfig();
        const { createMap } = await import('../shared/map');
        if (cancelled || !box.current) return;
        hubRef.current = cfg.hub;
        handle.current = createMap(box.current, cfg.styleUrl, cfg.hub, () => {
          if (!cancelled) setFailed(true);
        });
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
    h.setTrips(buildTrips(quote, spots, hub, party));
    h.fitToContent();
  }, [ready, quote, spots, party]);

  return (
    <>
      <p class="storefront-hint">
        {lastQuoted && 'Last quoted route. '}
        {summaryText(quote, spots.selfReturn, spots.selfPickup, party)}
      </p>
      <div class="map-box">
        <div class="map-canvas" ref={box} />
        {!ready && !failed && (
          <p class="map-failed" role="status">
            Loading map…
          </p>
        )}
        {failed && (
          <p class="map-failed" role="status">
            Map unavailable
          </p>
        )}
      </div>
    </>
  );
}

export function RouteMap(props: Props) {
  const [open, setOpen] = useState(false);
  if (
    props.quote.trips.length === 0 ||
    (props.spots.selfPickup && props.spots.selfReturn)
  )
    return null;
  return (
    <details
      class="storefront-panel storefront-map"
      onToggle={(event) => setOpen(event.currentTarget.open)}
    >
      <summary>View route map</summary>
      {open && <RouteCanvas {...props} />}
    </details>
  );
}
