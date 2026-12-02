import {
  cleanup,
  fireEvent,
  render,
  screen,
  within,
} from '@testing-library/preact';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { Quote } from '../api';
import {
  PriceError,
  PriceHeadline,
  PriceLines,
  quoteErrorMessage,
} from './PriceCard';
import { FALLBACK_PRICING } from './pricing';

const quote: Quote = {
  lines: [
    { code: 'base', label: 'Starter kit', amountCents: 13900, why: 'Rental' },
    { code: 'pickup', label: 'Distance', amountCents: 1600, why: '8 miles' },
  ],
  trips: [],
  subtotalCents: 15500,
  taxCents: 0,
  totalCents: 15500,
  depositCents: 2500,
  dueLaterCents: 13000,
  needsReview: false,
  pricingVersion: 'test',
};

const repriced: Quote = {
  ...quote,
  lines: [
    quote.lines[0],
    { ...quote.lines[1], amountCents: 2000, why: '10 miles' },
  ],
  subtotalCents: 15900,
  totalCents: 15900,
  dueLaterCents: 13400,
};

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('quote feedback', () => {
  it('keeps the real total alone in a stable live region while the prior total animates', () => {
    const app = render(<PriceHeadline quote={quote} reviewMiles={30} />);
    const live = app.container.querySelector('[aria-live="polite"]')!;
    expect(live.textContent).toBe('$155.00');

    app.rerender(<PriceHeadline quote={repriced} reviewMiles={30} />);
    expect(app.container.querySelectorAll('[aria-live]')).toHaveLength(1);
    expect(app.container.querySelector('[aria-live]')).toBe(live);
    expect(live.textContent).toBe('$159.00');
    const outgoing = screen.getByText('$155.00');
    expect(outgoing.getAttribute('aria-hidden')).toBe('true');
    expect(live.contains(outgoing)).toBe(false);

    fireEvent.animationEnd(within(live as HTMLElement).getByText('$159.00'));
    expect(screen.queryByText('$155.00')).toBeNull();
    expect(live.textContent).toBe('$159.00');
  });

  it('swaps the total immediately with reduced motion', () => {
    vi.stubGlobal('matchMedia', () => ({ matches: true }));
    const app = render(<PriceHeadline quote={quote} reviewMiles={30} />);
    app.rerender(<PriceHeadline quote={repriced} reviewMiles={30} />);
    expect(screen.queryByText('$155.00')).toBeNull();
    expect(screen.getByText('$159.00').classList).not.toContain(
      'price-total-incoming',
    );
  });

  it('shows the party delivery fee once and combines additional mileage from both trips', () => {
    const q: Quote = {
      ...quote,
      lines: [
        {
          code: 'party_delivery',
          label: 'Delivery and collection',
          amountCents: 4000,
          why: '',
        },
        {
          code: 'dropoff_distance',
          label: 'Delivery distance',
          amountCents: 1800,
          why: '',
        },
        {
          code: 'pickup_distance',
          label: 'Collection distance',
          amountCents: 1800,
          why: '',
        },
      ],
    };
    render(<PriceLines quote={q} pricing={FALLBACK_PRICING} />);
    expect(screen.getByText('Flat fee for both trips')).toBeTruthy();
    expect(screen.getByText('$40.00')).toBeTruthy();
    expect(screen.getByText('Distance fee')).toBeTruthy();
    expect(screen.getByText('$36.00')).toBeTruthy();
    expect(screen.queryByText('Delivery distance')).toBeNull();
    expect(screen.queryByText('Collection distance')).toBeNull();
  });

  it('highlights changed quote lines, including a second change on the same line', () => {
    const price = (value: Quote) => (
      <PriceLines quote={value} pricing={FALLBACK_PRICING} />
    );
    const app = render(price(quote));
    expect(app.container.querySelector('.line-changed')).toBeNull();

    app.rerender(price(repriced));
    const changed = app.container.querySelector('.line-changed');
    expect(changed?.textContent).toContain('Distance');
    expect(changed?.textContent).toContain('$20.00');
    expect(app.container.querySelectorAll('.line-changed')).toHaveLength(1);

    app.rerender(price(quote));
    const next = app.container.querySelector('.line-changed');
    expect(next).not.toBe(changed);
    expect(next?.textContent).toContain('$16.00');
  });
});

describe('balance charge day', () => {
  it('says delivery day for a doorstep quote and pick-up day for self-pickup', () => {
    const doorstep = render(<PriceHeadline quote={quote} reviewMiles={30} />);
    expect(doorstep.container.textContent).toContain(
      '$130 normally charged within one business day after we deliver',
    );
    cleanup();
    const selfPickup: Quote = {
      ...quote,
      lines: [
        ...quote.lines,
        {
          code: 'self_pickup',
          label: 'You pick up',
          amountCents: -1000,
          why: 'Pick-up',
        },
      ],
    };
    const pickup = render(
      <PriceHeadline quote={selfPickup} reviewMiles={30} />,
    );
    expect(pickup.container.textContent).not.toContain('delivery day');
    expect(pickup.container.textContent).toMatch(
      /normally charged within one business day after you pick up your equipment/i,
    );
  });
});

describe('quote errors and retry', () => {
  it('returns specific messages for invalid_location, self_pickup_unavailable and 429', () => {
    expect(quoteErrorMessage('invalid_location', 400)).toContain(
      'pick each one from the list',
    );
    expect(quoteErrorMessage('self_pickup_unavailable', 409)).toContain(
      "Self-pickup isn't available right now",
    );
    expect(quoteErrorMessage('too_many_requests', 429)).toContain(
      'Too many quote requests',
    );
    expect(quoteErrorMessage('', 429)).toContain('Too many quote requests');
  });

  it('renders a Try again button for retryable errors and omits it for out_of_area', () => {
    const onRetry = vi.fn();
    const app = render(
      <PriceError
        errorCode="route_unavailable"
        errorStatus={502}
        onRetry={onRetry}
      />,
    );
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
    expect(onRetry).toHaveBeenCalledTimes(1);

    app.rerender(
      <PriceError
        errorCode="out_of_area"
        errorStatus={400}
        onRetry={onRetry}
      />,
    );
    expect(screen.queryByRole('button', { name: 'Try again' })).toBeNull();
  });
});
