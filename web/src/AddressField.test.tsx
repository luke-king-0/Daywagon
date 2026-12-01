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
    <AddressField id="a" label={LABEL} value={null} onChange={onChange} />,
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

  it('Enter without ArrowDown resolves the top suggestion with no extra suggest calls', async () => {
    const f = stubFetch(oneSuggestion);
    field();
    type('1 Main');
    await screen.findByRole('option');
    expect(suggestCalls(f)).toHaveLength(1);
    fireEvent.keyDown(input(), { key: 'Enter' });
    await waitFor(() =>
      expect(onChange).toHaveBeenCalledWith({
        placeId: 'p1',
        label: '1 Main St, Amelia',
        lat: 39.03,
        lng: -84.2,
      }),
    );
    expect(suggestCalls(f)).toHaveLength(1);
  });

  it('blurring an unpicked typed or autofilled address prompts to pick from the list without extra paid calls', async () => {
    const f = stubFetch(oneSuggestion);
    field();
    // Simulate autofill / full-address paste via input event without picking a suggestion
    fireEvent.input(input(), {
      target: { value: '1 Main St, Batavia, OH' },
    });
    await screen.findByRole('option');
    expect(suggestCalls(f)).toHaveLength(1);

    fireEvent.blur(input());
    expect(
      await screen.findByText('Pick an address from the list.'),
    ).toBeTruthy();
    expect(input().getAttribute('aria-invalid')).toBe('true');
    // No resolvePlace call was made on blur
    expect(
      f.mock.calls.filter(
        ([u]) => u.startsWith('/api/places/') && !u.includes('suggest'),
      ),
    ).toHaveLength(0);

    fireEvent.click(screen.getByRole('button', { name: 'Show list' }));
    const opt = await screen.findByRole('option');
    expect(opt.getAttribute('aria-selected')).toBe('true');
    expect(document.activeElement).toBe(input());
    expect(suggestCalls(f)).toHaveLength(1);
  });

  it('offers a Try again button when address lookup fails', async () => {
    let fail = true;
    const f = stubFetch((url) =>
      fail ? json({ error: 'unavailable' }, 503) : oneSuggestion(url),
    );
    field();
    type('1 Main');
    await screen.findByText(/Address lookup is unavailable/);
    fail = false;
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
    expect(
      await screen.findByRole('option', { name: '1 Main St' }),
    ).toBeTruthy();
    expect(suggestCalls(f)).toHaveLength(2);
  });
});
