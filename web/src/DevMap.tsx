import { useEffect, useRef, useState } from 'preact/hooks';
import {
  ApiError,
  resolvePlace,
  suggestPlaces,
  type MapConfig,
  type Place,
  type Suggestion,
} from './api';
import type { MapHandle } from './map';

const MIN_CHARS = 3;
const DEBOUNCE_MS = 250;

type Lookup = 'idle' | 'loading' | 'ok' | 'empty' | 'unavailable' | 'picked';
type Pick = 'none' | 'resolving' | 'notfound' | 'unavailable';

// Dev-only spike for slice 02: address lookup next to a map.
export function DevMap({ config }: { config: MapConfig }) {
  const { styleUrl, hub } = config;
  const [query, setQuery] = useState('');
  const [lookup, setLookup] = useState<Lookup>('idle');
  const [suggestions, setSuggestions] = useState<Suggestion[]>([]);
  const [pick, setPick] = useState<Pick>('none');
  const [place, setPlace] = useState<Place | null>(null);
  const [map, setMap] = useState<MapHandle | null>(null);
  const [mapFailed, setMapFailed] = useState(false);
  const container = useRef<HTMLDivElement>(null);
  const pickSeq = useRef(0);

  // Loaded on demand so MapLibre stays out of the home page bundle.
  useEffect(() => {
    let handle: MapHandle | undefined;
    let stopped = false;
    setMapFailed(false);
    import('./map')
      .then(({ createMap }) => {
        if (stopped || !container.current) return;
        handle = createMap(container.current, styleUrl, hub);
        setMap(handle);
      })
      // A missing WebGL context makes createMap throw; a failed chunk load rejects the import.
      .catch(() => {
        if (!stopped) setMapFailed(true);
      });
    return () => {
      stopped = true;
      handle?.destroy();
    };
  }, [styleUrl, hub.lat, hub.lng]);

  useEffect(() => {
    if (place) map?.showPlace(place.lat, place.lng);
  }, [map, place]);

  useEffect(() => {
    const q = query.trim();
    if (q.length < MIN_CHARS) {
      setLookup('idle');
      setSuggestions([]);
      return;
    }
    setLookup('loading');
    const ctrl = new AbortController();
    const timer = setTimeout(() => {
      suggestPlaces(q, ctrl.signal).then(
        (got) => {
          // the signal check also covers a fetch that ignores abort.
          if (ctrl.signal.aborted) return;
          setSuggestions(got);
          setLookup(got.length ? 'ok' : 'empty');
        },
        () => {
          if (ctrl.signal.aborted) return;
          setSuggestions([]);
          setLookup('unavailable');
        },
      );
    }, DEBOUNCE_MS);
    return () => {
      clearTimeout(timer);
      ctrl.abort();
    };
  }, [query]);

  function choose(s: Suggestion) {
    const seq = ++pickSeq.current;
    setLookup('picked');
    setPick('resolving');
    setPlace(null);
    resolvePlace(s.placeId).then(
      (p) => {
        if (seq !== pickSeq.current) return;
        setPick('none');
        setPlace(p);
      },
      (err) => {
        if (seq !== pickSeq.current) return;
        setPick(
          err instanceof ApiError && err.status === 404
            ? 'notfound'
            : 'unavailable',
        );
      },
    );
  }

  return (
    <main>
      <h1>Address lookup (dev)</h1>
      <label for="address">Address</label>
      <input
        id="address"
        type="search"
        autocomplete="off"
        maxLength={100}
        value={query}
        onInput={(e) => {
          // Invalidate any in-flight pick so a late resolve can't land and old pick messages clear.
          pickSeq.current++;
          setPick('none');
          setQuery(e.currentTarget.value);
        }}
      />
      <div aria-live="polite">
        {lookup === 'idle' && <p>Type at least {MIN_CHARS} characters.</p>}
        {lookup === 'loading' && <p>Searching…</p>}
        {lookup === 'empty' && <p>No matches</p>}
        {lookup === 'unavailable' && <p>Address lookup unavailable</p>}
        {pick === 'resolving' && <p>Finding that address…</p>}
        {pick === 'notfound' && <p>Address not found</p>}
        {pick === 'unavailable' && <p>Address lookup unavailable</p>}
        {place && (
          <p>
            {place.label} ({place.lat.toFixed(5)}, {place.lng.toFixed(5)})
          </p>
        )}
      </div>
      {lookup === 'ok' && (
        <ul class="suggestions" aria-label="Address suggestions">
          {suggestions.map((s) => (
            <li key={s.placeId}>
              <button type="button" onClick={() => choose(s)}>
                {s.label}
              </button>
            </li>
          ))}
        </ul>
      )}
      {mapFailed && <p>Map unavailable</p>}
      <div class="map" ref={container} />
    </main>
  );
}
