import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/preact';
import { useState } from 'preact/hooks';
import { DatePicker, useDateSelection } from './DatePicker';
import {
  BookingForm,
  BookingSubmit,
  EMPTY_DRAFT,
  IDLE_SUBMIT,
  normalizePhone,
  validate,
  type Draft,
} from './BookingForm';
import { resetTracking, type Quote } from '../api';
import { TERMS_VERSION } from './pricing';
import { resetSource } from '../source';
import { clearSubmission } from './submission';

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status });

const ADD_ONS = { bigTotes: 1, smallTotes: 0, dollies: 0 };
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

// Dec 3 to Dec 27; only Saturdays have windows.
const DAYS = Array.from({ length: 25 }, (_, i) => {
  const date = `2026-12-${String(3 + i).padStart(2, '0')}`;
  const sat = new Date(`${date}T12:00:00Z`).getUTCDay() === 6;
  return {
    date,
    windows: sat
      ? [
          { id: 'sat-am', label: 'Sat 8–11 AM' },
          { id: 'sat-pm', label: 'Sat 1–4 PM' },
        ]
      : [],
    available: sat,
    fits: true,
    pickupFits: true,
    returnWindows: [
      { id: 'return-1000', label: '10–10:30 am', available: true },
    ],
  };
});

interface StubVerify {
  sendCode?: (
    url: string,
    body: { phone: string },
  ) => Response | Promise<Response>;
  verifyCode?: (
    url: string,
    body: { phone: string; challengeId: string; code: string },
  ) => Response | Promise<Response>;
}

function stub(
  booking: () => Response | Promise<Response> = () =>
    json({ bookingId: 'b1', checkoutUrl: 'https://pay.example/s' }, 201),
  verify: StubVerify = {},
) {
  let challengeN = 0;
  const f = vi.fn((url: string, init?: RequestInit) => {
    if (url.startsWith('/api/availability'))
      return Promise.resolve(json({ days: DAYS }));
    if (url.startsWith('/api/holds/') && init?.method === 'DELETE')
      return Promise.resolve(new Response(null, { status: 204 }));
    if (url === '/api/holds')
      return Promise.resolve(
        json({ holdId: 'h1', expiresAt: '2026-12-01T15:42:00Z' }, 201),
      );
    if (url.startsWith('/api/bookings/holds/') && url.endsWith('/send-code')) {
      const body = JSON.parse(String(init?.body)) as { phone: string };
      if (verify.sendCode) return Promise.resolve(verify.sendCode(url, body));
      return Promise.resolve(
        json(
          {
            challengeId: `ch-${++challengeN}`,
            expiresIn: 600,
            resendAfter: 30,
          },
          202,
        ),
      );
    }
    if (
      url.startsWith('/api/bookings/holds/') &&
      url.endsWith('/verify-code')
    ) {
      const body = JSON.parse(String(init?.body)) as {
        phone: string;
        challengeId: string;
        code: string;
      };
      if (verify.verifyCode)
        return Promise.resolve(verify.verifyCode(url, body));
      return Promise.resolve(new Response(null, { status: 204 }));
    }
    if (url === '/api/bookings') return Promise.resolve(booking());
    if (url === '/api/events')
      return Promise.resolve(new Response(null, { status: 204 }));
    return Promise.reject(new Error(`unexpected ${url}`));
  });
  vi.stubGlobal('fetch', f);
  return f;
}

const bookingBodies = (f: ReturnType<typeof stub>) =>
  f.mock.calls
    .filter(([u]) => u === '/api/bookings')
    .map(([, init]) => JSON.parse(init!.body as string));
const releaseCalls = (f: ReturnType<typeof stub>) =>
  f.mock.calls.filter(([, init]) => init?.method === 'DELETE');

const assign = vi.fn();
const UUID_V4 =
  /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;

// The quote page's steps 2 and 3 in miniature: the date selection with its hold button, then, once the dates are
// held, the booking form with its pay button outside the form, as in the sticky bar.
function Flow(props: {
  quote: Quote;
  selfReturn: boolean;
  selfPickup?: boolean;
  termsVersion: string;
  isCurrentStep?: () => boolean;
}) {
  const sel = useDateSelection({
    plan: '1w',
    planDays: 7,
    selfReturn: props.selfReturn,
    addOns: ADD_ONS,
    active: true,
    resetKey: '',
  });
  const [state, setState] = useState(IDLE_SUBMIT);
  const [draft, setDraft] = useState(EMPTY_DRAFT);
  const d = sel.drop;
  const p = sel.pick;
  return (
    <>
      {sel.hold && d && p ? (
        <>
          <BookingForm
            formId="booking-form"
            draft={draft}
            onDraft={setDraft}
            onSubmitState={setState}
            request={{
              holdId: sel.hold.id,
              plan: '1w',
              selfReturn: props.selfReturn,
              addOns: ADD_ONS,
              ...(props.selfPickup
                ? { selfPickup: true }
                : { dropoff: { placeId: 'd1' } }),
              ...(props.selfReturn ? {} : { pickup: { placeId: 'p1' } }),
              dropoffDate: d.date,
              dropoffWindow: d.windowId,
              pickupDate: p.date,
              pickupWindow: p.windowId,
            }}
            summary={sel.summary}
            holdExpiresAt={sel.hold.expiresAt}
            handoffAddresses={[
              { label: 'Delivery address', address: '1 Main St' },
              ...(!props.selfReturn
                ? [{ label: 'Collection address', address: '2 Elm St' }]
                : []),
            ]}
            quote={props.quote}
            depositCents={2500}
            termsVersion={props.termsVersion}
            onRedirect={sel.keepForCheckout}
            onHoldLost={sel.holdLost}
            isCurrentStep={props.isCurrentStep}
          />
          <BookingSubmit
            formId="booking-form"
            quote={props.quote}
            state={state}
          />
        </>
      ) : (
        <>
          <DatePicker sel={sel} />
          <button
            type="button"
            disabled={!sel.canHold}
            onClick={() => void sel.submit()}
          >
            Hold these dates
          </button>
        </>
      )}
    </>
  );
}

