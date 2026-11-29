import type { ComponentChildren } from 'preact';
import { useEffect, useState } from 'preact/hooks';
import {
  createBooking,
  RequestError,
  track,
  type BookingRequest,
  type Quote,
} from './api';
import { formatMoney } from './money';
import { dollars, TERMS_VERSION } from './pricing';

const MAX_NAME = 80;
const MAX_NOTES = 500;
const MAX_EMAIL = 254;

export const HOLD_EXPIRED = 'Your hold ran out. Pick your dates again.';
export const HOLD_MISMATCH = 'Your selection changed. Pick your dates again.';
const PAYMENTS_UNAVAILABLE =
  'Online booking opens soon. Text us at [FOUNDER TO CONFIRM] to book.';
const GENERIC = "We couldn't start checkout. Try again in a moment.";
const TERMS_CHANGED =
  'Our rental terms have changed. Reload this page and review the current terms before booking.';
const TERMS_REQUIRED = 'Tick the box to agree to the rental terms.';
const CONTACT_REJECTED = 'Check your name, phone and email, then try again.';

export interface Contact {
  name: string;
  phone: string;
  email: string;
  notes: string;
}

export type Errors = Partial<Record<keyof Contact, string>>;

const EMAIL_RE = /^[^\s@]+@[^\s@.]+(\.[^\s@.]+)+$/;

// A plausible email, as the API checks it.
export function validEmail(raw: string): boolean {
  const email = raw.trim();
  return EMAIL_RE.test(email) && email.length <= MAX_EMAIL;
}

// Mirrors the API's validContact: name 1-80 characters, 10 US digits with an optional leading 1, a plausible email,
// notes up to 500 characters.
export function validate(c: Contact): Errors {
  const errors: Errors = {};
  const name = c.name.trim();
  if (name.length < 1) errors.name = 'Enter your name.';
  else if ([...name].length > MAX_NAME)
    errors.name = `Use ${MAX_NAME} characters or fewer.`;
  const digits = c.phone.replace(/\D/g, '');
  if (!/^1?\d{10}$/.test(digits))
    errors.phone = 'Enter a 10-digit US phone number.';
  if (!validEmail(c.email)) errors.email = 'Enter a valid email address.';
  if ([...c.notes.trim()].length > MAX_NOTES)
    errors.notes = `Use ${MAX_NOTES} characters or fewer.`;
  return errors;
}

interface Props {
  request: Omit<
    BookingRequest,
    'contact' | 'notes' | 'agreedTerms' | 'termsVersion' | 'source'
  >;
  summary: string;
  quote: Quote;
  // The deposit shown on the button, from the price list.
  depositCents: number;
  // Called just before the browser leaves for checkout, so the picker keeps the hold.
  onRedirect: () => void;
  // The version of the terms required by the API.
  termsVersion: string;
  // The hold can't back this booking any more: the picker starts over with the message.
  onHoldLost: (message: string) => void;
}

function Field(props: {
  id: string;
  label: string;
  hint?: string;
  error?: string;
  children: ComponentChildren;
}) {
  return (
    <div class="bf-field">
      <label for={props.id}>
        {props.label}
        {props.hint && <span class="bf-hint"> {props.hint}</span>}
      </label>
      {props.children}
      {props.error && (
        <p class="bf-error" id={`${props.id}-err`}>
          {props.error}
        </p>
      )}
    </div>
  );
}

