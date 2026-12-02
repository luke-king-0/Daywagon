import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, render, screen } from '@testing-library/preact';
import { App } from './App';
import { resetTracking } from './api';
import { TERMS_VERSION } from './pricing';
import { resetSource } from './source';

vi.mock('./map', () => ({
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

describe('terms page', () => {
  it('shows the Draft badge, the date and the literal placeholders', () => {
    visit(`?page=terms&version=${TERMS_VERSION}`);
    expect(screen.getByRole('heading', { level: 1 }).textContent).toContain(
      'Rental terms',
    );
    expect(screen.getByText('Draft')).toBeTruthy();
    expect(
      screen.getByText(/within one business day after we drop off/),
    ).toBeTruthy();
    expect(screen.getByText('Last updated: 2026-12-01')).toBeTruthy();
    for (const h of [
      "What's included",
      'Deposit and balance',
      'Delivery and collection windows',
      'Care of totes (moving rentals)',
      'Damage or lost items',
      'Late return',
      'Cancellation',
      'Liability',
      'Contact',
    ]) {
      expect(screen.getByRole('heading', { name: h })).toBeTruthy();
    }
    expect(
      screen.getAllByText(/\[FOUNDER TO CONFIRM\]/).length,
    ).toBeGreaterThan(3);
    expect(screen.getByText(/at least 72 hours before delivery/)).toBeTruthy();
    expect(screen.queryByText('Pick your dates')).toBeNull();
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

describe('privacy page', () => {
  it('lists what is collected, with the placeholders and the Draft badge', () => {
    visit('?page=privacy');
    expect(screen.getByText('Draft')).toBeTruthy();
    expect(screen.getByText('Last updated: 2026-12-01')).toBeTruthy();
    expect(screen.getByText(/handled by Stripe/)).toBeTruthy();
    expect(screen.getByText(/without the addresses/)).toBeTruthy();
    expect(screen.getByText(/Anonymous step counts/)).toBeTruthy();
    expect(
      screen.getByText(/campaign labels and referring website/),
    ).toBeTruthy();
    expect(screen.getByText(/event month, guest count or notes/)).toBeTruthy();
    expect(
      screen.getByRole('heading', { name: 'How long we keep it' }),
    ).toBeTruthy();
    expect(
      screen.getByRole('heading', { name: 'Asking us to delete your data' }),
    ).toBeTruthy();
    expect(screen.getAllByText('[FOUNDER TO CONFIRM]')).toHaveLength(2);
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
    expect(text).toMatch(/change your dates free/i);
    expect(text).toContain('the deposit is kept');
    expect(text).toMatch(/Party rentals:.*48 hours/i);
    expect(text).toContain("can't serve your booking, your full deposit");
    expect(text).toContain('original card');
    expect(text).toMatch(/nobody is there.*\[FOUNDER TO CONFIRM\]/);
    expect(text).toContain('contact us before disputing a charge');
    expect(screen.getByText('Draft')).toBeTruthy();
  });
});

describe('terms party section', () => {
  it('has a draft party section with the replacement charges still to be confirmed', () => {
    visit('?page=terms');
    expect(
      screen.getByRole('heading', {
        name: 'Party rentals (tables, chairs and coolers)',
      }),
    ).toBeTruthy();
    const text = document.body.textContent ?? '';
    expect(text).toContain('Draft party terms');
    expect(text).toContain('chair $30, table $75, cooler $80');
    expect(text).toContain('$25 cleaning fee');
    expect(text).toMatch(/replacement cost[\s\S]*\[FOUNDER TO CONFIRM\]/);
    expect(text).toContain('at least 48 hours before delivery');
  });
});