async function openForm(
  over: {
    quote?: Quote;
    selfReturn?: boolean;
    selfPickup?: boolean;
    termsVersion?: string;
    isCurrentStep?: () => boolean;
  } = {},
) {
  const view = render(
    <Flow
      quote={over.quote ?? QUOTE}
      selfReturn={over.selfReturn ?? false}
      selfPickup={over.selfPickup}
      termsVersion={over.termsVersion ?? TERMS_VERSION}
      isCurrentStep={over.isCurrentStep}
    />,
  );
  fireEvent.click(
    await screen.findByRole('button', { name: /Saturday, December 5$/ }),
  );
  fireEvent.click(
    screen.getByRole('button', { name: 'Delivery Sat Dec 5, 8–11 AM' }),
  );
  fireEvent.click(
    screen.getByRole('button', { name: /Saturday, December 12$/ }),
  );
  if (!over.selfReturn)
    fireEvent.click(
      screen.getByRole('button', { name: 'Collection Sat Dec 12, 1–4 PM' }),
    );
  fireEvent.click(screen.getByRole('button', { name: 'Hold these dates' }));
  await screen.findByRole('form', { name: 'Booking details' });
  return view;
}

const type = (label: string | RegExp, value: string) =>
  fireEvent.input(screen.getByLabelText(label), { target: { value } });
function fill() {
  type('Full name', ' Pat Lee ');
  type('Mobile phone', '(513) 555-0142');
  type('Email', 'pat@example.com');
  agree();
}
async function verifyPhone(code = '123456') {
  fireEvent.click(screen.getByRole('button', { name: 'Text me a code' }));
  const input = await screen.findByLabelText('One-time code');
  fireEvent.input(input, { target: { value: code } });
  fireEvent.click(screen.getByRole('button', { name: 'Verify code' }));
  await screen.findByText('Phone number verified for this hold.');
}
async function fillAndVerify(code = '123456') {
  fill();
  await verifyPhone(code);
}
const agree = () => fireEvent.click(screen.getByLabelText(AGREE));
const AGREE = 'I agree to the rental terms';
const payButton = () =>
  screen.getByRole('button', { name: /Pay \$25 deposit/ });
const pay = () => fireEvent.click(payButton());

// The stubbed hold expires at 15:42Z, so pin the clock before it.
function pinClock() {
  vi.useFakeTimers({ toFake: ['Date'] });
  vi.setSystemTime(new Date('2026-12-01T15:12:00Z'));
}

afterEach(async () => {
  cleanup();
  resetTracking();
  resetSource();
  sessionStorage.clear();
  clearSubmission();
  vi.useRealTimers();
  // unmount releases run on a later tick; let them land on this test's stub, not the next one's
  await new Promise((r) => setTimeout(r, 50));
  assign.mockReset();
  vi.unstubAllGlobals();
});

function stubLocation() {
  vi.stubGlobal('location', { ...window.location, assign });
}

describe('validate', () => {
  const ok = { name: 'Pat', phone: '5135550142', email: 'a@b.co', notes: '' };
  it('accepts a good contact, a leading 1 and formatting', () => {
    expect(validate(ok)).toEqual({});
    expect(validate({ ...ok, phone: '+1 (513) 555-0142' })).toEqual({});
  });
  it('rejects each bad field', () => {
    expect(validate({ ...ok, name: '  ' }).name).toBeTruthy();
    expect(validate({ ...ok, name: 'x'.repeat(81) }).name).toBeTruthy();
    expect(validate({ ...ok, phone: '555-0142' }).phone).toBeTruthy();
    expect(validate({ ...ok, phone: '25135550142' }).phone).toBeTruthy();
    expect(validate({ ...ok, email: 'pat@example' }).email).toBeTruthy();
    expect(validate({ ...ok, email: 'pat example@x.com' }).email).toBeTruthy();
    expect(validate({ ...ok, notes: 'x'.repeat(501) }).notes).toBeTruthy();
    expect(validate({ ...ok, notes: 'x'.repeat(500) })).toEqual({});
  });
});

