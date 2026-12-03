import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, render, screen } from '@testing-library/preact';
import { App } from './App';
import { resetTracking } from './api';
import { TERMS_VERSION } from './storefront/pricing';
import { resetSource } from './source';

vi.mock('./shared/map', () => ({
  createMap: () => ({ setTrips() {}, fitToContent() {}, destroy() {} }),
}));

function visit(search: string) {
  window.history.replaceState(null, '', `/${search}`);
  vi.stubGlobal(
    'fetch',
    vi.fn(() => Promise.resolve(new Response(null, { status: 503 }))),
  );
  return render(<App />);
}

afterEach(() => {
  cleanup();
  resetTracking();
  resetSource();
  vi.unstubAllGlobals();
  window.history.replaceState(null, '', '/');
});

it.each(['terms', 'privacy'])(
  'links home from %s without resetting the quote',
  (page) => {
    visit(`?page=${page}`);
    expect(
      screen.getByRole('link', { name: 'Daywagon home' }).getAttribute('href'),
    ).toBe('/');
  },
);

describe('terms page', () => {
  it('shows confirmed policies and identifies outstanding launch details', () => {
    visit(`?page=terms&version=${TERMS_VERSION}`);
    expect(
      screen.getByText(/within one business day after we drop off/),
    ).toBeTruthy();
    expect(screen.getByText(/each base visit fee by 10%/)).toBeTruthy();
    expect(screen.getByText(/pending publication/)).toBeTruthy();
    expect(document.body.textContent).not.toContain('[FOUNDER TO CONFIRM]');
    expect(
      screen.getAllByRole('link', { name: 'Manage reservation' }).length,
    ).toBeGreaterThan(0);
  });

  it('preserves the terms from before zone pricing', () => {
    visit('?page=terms&version=2026-12-02.preview.1');
    expect(
      screen.getByText(/within one business day after we drop off/),
    ).toBeTruthy();
    expect(screen.queryByText('Delivery and collection charges')).toBeNull();
  });

  it('preserves draft.3 as customers saw it', () => {
    visit('?page=terms&version=2026-12-01.draft.3');
    expect(screen.getByText(/Before submitting your booking/)).toBeTruthy();
    expect(document.body.textContent).toContain('[FOUNDER TO CONFIRM]');
  });

  it('serves the original wording under the previously accepted version', () => {
    visit('?page=terms&version=2026-12-01.draft');
    expect(screen.getByText(/The rest of the total is due/)).toBeTruthy();
    expect(screen.queryByText(/within one business day/)).toBeNull();
  });

  it('keeps the prior receipt instructions under draft.2', () => {
    visit('?page=terms&version=2026-12-01.draft.2');
    expect(
      screen.getByText(/private link from your confirmation/),
    ).toBeTruthy();
    expect(screen.queryByText(/Before submitting your booking/)).toBeNull();
  });

  it('does not display a different revision under a versioned terms link', () => {
    visit('?page=terms&version=other-version');
    expect(screen.getByRole('alert').textContent).toContain('unavailable');
    expect(screen.queryByRole('heading', { name: 'Cancellation' })).toBeNull();
  });
});

describe('pilot policy draft', () => {
  it('shows approved replacement amounts in an explicitly separate review draft', () => {
    visit('?page=terms&version=2026-12-03.pilot-draft');
    expect(screen.getByText('Draft')).toBeTruthy();
    expect(
      screen.getByText(/moving or party rentals for future visits/),
    ).toBeTruthy();
    expect(screen.getByText(/not approved for live bookings/)).toBeTruthy();
    for (const item of [
      'Chair — $15',
      'Table — $50',
      'Cooler — $75',
      'Tote — $20',
      'Dolly — $50',
    ]) {
      expect(screen.getByText(item)).toBeTruthy();
    }
    expect(screen.getByText(/assigned return appointment/)).toBeTruthy();
    expect(screen.getByText(/at least 48 hours for party/)).toBeTruthy();
    expect(screen.getByRole('link', { name: 'Reservation help' })).toBeTruthy();
    expect(document.body.textContent).not.toMatch(
      /cleaning fee|FOUNDER TO CONFIRM|7890/,
    );
  });

  it('keeps the draft out of the checkout terms revision', () => {
    visit(`?page=terms&version=${TERMS_VERSION}`);
    expect(screen.queryByText('Replacement prices')).toBeNull();
    expect(screen.queryByText(/not approved for live bookings/)).toBeNull();
  });
});

describe('privacy page', () => {
  it('lists what is collected, with the placeholders and the Draft badge', () => {
    visit('?page=privacy');
    expect(screen.getByText(/handled by Stripe/)).toBeTruthy();
    expect(screen.getByText(/without the addresses/)).toBeTruthy();
    expect(screen.getByText(/Anonymous step counts/)).toBeTruthy();
    expect(document.body.textContent).not.toMatch(
      /seating waitlist|FOUNDER TO CONFIRM/,
    );
  });
});

describe('footer links', () => {
  it.each([
    ['', 'quote page'],
    ['?page=terms', 'terms page'],
    ['?page=privacy', 'privacy page'],
    ['?booking=b1&status=cancel', 'return page'],
  ])('shows Terms and Privacy on %s (%s)', (search) => {
    visit(search);
    const nav = screen.getByRole('navigation', { name: 'Legal' });
    const links = [...nav.querySelectorAll('a')];
    expect(links.map((a) => [a.textContent, a.getAttribute('href')])).toEqual([
      ['Terms', '/?page=terms'],
      ['Privacy', '/?page=privacy'],
    ]);
  });
});

describe('terms cancellation policy', () => {
  it('states the decided cancellation policy', () => {
    const { container } = visit('?page=terms');
    const text = container.textContent ?? '';
    expect(text).toMatch(/cancel at least 72 hours before delivery/i);
    expect(text).toContain('48 hours');
    expect(text).toContain('deposit is kept');
    expect(text).toContain('original card');
    expect(text).not.toContain('$25 cleaning fee');
  });
});
