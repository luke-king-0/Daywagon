import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/preact';
import { AddressField } from './AddressField';

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status });

const LABEL = 'Address';
const onChange = vi.fn();

function field() {
  return render(
    <AddressField
      id="a"
      label={LABEL}
      tone="drop"
      value={null}
      onChange={onChange}
    />,
  );
}

const input = () => screen.getByLabelText(LABEL) as HTMLInputElement;
const type = (value: string) => fireEvent.input(input(), { target: { value } });

type Handler = (url: string) => Response | Promise<Response>;

function stubFetch(handler: Handler) {
  const f = vi.fn((url: string) => Promise.resolve(handler(url)));
  vi.stubGlobal('fetch', f);
  return f;
}

const suggestCalls = (f: ReturnType<typeof stubFetch>) =>
  f.mock.calls.filter(([u]) => u.startsWith('/api/places/suggest'));

const oneSuggestion = (url: string) =>
  url.startsWith('/api/places/suggest')
    ? json({ suggestions: [{ placeId: 'p1', label: '1 Main St' }] })
    : json({
        placeId: 'p1',
        label: '1 Main St, Amelia',
        lat: 39.03,
        lng: -84.2,
      });

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.clearAllMocks();
});

describe('address field races', () => {
  it('ignores a stale slower suggest response', async () => {
    const pending: Record<string, (r: Response) => void> = {};
    const f = stubFetch(
      (url) =>
        new Promise<Response>((resolve) => {
          pending[new URL(url, 'http://x').searchParams.get('q')!] = resolve;
        }) as unknown as Response,
    );
    field();
    type('abc');
    await waitFor(() => expect(suggestCalls(f)).toHaveLength(1));
    type('abcd');
    await waitFor(() => expect(suggestCalls(f)).toHaveLength(2));

    pending['abcd'](json({ suggestions: [{ placeId: 'n', label: 'Newer' }] }));
    expect(await screen.findByRole('option', { name: 'Newer' })).toBeTruthy();
    pending['abc'](json({ suggestions: [{ placeId: 'o', label: 'Older' }] }));
    await new Promise((r) => setTimeout(r, 50));
    expect(screen.queryByRole('option', { name: 'Older' })).toBeNull();
    expect(screen.getByRole('option', { name: 'Newer' })).toBeTruthy();
  });

  it('keeps the second pick when the first resolve settles later', async () => {
    const pending: Record<string, (r: Response) => void> = {};
    stubFetch((url) => {
      if (url.startsWith('/api/places/suggest')) {
        return json({
          suggestions: [
            { placeId: 'p1', label: 'First St' },
            { placeId: 'p2', label: 'Second St' },
          ],
        });
      }
      return new Promise<Response>((resolve) => {
        pending[url.split('/').pop()!] = resolve;
      }) as unknown as Response;
    });
    field();
    type('Some');
    fireEvent.click(await screen.findByRole('option', { name: 'First St' }));
    type('Some St');
    fireEvent.click(await screen.findByRole('option', { name: 'Second St' }));
    await waitFor(() => expect(pending['p1'] && pending['p2']).toBeTruthy());

    pending['p2'](json({ placeId: 'p2', label: 'Second', lat: 40, lng: -85 }));
    await waitFor(() => expect(onChange).toHaveBeenCalledTimes(1));
    pending['p1'](json({ placeId: 'p1', label: 'First', lat: 39, lng: -84 }));
    await new Promise((r) => setTimeout(r, 50));
    expect(onChange).toHaveBeenCalledTimes(1);
    expect(onChange).toHaveBeenCalledWith({
      placeId: 'p2',
      label: 'Second',
      lat: 40,
      lng: -85,
    });
  });

  it('clears a failed-pick message when the text changes', async () => {
    stubFetch((url) =>
      url.startsWith('/api/places/suggest')
        ? oneSuggestion(url)
        : json({ error: 'not_found' }, 404),
    );
    field();
    type('1 Main');
    fireEvent.click(await screen.findByRole('option'));
    await screen.findByText('Address not found. Try another suggestion.');
    type('1 Main S');
    expect(
      screen.queryByText('Address not found. Try another suggestion.'),
    ).toBeNull();
  });
});

describe('address field keyboard', () => {
  it('ArrowDown then Enter picks the first suggestion', async () => {
    stubFetch(oneSuggestion);
    field();
    type('1 Main');
    await screen.findByRole('option');
    fireEvent.keyDown(input(), { key: 'ArrowDown' });
    expect(screen.getByRole('option').getAttribute('aria-selected')).toBe(
      'true',
    );
    fireEvent.keyDown(input(), { key: 'Enter' });
    await waitFor(() =>
      expect(onChange).toHaveBeenCalledWith({
        placeId: 'p1',
        label: '1 Main St, Amelia',
        lat: 39.03,
        lng: -84.2,
      }),
    );
    expect(input().value).toBe('1 Main St');
  });

  it('Escape closes the list and ArrowDown reopens it on the first option', async () => {
    stubFetch(oneSuggestion);
    field();
    type('1 Main');
    await screen.findByRole('option');
    fireEvent.keyDown(input(), { key: 'Escape' });
    expect(screen.queryByRole('option')).toBeNull();
    expect(input().getAttribute('aria-expanded')).toBe('false');
    fireEvent.keyDown(input(), { key: 'ArrowDown' });
    const opt = await screen.findByRole('option');
    expect(opt.getAttribute('aria-selected')).toBe('true');
    expect(input().getAttribute('aria-activedescendant')).toBe(opt.id);
  });
});
