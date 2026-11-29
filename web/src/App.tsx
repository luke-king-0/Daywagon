import { useEffect, useState } from 'preact/hooks';
import { getHealth, getMapConfig, type MapConfig } from './api';
import { DevMap } from './DevMap';

type ApiState = 'checking…' | 'ok' | 'unavailable';

function Home() {
  const [api, setApi] = useState<ApiState>('checking…');

  useEffect(() => {
    getHealth().then(
      () => setApi('ok'),
      () => setApi('unavailable'),
    );
  }, []);

  return (
    <main>
      <h1>ReadyBorrow Rentals</h1>
      <p>Moving box rentals in Amelia &amp; Batavia</p>
      <p aria-live="polite">API: {api}</p>
    </main>
  );
}

// The map view is a query string on `/` (no router). It shows only when the API says this is not prod.
function MapGate() {
  const [cfg, setCfg] = useState<MapConfig | null>(null);

  useEffect(() => {
    getMapConfig().then(setCfg, () => setCfg(null));
  }, []);

  if (cfg && cfg.stage !== 'prod') return <DevMap styleUrl={cfg.styleUrl} />;
  return <Home />;
}

export function App() {
  const view = new URLSearchParams(window.location.search).get('view');
  return view === 'map' ? <MapGate /> : <Home />;
}
