import { useEffect, useState } from 'preact/hooks';
import { getHealth } from './api';

type ApiState = 'checking…' | 'ok' | 'unavailable';

export function App() {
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