export function BookingForm(props: Props) {
  const { quote } = props;
  const [c, setC] = useState<Contact>({
    name: '',
    phone: '',
    email: '',
    notes: '',
  });
  const [shown, setShown] = useState(false);
  const [sending, setSending] = useState(false);
  const [failure, setFailure] = useState('');
  const [agreedVersion, setAgreedVersion] = useState<string | null>(null);
  const [termsRejected, setTermsRejected] = useState(false);
  const [tickError, setTickError] = useState(false);
  useEffect(() => track('booking_form_opened'), []);
  // The browser's back-forward cache can bring this page back after checkout, frozen as it was, with the button still
  // disabled. A restored page lets the customer try again.
  useEffect(() => {
    const restored = (e: PageTransitionEvent) => {
      if (e.persisted) setSending(false);
    };
    window.addEventListener('pageshow', restored);
    return () => window.removeEventListener('pageshow', restored);
  }, []);
  const errors = validate(c);
  const visible: Errors = shown ? errors : {};
  const termsUnavailable =
    termsRejected || props.termsVersion !== TERMS_VERSION;
  const agreed = !termsUnavailable && agreedVersion === TERMS_VERSION;
  const message = termsUnavailable ? TERMS_CHANGED : failure;

  const set = (k: keyof Contact) => (e: Event) => {
    const value = (e.currentTarget as HTMLInputElement | HTMLTextAreaElement)
      .value;
    setC((cur) => ({ ...cur, [k]: value }));
  };
  const aria = (k: keyof Contact) => ({
    'aria-invalid': visible[k] ? true : undefined,
    'aria-describedby': visible[k] ? `bf-${k}-err` : undefined,
  });

  const submit = async (e: Event) => {
    e.preventDefault();
    if (sending || termsUnavailable) return;
    setShown(true);
    setFailure('');
    setTickError(!agreed);
    if (Object.keys(errors).length > 0 || !agreed) return;
    setSending(true);
    try {
      const notes = c.notes.trim();
      const { checkoutUrl } = await createBooking({
        ...props.request,
        contact: {
          name: c.name.trim(),
          phone: c.phone.trim(),
          email: c.email.trim(),
        },
        ...(notes ? { notes } : {}),
        agreedTerms: true,
        termsVersion: agreedVersion,
      });
      // Stay disabled: the page is on its way to Stripe.
      props.onRedirect();
      track('checkout_started');
      window.location.assign(checkoutUrl);
    } catch (err) {
      setSending(false);
      const code = err instanceof RequestError ? err.code : '';
      if (code === 'hold_expired') props.onHoldLost(HOLD_EXPIRED);
      else if (code === 'hold_mismatch') props.onHoldLost(HOLD_MISMATCH);
      else if (code === 'terms_changed') {
        setAgreedVersion(null);
        setTermsRejected(true);
      } else if (code === 'invalid_contact') setFailure(CONTACT_REJECTED);
      else if (code === 'payments_unavailable')
        setFailure(PAYMENTS_UNAVAILABLE);
      else setFailure(GENERIC);
    }
  };

  return (
    <form class="bf" onSubmit={submit} noValidate aria-label="Booking details">
      <h3 class="dp-step">3. Your details</h3>
      <Field id="bf-name" label="Full name" error={visible.name}>
        <input
          id="bf-name"
          type="text"
          autocomplete="name"
          value={c.name}
          onInput={set('name')}
          {...aria('name')}
        />
      </Field>
      <Field id="bf-phone" label="Mobile phone" error={visible.phone}>
        <input
          id="bf-phone"
          type="tel"
          inputMode="tel"
          autocomplete="tel"
          value={c.phone}
          onInput={set('phone')}
          {...aria('phone')}
        />
      </Field>
      <Field id="bf-email" label="Email" error={visible.email}>
        <input
          id="bf-email"
          type="email"
          autocomplete="email"
          value={c.email}
          onInput={set('email')}
          {...aria('email')}
        />
      </Field>
      <Field
        id="bf-notes"
        label="Notes"
        hint="(optional)"
        error={visible.notes}
      >
        <textarea
          id="bf-notes"
          rows={3}
          value={c.notes}
          onInput={set('notes')}
          {...aria('notes')}
        />
      </Field>
      <dl class="bf-summary">
        <div>
          <dt>Trip</dt>
          <dd>{props.summary}</dd>
        </div>
        <div>
          <dt>Total</dt>
          <dd>{formatMoney(quote.totalCents)}</dd>
        </div>
        <div>
          <dt>Deposit due today</dt>
          <dd>{formatMoney(quote.depositCents)}</dd>
        </div>
      </dl>
      <div class="bf-field">
        <label class="bf-agree" for="bf-terms">
          <input
            id="bf-terms"
            type="checkbox"
            checked={agreed}
            disabled={termsUnavailable}
            onChange={(e) => {
              setAgreedVersion(e.currentTarget.checked ? TERMS_VERSION : null);
              setTickError(false);
            }}
            aria-invalid={tickError && !agreed ? true : undefined}
            aria-describedby={tickError && !agreed ? 'bf-terms-err' : undefined}
          />
          <span>
            I agree to the{' '}
            <a
              href={`/?page=terms&version=${encodeURIComponent(TERMS_VERSION)}`}
              target="_blank"
              rel="noopener"
            >
              rental terms
            </a>
          </span>
        </label>
        {tickError && !agreed && !termsUnavailable && (
          <p class="bf-error" id="bf-terms-err" role="alert">
            {TERMS_REQUIRED}
          </p>
        )}
      </div>
      {message && (
        <p class="error-box" role="alert">
          {message}
        </p>
      )}
      <button type="submit" class="cta" disabled={sending || termsUnavailable}>
        {sending
          ? 'Starting checkout…'
          : quote.needsReview
            ? "Save card, we'll confirm"
            : `Pay ${dollars(quote.depositCents)} deposit`}
      </button>
    </form>
  );
}