describe('booking form', () => {
  it('shows labelled fields, a summary and who handles checkout', async () => {
    pinClock();
    stub();
    await openForm();
    expect(
      screen.getByLabelText('Full name').getAttribute('autocomplete'),
    ).toBe('name');
    expect(
      screen.getByLabelText('Mobile phone').getAttribute('autocomplete'),
    ).toBe('tel');
    expect(screen.getByLabelText('Email').getAttribute('autocomplete')).toBe(
      'email',
    );
    expect(screen.getByLabelText(/Notes/)).toBeTruthy();
    expect(
      screen.getByLabelText(/Notes/).getAttribute('aria-describedby'),
    ).toBe('bf-notes-help');
    expect(
      screen.getByRole<HTMLButtonElement>('button', { name: 'Text me a code' })
        .disabled,
    ).toBe(true);
    const order = screen.getByRole('region', { name: 'Order summary' });
    expect(order.textContent).toContain('Delivery address1 Main St');
    expect(order.textContent).toContain('Collection address2 Elm St');
    expect(order.textContent).toContain('Dates held until');
    expect(
      screen
        .getByRole('group', { name: 'Contact details' })
        .contains(screen.getByLabelText('Email')),
    ).toBe(true);

    expect(
      screen.getAllByText(
        /Delivery Sat Dec 5, 8–11 AM · Collection Sat Dec 12, 1–4 PM/,
      ).length,
    ).toBe(1);
    expect(screen.getByText('$157.00')).toBeTruthy();
    expect(screen.getByText('$25.00')).toBeTruthy();
    expect(screen.getByText(/Stripe securely takes your deposit/)).toBeTruthy();
  });

  it('shows the balance and when it is charged on the pay step', async () => {
    stub();
    await openForm();
    expect(
      screen.getByText(
        /authorize Daywagon to charge the remaining \$132\.00 to this card within one business day after we deliver/,
      ),
    ).toBeTruthy();
  });

  it('says pick-up day, never delivery, for a self-pickup quote', async () => {
    stub();
    await openForm({ selfPickup: true });
    expect(
      screen.getByText(
        /authorize Daywagon to charge the remaining \$132\.00 to this card within one business day after you pick up your equipment/,
      ),
    ).toBeTruthy();
    expect(screen.queryByText(/charged to this card on delivery/)).toBeNull();
  });

  it('shows inline errors and does not post an invalid form', async () => {
    const f = stub();
    await openForm();
    pay();
    expect(screen.getByText('Enter your name.')).toBeTruthy();
    expect(screen.getByText('Enter a 10-digit US phone number.')).toBeTruthy();
    expect(screen.getByText('Enter a valid email address.')).toBeTruthy();
    expect(
      screen.getByLabelText('Full name').getAttribute('aria-invalid'),
    ).toBe('true');
    expect(bookingBodies(f)).toHaveLength(0);
  });

  it('moves focus to the first invalid field, then to the terms box once the fields are valid', async () => {
    stub();
    await openForm();
    pay();
    expect(document.activeElement).toBe(screen.getByLabelText('Full name'));
    fireEvent.input(screen.getByLabelText('Full name'), {
      target: { value: 'Ada Lovelace' },
    });
    pay();
    expect(document.activeElement).toBe(screen.getByLabelText('Email'));
    fireEvent.input(screen.getByLabelText('Email'), {
      target: { value: 'ada@example.com' },
    });
    pay();
    expect(document.activeElement).toBe(screen.getByLabelText('Mobile phone'));
    fireEvent.input(screen.getByLabelText('Mobile phone'), {
      target: { value: '5135550100' },
    });
    pay();
    expect(document.activeElement).toBe(
      screen.getByRole('checkbox', { name: /rental terms/ }),
    );
  });

  it('links the terms in a new tab and blocks Pay until the box is ticked', async () => {
    const f = stub();
    await openForm();
    const link = screen.getByRole('link', { name: 'rental terms' });
    expect(link.getAttribute('href')).toBe(
      `/?page=terms&version=${TERMS_VERSION}`,
    );
    expect(link.getAttribute('target')).toBe('_blank');
    type('Full name', 'Pat Lee');
    type('Mobile phone', '(513) 555-0142');
    type('Email', 'pat@example.com');
    pay();
    expect((await screen.findByRole('alert')).textContent).toBe(
      'Check the box to agree to the rental terms.',
    );
    expect(screen.getByLabelText(AGREE).getAttribute('aria-invalid')).toBe(
      'true',
    );
    expect(bookingBodies(f)).toHaveLength(0);
    agree();
    expect(screen.queryByRole('alert')).toBeNull();
  });

  it('blocks checkout when pricing requires a different terms document', async () => {
    const f = stub();
    await openForm({ termsVersion: 'next-version' });
    fill();
    expect(screen.getByRole('alert').textContent).toContain('Reload this page');
    expect((screen.getByLabelText(AGREE) as HTMLInputElement).disabled).toBe(
      true,
    );
    pay();
    expect(bookingBodies(f)).toHaveLength(0);
  });

  it('on 409 terms_changed clears consent and blocks retries until reload', async () => {
    stubLocation();
    const f = stub(() => json({ error: 'terms_changed' }, 409));
    await openForm();
    await fillAndVerify();
    pay();
    expect((await screen.findByRole('alert')).textContent).toBe(
      'Our rental terms have changed. Reload this page and review the current terms before booking.',
    );
    expect((screen.getByLabelText(AGREE) as HTMLInputElement).checked).toBe(
      false,
    );
    expect(assign).not.toHaveBeenCalled();
    agree();
    pay();
    expect(bookingBodies(f)).toHaveLength(1);
    expect(assign).not.toHaveBeenCalled();
  });

  it('shows the revised tax total and requires fresh consent before checkout', async () => {
    stubLocation();
    const quote = { ...QUOTE, tax: { source: 'fixture' } };
    const revised = {
      ...quote,
      totalCents: quote.totalCents + 123,
      dueLaterCents: quote.dueLaterCents + 123,
    };
    let attempt = 0;
    const f = stub(() => {
      attempt++;
      return attempt === 1
        ? json({ error: 'total_changed', quote: revised }, 409)
        : json({ bookingId: 'b1', checkoutUrl: 'https://pay.example/s' }, 201);
    });
    await openForm({ quote });
    await fillAndVerify();
    pay();
    expect((await screen.findByRole('alert')).textContent).toContain(
      'Your total changed',
    );
    expect(bookingBodies(f)[0]).toMatchObject({
      acceptedTotalCents: quote.totalCents,
    });
    expect((screen.getByLabelText(AGREE) as HTMLInputElement).checked).toBe(
      false,
    );
    await waitFor(() =>
      expect((payButton() as HTMLButtonElement).disabled).toBe(false),
    );
    pay();
    expect(bookingBodies(f)).toHaveLength(1);
    agree();
    pay();
    await waitFor(() =>
      expect(assign).toHaveBeenCalledWith('https://pay.example/s'),
    );
    expect(bookingBodies(f)[1]).toMatchObject({
      acceptedTotalCents: revised.totalCents,
    });
    expect(bookingBodies(f)[1].submissionId).not.toBe(
      bookingBodies(f)[0].submissionId,
    );
  });

  it('posts the booking with place ids and dates, then redirects without releasing the hold', async () => {
    stubLocation();
    pinClock();
    const f = stub();
    const { unmount } = await openForm();
    await fillAndVerify();
    type(/Notes/, 'Gate code 42');
    pay();
    await waitFor(() =>
      expect(assign).toHaveBeenCalledWith('https://pay.example/s'),
    );
    expect(bookingBodies(f)).toEqual([
      {
        submissionId: expect.stringMatching(UUID_V4),
        holdId: 'h1',
        plan: '1w',
        selfReturn: false,
        addOns: ADD_ONS,
        dropoff: { placeId: 'd1' },
        pickup: { placeId: 'p1' },
        contact: {
          name: 'Pat Lee',
          phone: '(513) 555-0142',
          email: 'pat@example.com',
        },
        notes: 'Gate code 42',
        dropoffDate: '2026-12-05',
        dropoffWindow: 'sat-am',
        pickupDate: '2026-12-12',
        pickupWindow: 'sat-pm',
        agreedTerms: true,
        termsVersion: TERMS_VERSION,
      },
    ]);
    // the picker going away during navigation must not give the stock back
    unmount();
    await new Promise((r) => setTimeout(r, 50));
    expect(releaseCalls(f)).toHaveLength(0);
  });

  it('has a honeypot that is out of the tab order and hidden from assistive tech', async () => {
    stub();
    await openForm();
    const input = screen.getByLabelText('Leave this empty');
    expect(input.getAttribute('name')).toBe('rb_extra');
    expect(input.getAttribute('tabindex')).toBe('-1');
    expect(input.getAttribute('autocomplete')).toBe('off');
    expect(input.closest('[aria-hidden="true"]')).toBeTruthy();
  });

  it('sends the honeypot only when something is typed in it', async () => {
    stubLocation();
    pinClock();
    const f = stub();
    await openForm();
    await fillAndVerify();
    type('Leave this empty', 'spam.example');
    pay();
    await waitFor(() => expect(bookingBodies(f)).toHaveLength(1));
    expect(bookingBodies(f)[0].website).toBe('spam.example');
  });

  it('omits pickup and notes on self-return', async () => {
    stubLocation();
    const f = stub();
    await openForm({ selfReturn: true });
    await fillAndVerify();
    pay();
    await waitFor(() => expect(assign).toHaveBeenCalled());
    const body = bookingBodies(f)[0];
    expect(body.pickup).toBeUndefined();
    expect(body.notes).toBeUndefined();
    expect(body.selfReturn).toBe(true);
  });

  it('reads "Save card, we\'ll confirm" for a review quote', async () => {
    stub();
    await openForm({ quote: { ...QUOTE, needsReview: true } });
    expect(
      screen.getByRole('button', { name: "Save card, we'll confirm" }),
    ).toBeTruthy();
    expect(screen.queryByRole('button', { name: /Pay \$25/ })).toBeNull();
    expect(
      screen.getByRole('region', { name: 'Order summary' }).textContent,
    ).toMatch(/Due today\$0\.00.*Deposit if approved\$25\.00/);
  });

  const failWith = (status: number, error: string) => () =>
    json({ error }, status);

  it.each([
    [409, 'hold_expired', 'Your hold ran out. Pick your dates again.'],
    [409, 'hold_mismatch', 'Your selection changed. Pick your dates again.'],
    [
      409,
      'date_blocked',
      'Those dates are no longer available. Pick another day.',
    ],
  ])(
    'on %i %s sends the customer back to pick dates',
    async (status, code, text) => {
      const f = stub(failWith(status, code));
      await openForm();
      await fillAndVerify();
      pay();
      expect((await screen.findAllByText(text)).length).toBeGreaterThan(0);
      expect(screen.queryByLabelText('Full name')).toBeNull();
      expect(
        screen.getByRole('button', { name: 'Hold these dates' }),
      ).toBeTruthy();
      await waitFor(() => expect(releaseCalls(f)).toHaveLength(1));
    },
  );

  it.each([
    [
      400,
      'invalid_contact',
      'Check your name, phone and email, then try again.',
    ],
    [503, 'payments_unavailable', 'Online booking opens soon.'],
    [502, 'payments_unavailable', 'Online booking opens soon.'],
    [500, '', "We couldn't start checkout. Try again in a moment."],
    [
      503,
      'hold_unavailable',
      "We couldn't start checkout. Try again in a moment.",
    ],
    [
      503,
      'booking_unavailable',
      "We couldn't start checkout. Try again in a moment.",
    ],
    [
      400,
      'invalid_location',
      "We couldn't start checkout. Try again in a moment.",
    ],
  ])(
    'on %i %s shows a message and lets the customer retry',
    async (status, code, text) => {
      stubLocation();
      stub(failWith(status, code));
      await openForm();
      await fillAndVerify();
      pay();
      expect((await screen.findByRole('alert')).textContent).toBe(text);
      expect(assign).not.toHaveBeenCalled();
      // the bar's button follows the form's state a render later
      await waitFor(() =>
        expect(
          screen
            .getByRole('button', { name: /Pay \$25 deposit/ })
            .hasAttribute('disabled'),
        ).toBe(false),
      );
    },
  );

  it('shows the retry message and re-enables the button when the network fails', async () => {
    stubLocation();
    stub(() => Promise.reject(new TypeError('Failed to fetch')));
    await openForm();
    await fillAndVerify();
    pay();
    expect((await screen.findByRole('alert')).textContent).toBe(
      "We couldn't start checkout. Try again in a moment.",
    );
    expect(assign).not.toHaveBeenCalled();
    await waitFor(() =>
      expect(
        screen
          .getByRole('button', { name: /Pay \$25 deposit/ })
          .hasAttribute('disabled'),
      ).toBe(false),
    );
  });

  it('keeps one submission id across retries of the same request, and starts a new one when it changes', async () => {
    stubLocation();
    let fail = true;
    const f = stub(() =>
      fail
        ? json({ error: 'payments_unavailable' }, 502)
        : json({ bookingId: 'b1', checkoutUrl: 'https://pay.example/s' }, 200),
    );
    await openForm();
    await fillAndVerify();
    pay();
    await screen.findByRole('alert');
    // The same request again: the lost-answer retry keeps its id.
    await waitFor(() =>
      expect(payButton().hasAttribute('disabled')).toBe(false),
    );
    pay();
    await waitFor(() => expect(bookingBodies(f)).toHaveLength(2));
    await waitFor(() =>
      expect(payButton().hasAttribute('disabled')).toBe(false),
    );
    const [a, b] = bookingBodies(f);
    expect(a.submissionId).toMatch(UUID_V4);
    expect(b.submissionId).toBe(a.submissionId);
    // A changed phone requires verifying again, and then starts a new attempt.
    type(/Mobile phone/, '(513) 555-0199');
    await verifyPhone('654321');
    fail = false;
    pay();
    await waitFor(() => expect(assign).toHaveBeenCalled());
    const sent = bookingBodies(f);
    expect(sent).toHaveLength(3);
    expect(sent[2].submissionId).toMatch(UUID_V4);
    expect(sent[2].submissionId).not.toBe(a.submissionId);
  });

  it('keeps only the id and a digest in sessionStorage, never the contact', async () => {
    stubLocation();
    stub(() => json({ error: 'payments_unavailable' }, 502));
    await openForm();
    await fillAndVerify();
    type(/Notes/, 'Gate code 4417');
    pay();
    await screen.findByRole('alert');
    const raw = sessionStorage.getItem('readyborrow.submission') ?? '';
    expect(Object.keys(JSON.parse(raw)).sort()).toEqual(['digest', 'id']);
    for (const secret of [
      'Pat',
      'Lee',
      '5135550142',
      '555',
      'example.com',
      'Gate',
      '4417',
    ])
      expect(raw).not.toContain(secret);
  });

  it('keeps the submission id when only the formatting of the contact changes', async () => {
    stubLocation();
    const f = stub(() => json({ error: 'payments_unavailable' }, 502));
    await openForm();
    await fillAndVerify();
    pay();
    await screen.findByRole('alert');
    await waitFor(() =>
      expect(payButton().hasAttribute('disabled')).toBe(false),
    );
    type('Full name', 'Pat Lee');
    type('Mobile phone', '1 513-555-0142');
    type('Email', ' PAT@Example.com ');
    pay();
    await waitFor(() => expect(bookingBodies(f)).toHaveLength(2));
    const [a, b] = bookingBodies(f);
    expect(b.submissionId).toBe(a.submissionId);
  });

  it('keeps the submission id when sessionStorage is unavailable', async () => {
    stubLocation();
    const f = stub(() => json({ error: 'payments_unavailable' }, 502));
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
      throw new Error('blocked');
    });
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new Error('blocked');
    });
    try {
      await openForm();
      await fillAndVerify();
      pay();
      await screen.findByRole('alert');
      await waitFor(() =>
        expect(payButton().hasAttribute('disabled')).toBe(false),
      );
      pay();
      await waitFor(() => expect(bookingBodies(f)).toHaveLength(2));
      const [a, b] = bookingBodies(f);
      expect(a.submissionId).toMatch(UUID_V4);
      expect(b.submissionId).toBe(a.submissionId);
    } finally {
      vi.restoreAllMocks();
    }
  });

  it('re-sends the original attempt on "Retry original checkout" after the contact was edited', async () => {
    stubLocation();
    const answers = [
      () => json({ error: 'payments_unavailable' }, 502),
      () => json({ error: 'hold_in_use' }, 409),
      () =>
        json({ bookingId: 'b1', checkoutUrl: 'https://pay.example/s' }, 200),
    ];
    const f = stub(() => answers.shift()!());
    await openForm();
    await fillAndVerify();
    pay();
    await screen.findByRole('alert');
    await waitFor(() =>
      expect(payButton().hasAttribute('disabled')).toBe(false),
    );
    // Details changed, and the server answers that the first attempt still holds the dates.
    type('Full name', 'Sam Roe');
    pay();
    await waitFor(() => expect(bookingBodies(f)).toHaveLength(2));
    const [first, changed] = bookingBodies(f);
    expect(changed.submissionId).not.toBe(first.submissionId);
    await waitFor(() =>
      expect(payButton().hasAttribute('disabled')).toBe(false),
    );
    fireEvent.click(
      screen.getByRole('button', { name: 'Retry original checkout' }),
    );
    await waitFor(() =>
      expect(assign).toHaveBeenCalledWith('https://pay.example/s'),
    );
    const sent = bookingBodies(f);
    expect(sent[2].submissionId).toBe(first.submissionId);
    expect(sent[2].contact).toEqual(first.contact);
  });

  it('holds changed details off while the original may be open, without losing the form', async () => {
    stubLocation();
    let inUse = false;
    const f = stub(() =>
      inUse
        ? json({ error: 'hold_in_use' }, 409)
        : json({ error: 'payments_unavailable' }, 502),
    );
    await openForm();
    await fillAndVerify();
    pay();
    await screen.findByRole('alert');
    await waitFor(() =>
      expect(payButton().hasAttribute('disabled')).toBe(false),
    );
    type('Full name', 'Sam Roe');
    inUse = true;
    pay();
    await waitFor(() => expect(bookingBodies(f)).toHaveLength(2));
    expect((await screen.findByRole('alert')).textContent).toMatch(
      /first checkout attempt may still be open/,
    );
    expect(screen.getByRole('form', { name: 'Booking details' })).toBeTruthy();
    expect(
      screen.getByRole('button', { name: 'Retry original checkout' }),
    ).toBeTruthy();
    // The original's own answer ends the attempt for good.
    fireEvent.click(
      screen.getByRole('button', { name: 'Retry original checkout' }),
    );
    await waitFor(() => expect(bookingBodies(f)).toHaveLength(3));
    await waitFor(() =>
      expect(sessionStorage.getItem('readyborrow.submission')).toBeNull(),
    );
  });

  it('starts a new attempt after the hold was lost (409 hold_in_use)', async () => {
    stubLocation();
    const f = stub(() => json({ error: 'hold_in_use' }, 409));
    await openForm();
    await fillAndVerify();
    pay();
    await waitFor(() => expect(bookingBodies(f)).toHaveLength(1));
    await waitFor(() =>
      expect(sessionStorage.getItem('readyborrow.submission')).toBeNull(),
    );
  });

  it('keeps the button disabled after success, while the page leaves for checkout', async () => {
    stubLocation();
    stub();
    await openForm();
    await fillAndVerify();
    pay();
    await waitFor(() => expect(assign).toHaveBeenCalled());
    expect(
      screen
        .getByRole('button', { name: 'Starting checkout…' })
        .hasAttribute('disabled'),
    ).toBe(true);
  });

  it('sends nothing when submitted after the step has been left', async () => {
    stubLocation();
    const f = stub();
    await openForm({ isCurrentStep: () => false });
    fill();
    pay();
    await act(async () => {});
    expect(bookingBodies(f)).toHaveLength(0);
    expect(assign).not.toHaveBeenCalled();
  });

  it('shows no failure and stays on "Starting checkout…" when the step is left during a failing request', async () => {
    stubLocation();
    let current = true;
    let fail!: () => void;
    stub(
      () =>
        new Promise<Response>((resolve) => {
          fail = () => resolve(json({ error: 'payments_unavailable' }, 503));
        }),
    );
    await openForm({ isCurrentStep: () => current });
    await fillAndVerify();
    pay();
    await screen.findByRole('button', { name: 'Starting checkout…' });
    current = false;
    await act(async () => fail());
    expect(screen.queryByRole('alert')).toBeNull();
    expect(
      screen
        .getByRole('button', { name: 'Starting checkout…' })
        .hasAttribute('disabled'),
    ).toBe(true);
    expect(assign).not.toHaveBeenCalled();
  });

  const pageshow = (persisted: boolean) =>
    act(() => {
      window.dispatchEvent(Object.assign(new Event('pageshow'), { persisted }));
    });

  it('works again when the browser restores the page from its back-forward cache', async () => {
    stubLocation();
    const f = stub();
    const { unmount } = await openForm();
    await fillAndVerify();
    pay();
    await waitFor(() => expect(assign).toHaveBeenCalled());

    // A pageshow that is not a restore changes nothing.
    pageshow(false);
    expect(
      screen
        .getByRole('button', { name: 'Starting checkout…' })
        .hasAttribute('disabled'),
    ).toBe(true);

    pageshow(true);
    expect(
      screen
        .getByRole('button', { name: /Pay \$25 deposit/ })
        .hasAttribute('disabled'),
    ).toBe(false);
    // The picker no longer keeps the hold for a booking that is on its way, so leaving releases it again.
    unmount();
    await waitFor(() => expect(releaseCalls(f)).toHaveLength(1));
  });
});

