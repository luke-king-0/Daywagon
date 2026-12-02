import { useEffect, useRef, useState } from 'preact/hooks';
import { getMapConfig } from '../api';
import type { StopPin, StopsMapHandle } from '../shared/map';

// The day's doorstep stops as numbered pins. MapLibre loads on demand, like RouteMap.
export function AdminMap(props: { pins: StopPin[] }) {
  const box = useRef<HTMLDivElement>(null);
  const handle = useRef<StopsMapHandle | null>(null);
  const [ready, setReady] = useState(false);
  const [failed, setFailed] = useState(false);

  useEffect(() => {
    let cancelled = false;
    (async () => {
      try {
        const cfg = await getMapConfig();
        const { createStopsMap } = await import('../shared/map');
        if (cancelled || !box.current) return;
        handle.current = createStopsMap(
          box.current,
          cfg.styleUrl,
          cfg.hub,
          () => setFailed(true),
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
    if (ready) handle.current?.setStops(props.pins);
  }, [ready, props.pins]);

  return (
    <div class="route-map" role="region" aria-label="Map of the day's stops">
      <div class="map-box">
        <div class="map-canvas" ref={box} />
        {failed && <p class="map-failed">Map unavailable</p>}
      </div>
    </div>
  );
}
