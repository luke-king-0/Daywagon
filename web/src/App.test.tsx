import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, render, screen } from '@testing-library/preact';
import { App } from './App';

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('App', () => {
  it('renders the headline', () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(() => new Promise(() => {})),
    );
    render(<App />);
    expect(
      screen.getByRole('heading', { name: 'ReadyBorrow Rentals' }),
    ).toBeTruthy();
    expect(screen.getByText('API: checking…')).toBeTruthy();
  });

  it('shows API: ok when the health check succeeds', async () => {
    vi.stubGlobal(
      'fetch',
      vi
        .fn()
        .mockResolvedValue(
          new Response(JSON.stringify({ status: 'ok', version: 'dev' })),
        ),
    );
    render(<App />);
    expect(await screen.findByText('API: ok')).toBeTruthy();
  });

  it('shows API: unavailable when fetch rejects', async () => {
    vi.stubGlobal('fetch', vi.fn().mockRejectedValue(new TypeError('offline')));
    render(<App />);
    expect(await screen.findByText('API: unavailable')).toBeTruthy();
  });

  it('shows API: unavailable on a 500', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn().mockResolvedValue(new Response('boom', { status: 500 })),
    );
    render(<App />);
    expect(await screen.findByText('API: unavailable')).toBeTruthy();
  });
});