describe('booking phone verification', () => {
  it('normalizes formatted US phone numbers', () => {
    expect(normalizePhone('(513) 555-0142')).toBe('5135550142');
    expect(normalizePhone('+1 513-555-0142')).toBe('5135550142');
    expect(normalizePhone('555-0142')).toBeNull();
    expect(normalizePhone('25135550142')).toBeNull();
  });

  it('shows SMS consent disclosure with Terms, Privacy and help links, and blocks payment or review until verified', async () => {
    stubLocation();
    for (const needsReview of [false, true]) {
      const f = stub();
      await openForm({ quote: { ...QUOTE, needsReview } });
      fill();
      expect(
        screen.getByText(/consent to one automated verification text/),
      ).toBeTruthy();
      expect(
        screen.getByRole('link', { name: 'Terms' }).getAttribute('href'),
      ).toBe('/?page=terms');
      expect(
        screen.getByRole('link', { name: 'Privacy' }).getAttribute('href'),
      ).toBe('/?page=privacy');
      expect(
        screen.getByRole('link', { name: 'Need help?' }).getAttribute('href'),
      ).toBe('/?page=reservation-help');

      const submitBtn = screen.getByRole('button', {
        name: needsReview ? "Save card, we'll confirm" : /Pay \$25 deposit/,
      });
      fireEvent.click(submitBtn);
      expect((await screen.findByRole('alert')).textContent).toBe(
        'Verify your mobile phone number before continuing.',
      );
      expect(document.activeElement).toBe(
        screen.getByRole('button', { name: 'Text me a code' }),
      );
      expect(bookingBodies(f)).toHaveLength(0);
      expect(assign).not.toHaveBeenCalled();

      // Requesting a code without verifying still blocks submission and focuses the code input.
      fireEvent.click(screen.getByRole('button', { name: 'Text me a code' }));
      const codeInput = await screen.findByLabelText('One-time code');
      expect(document.activeElement).toBe(codeInput);
      fireEvent.click(submitBtn);
      expect((await screen.findByRole('alert')).textContent).toBe(
        'Enter and verify the one-time code we texted you before continuing.',
      );
      expect(document.activeElement).toBe(codeInput);
      expect(bookingBodies(f)).toHaveLength(0);

      // Verifying unlocks submission.
      fireEvent.input(codeInput, { target: { value: '123456' } });
      fireEvent.click(screen.getByRole('button', { name: 'Verify code' }));
      await screen.findByText('Phone number verified for this hold.');
      fireEvent.click(submitBtn);
      await waitFor(() => expect(bookingBodies(f)).toHaveLength(1));
      cleanup();
      assign.mockReset();
      clearSubmission();
    }
  });

  it('requires a valid phone before sending a code and focuses Mobile phone', async () => {
    const f = stub();
    await openForm();
    type('Mobile phone', '555-0142');
    fireEvent.click(screen.getByRole('button', { name: 'Text me a code' }));
    expect(screen.getByText('Enter a 10-digit US phone number.')).toBeTruthy();
    expect(document.activeElement).toBe(screen.getByLabelText('Mobile phone'));
    expect(f.mock.calls.filter(([u]) => u.endsWith('/send-code'))).toHaveLength(
      0,
    );
  });

  it('sends normalized phone to hold endpoints, shows dev outbox instructions, handles wrong codes and resend', async () => {
    stubLocation();
    let sends = 0;
    const f = stub(undefined, {
      sendCode: (url, body) => {
        sends++;
        expect(url).toBe('/api/bookings/holds/h1/send-code');
        expect(body).toEqual({ phone: '5135550142' });
        return json(
          {
            challengeId: `c${sends}`,
            expiresIn: 600,
            resendAfter: 0,
            simulated: true,
          },
          202,
        );
      },
      verifyCode: (url, body) => {
        expect(url).toBe('/api/bookings/holds/h1/verify-code');
        if (body.code !== '123456') return json({ error: 'invalid_code' }, 401);
        expect(body).toEqual({
          phone: '5135550142',
          challengeId: 'c2',
          code: '123456',
        });
        return new Response(null, { status: 204 });
      },
    });
    await openForm();
    fill();
    fireEvent.click(screen.getByRole('button', { name: 'Text me a code' }));
    const codeInput = await screen.findByLabelText('One-time code');
    expect(screen.getByText(/private admin SMS outbox/)).toBeTruthy();
    expect(document.activeElement).toBe(codeInput);

    // Wrong code keeps challenge open and shows error.
    fireEvent.input(codeInput, { target: { value: '000000' } });
    fireEvent.click(screen.getByRole('button', { name: 'Verify code' }));
    expect((await screen.findByRole('alert')).textContent).toMatch(
      /code didn’t work/,
    );
    expect(document.activeElement).toBe(codeInput);

    // Resending gets a fresh challenge and clears the error.
    fireEvent.click(screen.getByRole('button', { name: 'Send a new code' }));
    await waitFor(() => expect(sends).toBe(2));
    await waitFor(() => expect((codeInput as HTMLInputElement).value).toBe(''));

    // Enter key submits code verification instead of the booking form.
    fireEvent.input(codeInput, { target: { value: '123456' } });
    fireEvent.keyDown(codeInput, { key: 'Enter' });
    await screen.findByText('Phone number verified for this hold.');
    expect(bookingBodies(f)).toHaveLength(0);

    // Cookies use same-origin credentials on send-code, verify-code and booking create.
    const verifyCall = f.mock.calls.find(([u]) => u.endsWith('/verify-code'))!;
    expect(verifyCall[1]?.credentials).toBe('same-origin');

    pay();
    await waitFor(() => expect(assign).toHaveBeenCalled());
    const createCall = f.mock.calls.find(([u]) => u === '/api/bookings')!;
    expect(createCall[1]?.credentials).toBe('same-origin');
  });

  it('re-requires verification when the normalized phone or hold changes, but keeps it on phone formatting edits', async () => {
    stubLocation();
    const f = stub();
    function Harness({ holdId }: { holdId: string }) {
      const [state, setState] = useState(IDLE_SUBMIT);
      const [draft, setDraft] = useState<Draft>(EMPTY_DRAFT);
      return (
        <>
          <BookingForm
            formId="booking-form"
            draft={draft}
            onDraft={setDraft}
            onSubmitState={setState}
            request={{
              holdId,
              plan: '1w',
              selfReturn: false,
              addOns: ADD_ONS,
              dropoff: { placeId: 'd1' },
              pickup: { placeId: 'p1' },
              dropoffDate: '2026-12-05',
              dropoffWindow: 'sat-am',
              pickupDate: '2026-12-12',
              pickupWindow: 'sat-pm',
            }}
            summary="Delivery Sat Dec 5"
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
    const { rerender } = render(<Harness holdId="h1" />);
    await fillAndVerify();

    // Reformatting the same 10-digit phone keeps verification.
    type('Mobile phone', '+1 513-555-0142');
    expect(
      screen.getByText('Phone number verified for this hold.'),
    ).toBeTruthy();

    // Changing to a different normalized phone invalidates verification.
    type('Mobile phone', '(513) 555-0199');
    expect(
      screen.queryByText('Phone number verified for this hold.'),
    ).toBeNull();
    pay();
    expect((await screen.findByRole('alert')).textContent).toBe(
      'Verify your mobile phone number before continuing.',
    );
    expect(bookingBodies(f)).toHaveLength(0);

    // Re-verifying the new phone works, then changing holdId invalidates it again.
    await verifyPhone('654321');
    rerender(<Harness holdId="h2" />);
    expect(
      screen.queryByText('Phone number verified for this hold.'),
    ).toBeNull();
    pay();
    expect((await screen.findByRole('alert')).textContent).toBe(
      'Verify your mobile phone number before continuing.',
    );
    expect(bookingBodies(f)).toHaveLength(0);

    // Verifying for hold h2 calls h2's endpoints and allows submit.
    await verifyPhone('999999');
    expect(
      f.mock.calls.some(([u]) => u === '/api/bookings/holds/h2/send-code'),
    ).toBe(true);
    expect(
      f.mock.calls.some(([u]) => u === '/api/bookings/holds/h2/verify-code'),
    ).toBe(true);
    pay();
    await waitFor(() => expect(bookingBodies(f)).toHaveLength(1));
  });

  it('resets the verification gate on 401 verification_required without losing typed updates, then allows retry after re-verifying', async () => {
    stubLocation();
    let rejectFirst = true;
    let releaseFirst!: () => void;
    const f = stub(() => {
      if (rejectFirst) {
        rejectFirst = false;
        return new Promise<Response>((resolve) => {
          releaseFirst = () =>
            resolve(json({ error: 'verification_required' }, 401));
        });
      }
      return json(
        { bookingId: 'b1', checkoutUrl: 'https://pay.example/s' },
        201,
      );
    });
    await openForm();
    await fillAndVerify();
    pay();
    await screen.findByRole('button', { name: 'Starting checkout…' });
    // Concurrent edit while /api/bookings is in flight must survive the 401 reset.
    type(/Notes/, 'Leave by side gate');
    await act(async () => releaseFirst());

    expect((await screen.findByRole('alert')).textContent).toMatch(
      /verification expired/i,
    );
    expect(
      screen.queryByText('Phone number verified for this hold.'),
    ).toBeNull();
    expect(
      screen.queryByRole('button', { name: 'Retry original checkout' }),
    ).toBeNull();
    expect((screen.getByLabelText(/Notes/) as HTMLTextAreaElement).value).toBe(
      'Leave by side gate',
    );
    await waitFor(() =>
      expect(document.activeElement).toBe(
        screen.getByRole('button', { name: 'Text me a code' }),
      ),
    );
    await waitFor(() =>
      expect(payButton().hasAttribute('disabled')).toBe(false),
    );

    // Clicking Pay before re-verifying is blocked.
    pay();
    expect(bookingBodies(f)).toHaveLength(1);

    // Re-verify and submit succeeds.
    await verifyPhone('222222');
    pay();
    await waitFor(() =>
      expect(assign).toHaveBeenCalledWith('https://pay.example/s'),
    );
    expect(bookingBodies(f)).toHaveLength(2);
    expect(bookingBodies(f)[1].notes).toBe('Leave by side gate');
  });

  it('ignores a stale verify-code reply if the phone number changed while it was in flight', async () => {
    let finishVerify!: () => void;
    stub(undefined, {
      verifyCode: () =>
        new Promise<Response>((resolve) => {
          finishVerify = () => resolve(new Response(null, { status: 204 }));
        }),
    });
    await openForm();
    fill();
    fireEvent.click(screen.getByRole('button', { name: 'Text me a code' }));
    const codeInput = await screen.findByLabelText('One-time code');
    fireEvent.input(codeInput, { target: { value: '123456' } });
    fireEvent.click(screen.getByRole('button', { name: 'Verify code' }));
    await screen.findByRole('button', { name: 'Verifying…' });
    // User edits phone to another number before the old verify finishes.
    type('Mobile phone', '(513) 555-0199');
    await act(async () => finishVerify());
    expect(
      screen.queryByText('Phone number verified for this hold.'),
    ).toBeNull();
    expect(screen.getByRole('button', { name: 'Text me a code' })).toBeTruthy();
  });

  it('sends the customer back to pick dates when hold verification returns 409 hold_expired', async () => {
    stub(undefined, {
      sendCode: () => json({ error: 'hold_expired' }, 409),
    });
    await openForm();
    fill();
    fireEvent.click(screen.getByRole('button', { name: 'Text me a code' }));
    expect(
      (await screen.findAllByText('Your hold ran out. Pick your dates again.'))
        .length,
    ).toBeGreaterThan(0);
    expect(screen.queryByLabelText('Full name')).toBeNull();
  });

  it.each([
    [429, 'resend_too_soon', 'Wait a moment before asking for another code.'],
    [
      429,
      'too_many_attempts',
      'Too many attempts. Wait a few minutes and try again.',
    ],
    [
      503,
      'sms_unavailable',
      'Text messaging is unavailable right now. Try again later or contact us for help.',
    ],
  ])(
    'shows SMS error message on %i %s during send-code',
    async (status, code, expected) => {
      stub(undefined, {
        sendCode: () => json({ error: code }, status),
      });
      await openForm();
      fill();
      fireEvent.click(screen.getByRole('button', { name: 'Text me a code' }));
      expect((await screen.findByRole('alert')).textContent).toBe(expected);
    },
  );
});
