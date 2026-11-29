import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/preact';
import { App } from './App';

const { handle, createMap } = vi.hoisted(() => {
  const handle = { showPlace: vi.fn(), destroy: vi.fn() };
  return { handle, createMap: vi.fn(() => handle) };
});
vi.mock('./map', () => ({ createMap }));

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status });

const config = {
  styleUrl: 'https://maps.example/descriptor?key=k',
  stage: 'dev',
};
const place = {
  placeId: 'p1',
  label: '1 Main St, Amelia',
  lat: 39.03,
  lng: -84.2,
};

type Handler = (url: string) => Response | Promise<Response>;

// map-config is always answered; other URLs go to the handler.
function stubFetch(handler: Handler, cfg: Response = json(config)) {
  const fetchMock = vi.fn((url: string) =>
    url === '/api/map-config' ? Promise.resolve(cfg) : handler(url),
  );
  vi.stubGlobal('fetch', fetchMock);
  return fetchMock;
}

const suggestCalls = (f: ReturnType<typeof stubFetch>) =>
  f.mock.calls.filter(([u]) => u.startsWith('/api/places/suggest'));

async function typeAddress(value: string) {
  const input = (await screen.findByLabelText('Address')) as HTMLInputElement;
  fireEvent.input(input, { target: { value } });
}

beforeEach(() => {
  window.history.pushState({}, '', '/?view=map');
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.clearAllMocks();
  window.history.pushState({}, '', '/');
});

describe('map view', () => {
  it('leaves the home page alone without ?view=map', () => {
    window.history.pushState({}, '', '/');
    const f = stubFetch(() => json({ status: 'ok', version: 'dev' }));
    render(<App />);
    expect(
      screen.getByRole('heading', { name: 'ReadyBorrow Rentals' }),
    ).toBeTruthy();
    expect(f.mock.calls.some(([u]) => u === '/api/map-config')).toBe(false);
  });

  it('stays on the home page when map-config is 404 (prod)', async () => {
    stubFetch(
      () => json({ status: 'ok', version: 'dev' }),
      json({ error: 'not_found' }, 404),
    );
    render(<App />);
    expect(await screen.findByText('API: ok')).toBeTruthy();
    expect(screen.queryByLabelText('Address')).toBeNull();
  });

  it('creates the map with the configured style', async () => {
    stubFetch(() => json({ suggestions: [] }));
    render(<App />);
    await screen.findByLabelText('Address');
    await waitFor(() => expect(createMap).toHaveBeenCalled());
    expect(createMap.mock.calls[0]).toEqual([
      expect.anything(),
      config.styleUrl,
    ]);
  });

  it('shows loading, then suggestions', async () => {
    stubFetch(() =>
      json({ suggestions: [{ placeId: 'p1', label: '1 Main St' }] }),
    );
    render(<App />);
    expect(await screen.findByText('Type at least 3 characters.')).toBeTruthy();
    await typeAddress('1 Mai');
    expect(await screen.findByText('Searching…')).toBeTruthy();
    expect(
      await screen.findByRole('button', { name: '1 Main St' }),
    ).toBeTruthy();
  });

  it('does not fetch under 3 trimmed characters', async () => {
    const f = stubFetch(() => json({ suggestions: [] }));
    render(<App />);
    await typeAddress(' ab ');
    await new Promise((r) => setTimeout(r, 400));
    expect(suggestCalls(f)).toHaveLength(0);
    expect(screen.getByText('Type at least 3 characters.')).toBeTruthy();
  });

  it('selecting a suggestion resolves it and marks the map', async () => {
    stubFetch((url) =>
      url.startsWith('/api/places/suggest')
        ? json({ suggestions: [{ placeId: 'p1', label: '1 Main St' }] })
        : json(place),
    );
    render(<App />);
    await typeAddress('1 Main');
    fireEvent.click(await screen.findByRole('button', { name: '1 Main St' }));
    expect(
      await screen.findByText(/1 Main St, Amelia \(39\.03000, -84\.20000\)/),
    ).toBeTruthy();
    await waitFor(() =>
      expect(handle.showPlace).toHaveBeenCalledWith(39.03, -84.2),
    );
  });

  it('shows No matches', async () => {
    stubFetch(() => json({ suggestions: [] }));
    render(<App />);
    await typeAddress('zzzz');
    expect(await screen.findByText('No matches')).toBeTruthy();
  });

  it.each([
    ['502', () => json({ error: 'lookup_unavailable' }, 502)],
    ['503', () => json({ error: 'lookup_unavailable' }, 503)],
    ['network error', () => Promise.reject(new TypeError('offline'))],
  ])('shows unavailable on %s', async (_name, handler) => {
    stubFetch(handler as Handler);
    render(<App />);
    await typeAddress('1 Main');
    expect(await screen.findByText('Address lookup unavailable')).toBeTruthy();
  });

  it('shows Address not found when resolve is 404', async () => {
    stubFetch((url) =>
      url.startsWith('/api/places/suggest')
        ? json({ suggestions: [{ placeId: 'p1', label: '1 Main St' }] })
        : json({ error: 'not_found' }, 404),
    );
    render(<App />);
    await typeAddress('1 Main');
    fireEvent.click(await screen.findByRole('button', { name: '1 Main St' }));
    expect(await screen.findByText('Address not found')).toBeTruthy();
    expect(handle.showPlace).not.toHaveBeenCalled();
  });

  it('shows unavailable when resolve fails otherwise', async () => {
    stubFetch((url) =>
      url.startsWith('/api/places/suggest')
        ? json({ suggestions: [{ placeId: 'p1', label: '1 Main St' }] })
        : json({ error: 'lookup_unavailable' }, 502),
    );
    render(<App />);
    await typeAddress('1 Main');
    fireEvent.click(await screen.findByRole('button', { name: '1 Main St' }));
    expect(await screen.findByText('Address lookup unavailable')).toBeTruthy();
  });

  it('ignores a stale slower response', async () => {
    const pending: Record<string, (r: Response) => void> = {};
    const f = stubFetch(
      (url) =>
        new Promise<Response>((resolve) => {
          pending[new URL(url, 'http://x').searchParams.get('q')!] = resolve;
        }),
    );
    render(<App />);
    await typeAddress('abc');
    await waitFor(() => expect(suggestCalls(f)).toHaveLength(1));
    await typeAddress('abcd');
    await waitFor(() => expect(suggestCalls(f)).toHaveLength(2));

    pending['abcd'](
      json({ suggestions: [{ placeId: 'new', label: 'Newer' }] }),
    );
    expect(await screen.findByRole('button', { name: 'Newer' })).toBeTruthy();
    pending['abc'](json({ suggestions: [{ placeId: 'old', label: 'Older' }] }));
    await new Promise((r) => setTimeout(r, 50));
    expect(screen.queryByRole('button', { name: 'Older' })).toBeNull();
    expect(screen.getByRole('button', { name: 'Newer' })).toBeTruthy();
  });
});
