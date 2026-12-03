import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/preact';
import { useState } from 'preact/hooks';
import {
  BookingForm,
  BookingSubmit,
  IDLE_SUBMIT,
} from '../storefront/BookingForm';
import type { Draft } from '../storefront/BookingForm';
import { Landing } from '../storefront/Landing';
import { resetTracking, type Quote } from '../api';
import { FALLBACK_PRICING, TERMS_VERSION } from '../storefront/pricing';
import { resetSource } from '../source';

// The founder's copy, filled in. Hoisted so a test can drop the photo before rendering.
const content = vi.hoisted(() => ({
  SITE_CONTENT: {
    bookingPhone: '513-555-0100',
    damagePolicy: 'D',
    lateFeePolicy: 'L',
    owner: { name: 'Sam', intro: 'Hi', photoSrc: '/x.jpg' } as {
      name: string;
      intro: string;
      photoSrc?: string;
    },
  },
}));
vi.mock('./siteContent', () => content);

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status });

const QUOTE: Quote = {
  lines: [],
  trips: [],
  subtotalCents: 15700,
  taxCents: 0,
  totalCents: 15700,
  depositCents: 2500,
  dueLaterCents: 13200,
  needsReview: false,
  pricingModel: 'visit-zones',
  pricingVersion: 'v1',
};

const READY: Draft = {
  contact: {
    name: 'Pat Lee',
    phone: '(513) 555-0142',
    email: 'pat@example.com',
    notes: '',
  },
  agreedVersion: TERMS_VERSION,
  verifiedPhone: { holdId: 'h1', phone: '5135550142' },
};

function Form() {
  const [state, setState] = useState(IDLE_SUBMIT);
  const [draft, setDraft] = useState(READY);
  return (
    <>
      <BookingForm
        formId="booking-form"
        draft={draft}
        onDraft={setDraft}
        onSubmitState={setState}
        request={{
          holdId: 'h1',
          plan: '1w',
          selfReturn: false,
          addOns: { bigTotes: 1, smallTotes: 0, dollies: 0 },
          dropoff: { placeId: 'd1' },
          pickup: { placeId: 'p1' },
          dropoffDate: '2026-12-05',
          dropoffWindow: 'sat-am',
          pickupDate: '2026-12-12',
          pickupWindow: 'sat-pm',
        }}
        summary="Delivery Sat Dec 5, 8–11 AM · Collection Sat Dec 12, 1–4 PM"
        quote={QUOTE}
        depositCents={2500}
        termsVersion={TERMS_VERSION}
        onRedirect={() => {}}
        onHoldLost={() => {}}
      />
      <BookingSubmit formId="booking-form" quote={QUOTE} state={state} />
    </>
  );
}

afterEach(() => {
  cleanup();
  resetTracking();
  resetSource();
  content.SITE_CONTENT.owner = { name: 'Sam', intro: 'Hi', photoSrc: '/x.jpg' };
  vi.unstubAllGlobals();
});

describe('landing with published content', () => {
  it('shows the signup only when the storefront confirms party rentals are unavailable', () => {
    const view = render(<Landing pricing={FALLBACK_PRICING} />);
    expect(
      screen.queryByRole('button', { name: 'Join the waitlist' }),
    ).toBeNull();
    view.rerender(<Landing pricing={FALLBACK_PRICING} showWaitlist />);
    expect(
      screen.getByRole('button', { name: 'Join the waitlist' }),
    ).toBeTruthy();
  });

  it('shows the damage answer and the late-fee suffix', () => {
    render(<Landing pricing={FALLBACK_PRICING} />);
    expect(
      screen.getByText('How much are delivery and collection?'),
    ).toBeTruthy();
    expect(screen.getByText('What if a tote is damaged or lost?')).toBeTruthy();
    expect(screen.getByText('D')).toBeTruthy();
    expect(
      screen.getByText(
        'Contact Daywagon before your return date to ask for extra days. We’ll check availability and confirm the price before you decide. L',
      ),
    ).toBeTruthy();
  });

  it('shows the owner heading, name, intro and photo', () => {
    render(<Landing pricing={FALLBACK_PRICING} />);
    expect(
      screen.getByRole('heading', { name: 'Local and owner-run in Amelia' }),
    ).toBeTruthy();
    expect(screen.getByText('Sam')).toBeTruthy();
    expect(screen.getByText('Hi')).toBeTruthy();
    const img = document.querySelector('.owner img')!;
    expect(img.getAttribute('src')).toBe('/x.jpg');
  });

  it('shows the owner block without a photo', () => {
    content.SITE_CONTENT.owner = { name: 'Sam', intro: 'Hi' };
    render(<Landing pricing={FALLBACK_PRICING} />);
    expect(
      screen.getByRole('heading', { name: 'Local and owner-run in Amelia' }),
    ).toBeTruthy();
    expect(screen.getByText('Sam')).toBeTruthy();
    expect(document.querySelector('.owner img')).toBeNull();
  });
});

describe('booking form with a published phone number', () => {
  it('tells the customer to text it when payments are unavailable', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn((url: string) =>
        Promise.resolve(
          url === '/api/bookings'
            ? json({ error: 'payments_unavailable' }, 503)
            : new Response(null, { status: 204 }),
        ),
      ),
    );
    render(<Form />);
    fireEvent.click(screen.getByRole('button', { name: /Pay \$25 deposit/ }));
    expect((await screen.findByRole('alert')).textContent).toBe(
      'Online booking opens soon. Text us at 513-555-0100 to book.',
    );
    await waitFor(() =>
      expect(
        screen
          .getByRole('button', { name: /Pay \$25 deposit/ })
          .hasAttribute('disabled'),
      ).toBe(false),
    );
  });
});
