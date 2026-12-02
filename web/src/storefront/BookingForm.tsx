import type { ComponentChildren } from 'preact';
import { useEffect, useLayoutEffect, useRef, useState } from 'preact/hooks';
import {
  createBooking,
  RequestError,
  sendBookingHoldCode,
  track,
  verifyBookingHoldCode,
  type BookingRequest,
  type Quote,
} from '../api';
import { formatClock } from '../shared/dates';
import '../shared/checkoutReceipt.css';
import { Honeypot } from '../shared/Honeypot';
import { formatMoney } from '../shared/money';
import { dollars, TERMS_VERSION } from './pricing';
import { SITE_CONTENT } from '../shared/siteContent';
import { SMSPolicyLinks } from '../shared/SMSPolicyLinks';
import { clearSubmission, submissionIdFor } from './submission';
import { balanceTiming, quoteIsSelfPickup } from '../shared/wording';

// The body of one booking attempt: the request without its submission id and honeypot.
type AttemptBody = Omit<BookingRequest, 'submissionId' | 'website'>;

// Codes that say the server refused the request before any booking existed or ended the attempt for good. Anything else
// (a timeout, a 5xx, payments_unavailable) is unclear: the booking may exist.
const DEFINITE = new Set([
  'hold_expired',
  'hold_mismatch',
  'hold_in_use',
  'date_blocked',
  'terms_changed',
  'terms_not_accepted',
  'invalid_contact',
  'invalid_hold',
  'invalid_location',
  'invalid_submission',
  'verification_required',
]);
const HOLD_LOST = new Set([
  'hold_expired',
  'hold_mismatch',
  'hold_in_use',
  'date_blocked',
]);

const MAX_NAME = 80;
const MAX_NOTES = 500;
const MAX_EMAIL = 254;

export const HOLD_EXPIRED = 'Your hold ran out. Pick your dates again.';
export const HOLD_IN_USE =
  'Those dates are being booked already. Pick your dates again.';
export const HOLD_MISMATCH = 'Your selection changed. Pick your dates again.';
export const DATE_BLOCKED =
  'Those dates are no longer available. Pick another day.';
const PAYMENTS_UNAVAILABLE = SITE_CONTENT.bookingPhone
  ? `Online booking opens soon. Text us at ${SITE_CONTENT.bookingPhone} to book.`
  : 'Online booking opens soon.';
const ORIGINAL_OPEN =
  'Your first checkout attempt may still be open. Retry it below, or wait about half an hour for it to expire, then send your changes.';
const GENERIC = "We couldn't start checkout. Try again in a moment.";
const TERMS_CHANGED =
  'Our rental terms have changed. Reload this page and review the current terms before booking.';
const TERMS_REQUIRED = 'Check the box to agree to the rental terms.';
const CONTACT_REJECTED = 'Check your name, phone and email, then try again.';
const VERIFY_REQUIRED = 'Verify your mobile phone number before continuing.';
const VERIFY_CODE_REQUIRED =
  'Enter and verify the one-time code we texted you before continuing.';
const VERIFY_EXPIRED =
  'Phone verification expired. Request a new code to continue.';
const VERIFY_ORIGINAL_PHONE =
  'Verify the mobile phone number from your original attempt to retry it.';
const CODE_EMPTY = 'Enter the one-time code we texted you.';

function bookingSmsError(err: unknown): string {
  if (err instanceof RequestError) {
    switch (err.code) {
      case 'invalid_phone':
        return 'Enter a 10-digit US phone number.';
      case 'invalid_code':
        return 'That code didn’t work or has expired. Check it or request a new code.';
      case 'resend_too_soon':
        return 'Wait a moment before asking for another code.';
      case 'too_many_attempts':
        return 'Too many attempts. Wait a few minutes and try again.';
    }
  }
  return 'Text messaging is unavailable right now. Try again later or contact us for help.';
}

export interface Contact {
  name: string;
  phone: string;
  email: string;
  notes: string;
}

// The extra details a party delivery needs. They travel in the booking's notes.
export interface PartyDetails {
  spot: string;
  stairs: boolean;
  start: string;
}

export const LEAVE_SPOTS = ['Driveway', 'Garage', 'Backyard gate', 'Porch'];
const MAX_START = 20;

export interface VerifiedPhone {
  holdId: string;
  phone: string;
}

export interface Draft {
  contact: Contact;
  agreedVersion: string | null;
  party?: PartyDetails;
  verifiedPhone?: VerifiedPhone | null;
}

const EMPTY_PARTY_DETAILS: PartyDetails = {
  spot: LEAVE_SPOTS[0],
  stairs: false,
  start: '',
};

// The notes the owner sees on a party booking: the party details first, then what the customer wrote.
export function partyNotes(d: PartyDetails, notes: string): string {
  const start = d.start.trim();
  const head = `Leave at: ${d.spot}. Stairs: ${d.stairs ? 'yes' : 'no'}.${start ? ` Starts: ${start}.` : ''}`;
  return notes ? `${head}\n${notes}` : head;
}

export const EMPTY_DRAFT: Draft = {
  contact: { name: '', phone: '', email: '', notes: '' },
  agreedVersion: null,
  verifiedPhone: null,
};

export type Errors = Partial<Record<keyof Contact, string>>;

const EMAIL_RE = /^[^\s@]+@[^\s@.]+(\.[^\s@.]+)+$/;

// A plausible email, as the API checks it.
export function validEmail(raw: string): boolean {
  const email = raw.trim();
  return EMAIL_RE.test(email) && email.length <= MAX_EMAIL;
}

// Strips formatting and an optional leading US country code "1", returning 10 digits or null.
export function normalizePhone(raw: string): string | null {
  const digits = raw.replace(/\D/g, '');
  if (!/^1?\d{10}$/.test(digits)) return null;
  return digits.length === 11 ? digits.slice(1) : digits;
}

// Mirrors the API's validContact: name 1-80 characters, 10 US digits with an optional leading 1, a plausible email,
// notes up to 500 characters.
export function validate(c: Contact, maxNotes = MAX_NOTES): Errors {
  const errors: Errors = {};
  const name = c.name.trim();
  if (name.length < 1) errors.name = 'Enter your name.';
  else if ([...name].length > MAX_NAME)
    errors.name = `Use ${MAX_NAME} characters or fewer.`;
  if (!normalizePhone(c.phone))
    errors.phone = 'Enter a 10-digit US phone number.';
  if (!validEmail(c.email)) errors.email = 'Enter a valid email address.';
  if ([...c.notes.trim()].length > maxNotes)
    errors.notes = `Use ${maxNotes} characters or fewer.`;
  return errors;
}

const FIELD_ORDER: (keyof Contact)[] = ['name', 'email', 'phone', 'notes'];

// Room kept in the 500-character notes for the party details.
const PARTY_NOTES_ROOM = 80;

interface Props {
  // A party booking asks where to leave the items, about stairs and the start time.
  party?: boolean;
  request: Omit<
    BookingRequest,
    | 'contact'
    | 'notes'
    | 'agreedTerms'
    | 'termsVersion'
    | 'source'
    | 'website'
    | 'submissionId'
  >;
  summary: string;
  equipment?: string;
  handoffAddresses?: { label: string; address: string }[];
  holdExpiresAt?: number;
  quote: Quote;
  // The deposit shown on the button, from the price list.
  depositCents: number;
  // Called just before the browser leaves for checkout, so the hold is kept for the booking.
  onRedirect: () => void;
  // A native view transition can defer unmounting this form after navigation starts.
  isCurrentStep?: () => boolean;
  // The form has no button of its own: a BookingSubmit elsewhere (the sticky bar) submits it by this id.
  formId: string;
  // The typed values and the terms tick live in the parent, so they survive leaving this step and coming back.
  draft: Draft;
  // Takes an updater, so a write after an await builds on the latest values rather than a stale render's.
  onDraft: (update: (cur: Draft) => Draft) => void;
  // Tells that button when to disable itself.
  onSubmitState: (s: SubmitState) => void;
  // The version of the terms required by the API.
  termsVersion: string;
  // The hold can't back this booking any more: the dates start over with the message.
  onHoldLost: (message: string) => void;
}

export interface SubmitState {
  disabled: boolean;
  sending: boolean;
}

export const IDLE_SUBMIT: SubmitState = { disabled: false, sending: false };

// The pay button for a BookingForm, which may sit outside it: the form attribute ties it to the form by id.
export function BookingSubmit(props: {
  formId: string;
  quote: Quote;
  state: SubmitState;
}) {
  const { quote, state } = props;
  return (
    <button
      type="submit"
      form={props.formId}
      class="cta"
      disabled={state.disabled}
    >
      {state.sending
        ? 'Starting checkout…'
        : quote.needsReview
          ? "Save card, we'll confirm"
          : `Pay ${dollars(quote.depositCents)} deposit`}
    </button>
  );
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

interface VerifyChallenge {
  holdId: string;
  phone: string;
  challengeId: string;
  simulated: boolean;
}

export function BookingForm(props: Props) {
  const { quote } = props;
  const partyDelivery = props.party && !props.request.selfPickup;
  const { contact: c, agreedVersion, verifiedPhone } = props.draft;
  const setC = (f: (cur: Contact) => Contact) =>
    props.onDraft((d) => ({ ...d, contact: f(d.contact) }));
  const setAgreedVersion = (v: string | null) =>
    props.onDraft((d) => ({ ...d, agreedVersion: v }));
  const setVerifiedPhone = (v: VerifiedPhone | null) =>
    props.onDraft((d) => ({ ...d, verifiedPhone: v }));
  const invalidField = useRef<string | null>(null);
  const [validationAttempt, setValidationAttempt] = useState(0);
  useLayoutEffect(() => {
    if (invalidField.current)
      document.getElementById(invalidField.current)?.focus();
    invalidField.current = null;
  }, [validationAttempt]);
  const [shown, setShown] = useState(false);
  const [sending, setSending] = useState(false);
  const [failure, setFailure] = useState('');
  const [termsRejected, setTermsRejected] = useState(false);
  const [tickError, setTickError] = useState(false);
  const [website, setWebsite] = useState('');
  const [challenge, setChallenge] = useState<VerifyChallenge | null>(null);
  const [code, setCode] = useState('');
  const [verifyAction, setVerifyAction] = useState<
    'idle' | 'sending' | 'verifying'
  >('idle');
  const [verifyError, setVerifyError] = useState('');
  const [resendAt, setResendAt] = useState(0);
  // Bumped whenever the hold or normalized phone changes, or a new verification request starts, so stale responses drop.
  const verifySeq = useRef(0);
  const codeInput = useRef<HTMLInputElement>(null);
  const sendCodeBtn = useRef<HTMLButtonElement>(null);
  const focusSendCode = useRef(false);
  // The first attempt that got no clear answer, kept in memory only (never in storage) so it can be retried unchanged.
  const original = useRef<{ body: AttemptBody; id: string } | null>(null);
  const [hasOriginal, setHasOriginal] = useState(false);
  // False once the form has been left (Back, browser back): a booking that finishes after that must not redirect.
  const mounted = useRef(true);
  // A layout effect, so its cleanup is registered at once rather than after the next paint.
  useLayoutEffect(
    () => () => {
      mounted.current = false;
    },
    [],
  );
  useEffect(
    () => track('booking_form_opened', props.party ? 'party' : undefined),
    [props.party],
  );
  // The browser's back-forward cache can bring this page back after checkout, frozen as it was, with the button still
  // disabled. A restored page lets the customer try again.
  // A layout effect, so the listener is added in the commit itself: a deferred effect can run after a test
  // environment is torn down ("window is not defined").
  useLayoutEffect(() => {
    const restored = (e: PageTransitionEvent) => {
      if (e.persisted) setSending(false);
    };
    window.addEventListener('pageshow', restored);
    return () => window.removeEventListener('pageshow', restored);
  }, []);
  const pd = props.draft.party ?? EMPTY_PARTY_DETAILS;
  const setPd = (f: (cur: PartyDetails) => PartyDetails) =>
    props.onDraft((d) => ({ ...d, party: f(d.party ?? EMPTY_PARTY_DETAILS) }));
  const errors = validate(
    c,
    partyDelivery ? MAX_NOTES - PARTY_NOTES_ROOM : MAX_NOTES,
  );
  const visible: Errors = shown ? errors : {};
  const holdId = props.request.holdId;
  const normalizedPhone = normalizePhone(c.phone);
  const verifiedMatches = (targetHoldId: string, rawPhone: string): boolean => {
    const norm = normalizePhone(rawPhone);
    return Boolean(
      norm &&
      verifiedPhone &&
      verifiedPhone.holdId === targetHoldId &&
      verifiedPhone.phone === norm,
    );
  };
  const phoneVerified = verifiedMatches(holdId, c.phone);
  const activeChallenge =
    challenge &&
    challenge.holdId === holdId &&
    challenge.phone === normalizedPhone
      ? challenge
      : null;
  const verifyBusy = verifyAction !== 'idle';
  const termsUnavailable =
    termsRejected || props.termsVersion !== TERMS_VERSION;
  const agreed = !termsUnavailable && agreedVersion === TERMS_VERSION;
  const message = termsUnavailable ? TERMS_CHANGED : failure;
  const disabled = sending || termsUnavailable;
  const stillOnForm = () =>
    mounted.current && (props.isCurrentStep?.() ?? true);
  const { onSubmitState } = props;
  useEffect(
    () => onSubmitState({ disabled, sending }),
    [disabled, sending, onSubmitState],
  );
  // Editing to a different normalized phone or moving to a new hold clears any pending challenge and drops in-flight replies.
  useEffect(() => {
    verifySeq.current++;
    setVerifyAction('idle');
    setVerifyError('');
    setChallenge((cur) =>
      cur && cur.holdId === holdId && cur.phone === normalizedPhone
        ? cur
        : null,
    );
    setCode('');
    setResendAt(0);
  }, [holdId, normalizedPhone]);
  useLayoutEffect(() => {
    if (!activeChallenge) return;
    codeInput.current?.focus();
  }, [activeChallenge?.challengeId]);
  useLayoutEffect(() => {
    if (!focusSendCode.current || phoneVerified) return;
    focusSendCode.current = false;
    sendCodeBtn.current?.focus();
  }, [phoneVerified, verifyError]);
  useEffect(() => {
    if (resendAt === 0) return;
    const timer = setTimeout(
      () => setResendAt(0),
      Math.max(0, resendAt - Date.now()),
    );
    return () => clearTimeout(timer);
  }, [resendAt]);

  const set = (k: keyof Contact) => (e: Event) => {
    const value = (e.currentTarget as HTMLInputElement | HTMLTextAreaElement)
      .value;
    setC((cur) => ({ ...cur, [k]: value }));
  };
  const aria = (k: keyof Contact) => ({
    'aria-invalid': visible[k] ? true : undefined,
    'aria-describedby': visible[k] ? `bf-${k}-err` : undefined,
  });

  const focusVerification = () => {
    if (activeChallenge) {
      codeInput.current?.focus();
    } else if (sendCodeBtn.current) {
      sendCodeBtn.current.focus();
    } else {
      focusSendCode.current = true;
    }
  };

  const handleHoldLost = (errCode: string): boolean => {
    if (!HOLD_LOST.has(errCode)) return false;
    // The attempt is over: the next one starts with a new id.
    original.current = null;
    setHasOriginal(false);
    clearSubmission();
    setVerifiedPhone(null);
    if (errCode === 'hold_expired') props.onHoldLost(HOLD_EXPIRED);
    else if (errCode === 'hold_mismatch') props.onHoldLost(HOLD_MISMATCH);
    else if (errCode === 'hold_in_use') props.onHoldLost(HOLD_IN_USE);
    else if (errCode === 'date_blocked') props.onHoldLost(DATE_BLOCKED);
    return true;
  };

  const sendCode = async () => {
    if (verifyBusy || sending || termsUnavailable || !stillOnForm()) return;
    if (!normalizedPhone) {
      setShown(true);
      setVerifyError('');
      document.getElementById('bf-phone')?.focus();
      return;
    }
    if (resendAt > Date.now()) return;
    const seq = ++verifySeq.current;
    const targetHold = holdId;
    const targetPhone = normalizedPhone;
    setVerifyAction('sending');
    setVerifyError('');
    setFailure('');
    try {
      const next = await sendBookingHoldCode(targetHold, targetPhone);
      if (!stillOnForm() || seq !== verifySeq.current) return;
      setChallenge({
        holdId: targetHold,
        phone: targetPhone,
        challengeId: next.challengeId,
        simulated: next.simulated === true,
      });
      setCode('');
      setResendAt(
        next.resendAfter > 0 ? Date.now() + next.resendAfter * 1000 : 0,
      );
      setVerifyAction('idle');
    } catch (err) {
      if (!stillOnForm() || seq !== verifySeq.current) return;
      setVerifyAction('idle');
      const errCode = err instanceof RequestError ? err.code : '';
      if (handleHoldLost(errCode)) return;
      setVerifyError(bookingSmsError(err));
    }
  };

  const verifyCode = async () => {
    if (
      verifyBusy ||
      sending ||
      termsUnavailable ||
      !stillOnForm() ||
      !activeChallenge
    )
      return;
    const trimmed = code.trim();
    if (!trimmed) {
      setVerifyError(CODE_EMPTY);
      codeInput.current?.focus();
      return;
    }
    const seq = ++verifySeq.current;
    const {
      holdId: targetHold,
      phone: targetPhone,
      challengeId,
    } = activeChallenge;
    setVerifyAction('verifying');
    setVerifyError('');
    setFailure('');
    try {
      await verifyBookingHoldCode(
        targetHold,
        targetPhone,
        challengeId,
        trimmed,
      );
      if (!stillOnForm() || seq !== verifySeq.current) return;
      setChallenge(null);
      setCode('');
      setResendAt(0);
      setVerifyAction('idle');
      setVerifiedPhone({ holdId: targetHold, phone: targetPhone });
    } catch (err) {
      if (!stillOnForm() || seq !== verifySeq.current) return;
      setVerifyAction('idle');
      const errCode = err instanceof RequestError ? err.code : '';
      if (handleHoldLost(errCode)) return;
      setVerifyError(bookingSmsError(err));
      codeInput.current?.focus();
    }
  };

  const submit = async (e: Event) => {
    e.preventDefault();
    if (sending || termsUnavailable || !stillOnForm()) return;
    setShown(true);
    setFailure('');
    setTickError(!agreed);
    if (Object.keys(errors).length > 0 || !agreed) {
      // The submit button sits in the sticky bar, so a screen-reader user needs focus moved to the problem.
      const first = FIELD_ORDER.find((k) => errors[k]);
      invalidField.current = first ? `bf-${first}` : 'bf-terms';
      setValidationAttempt((n) => n + 1);
      return;
    }
    if (!phoneVerified) {
      setVerifyError(activeChallenge ? VERIFY_CODE_REQUIRED : VERIFY_REQUIRED);
      focusVerification();
      return;
    }
    setVerifyError('');
    const notes = c.notes.trim();
    const body = {
      ...props.request,
      contact: {
        name: c.name.trim(),
        phone: c.phone.trim(),
        email: c.email.trim(),
      },
      ...(partyDelivery
        ? { notes: partyNotes(pd, notes) }
        : notes
          ? { notes }
          : {}),
      agreedTerms: true as const,
      termsVersion: agreedVersion!,
    };
    // The same request keeps its id through retries, so a lost answer is recovered instead of booked twice.
    await send(body, submissionIdFor(body));
  };

  const send = async (body: AttemptBody, id: string) => {
    setSending(true);
    try {
      const { checkoutUrl } = await createBooking({
        ...body,
        ...(website ? { website } : {}),
        submissionId: id,
      });
      original.current = null;
      setHasOriginal(false);
      // The customer left this step while the request was out: don't send them to Stripe from a page they left.
      if (!stillOnForm()) return;
      // Stay disabled: the page is on its way to Stripe.
      props.onRedirect();
      track('checkout_started', props.party ? 'party' : undefined);
      window.location.assign(checkoutUrl);
    } catch (err) {
      if (!stillOnForm()) return;
      setSending(false);
      const errCode = err instanceof RequestError ? err.code : '';
      // An answer that does not say the booking was refused may hide one that was made. Keep the first such attempt,
      // so it can be sent again as it was, even after the customer edits their details.
      if (!DEFINITE.has(errCode) && !original.current) {
        original.current = { body, id };
        setHasOriginal(true);
      }
      if (
        errCode === 'hold_in_use' &&
        original.current &&
        original.current.id !== id
      ) {
        // The first attempt may still be open, so these changes wait for it: no new submission is started here.
        setFailure(ORIGINAL_OPEN);
        return;
      }
      if (handleHoldLost(errCode)) return;
      if (
        err instanceof RequestError &&
        err.status === 401 &&
        errCode === 'verification_required'
      ) {
        verifySeq.current++;
        setChallenge(null);
        setCode('');
        setResendAt(0);
        setVerifyAction('idle');
        setFailure('');
        setVerifyError(VERIFY_EXPIRED);
        focusSendCode.current = true;
        setVerifiedPhone(null);
      } else if (errCode === 'terms_changed') {
        setAgreedVersion(null);
        setTermsRejected(true);
      } else if (errCode === 'invalid_contact') setFailure(CONTACT_REJECTED);
      else if (errCode === 'payments_unavailable')
        setFailure(PAYMENTS_UNAVAILABLE);
      else setFailure(GENERIC);
    }
  };

  // Sends the first unanswered attempt again exactly as it was, with its own id.
  const retryOriginal = async () => {
    const o = original.current;
    if (!o || sending || termsUnavailable || !stillOnForm()) return;
    setFailure('');
    if (!verifiedMatches(o.body.holdId, o.body.contact.phone)) {
      setVerifyError(
        normalizePhone(o.body.contact.phone) === normalizedPhone
          ? activeChallenge
            ? VERIFY_CODE_REQUIRED
            : VERIFY_REQUIRED
          : VERIFY_ORIGINAL_PHONE,
      );
      focusVerification();
      return;
    }
    setVerifyError('');
    await send(o.body, o.id);
  };

  return (
    <form
      id={props.formId}
      class="bf"
      onSubmit={submit}
      noValidate
      aria-label="Booking details"
    >
      <CheckoutSummary {...props} />
      <div class="bf-contact" role="group" aria-labelledby="bf-contact-label">
        <h2 id="bf-contact-label">Contact details</h2>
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
        <div class="bf-verify" aria-label="Phone verification">
          {phoneVerified ? (
            <p class="bf-verify-done" role="status">
              Phone number verified for this hold.
            </p>
          ) : activeChallenge ? (
            <>
              <p class="bf-verify-status" role="status">
                {activeChallenge.simulated
                  ? 'Dev test: check the private admin SMS outbox for the code. No text is sent to your phone.'
                  : 'We texted a one-time code to this number. Keep your code private.'}
              </p>
              <div class="bf-field">
                <label for="bf-verify-code">One-time code</label>
                <input
                  ref={codeInput}
                  id="bf-verify-code"
                  type="text"
                  autoComplete="one-time-code"
                  inputMode="numeric"
                  maxLength={12}
                  value={code}
                  aria-invalid={verifyError ? true : undefined}
                  aria-describedby={verifyError ? 'bf-verify-err' : undefined}
                  onInput={(e) => {
                    setCode(e.currentTarget.value);
                    setVerifyError('');
                  }}
                  onKeyDown={(e) => {
                    if (e.key === 'Enter') {
                      e.preventDefault();
                      void verifyCode();
                    }
                  }}
                />
              </div>
              <div class="verify-actions">
                <button
                  type="button"
                  class="mp-btn bf-secondary"
                  disabled={verifyBusy || sending || termsUnavailable}
                  onClick={() => void verifyCode()}
                >
                  {verifyAction === 'verifying' ? 'Verifying…' : 'Verify code'}
                </button>
                <button
                  type="button"
                  class="mp-btn bf-secondary"
                  disabled={
                    verifyBusy || sending || termsUnavailable || resendAt !== 0
                  }
                  onClick={() => void sendCode()}
                >
                  {verifyAction === 'sending'
                    ? 'Sending code…'
                    : 'Send a new code'}
                </button>
              </div>
              <p class="bf-verify-consent">
                When you request a code, you consent to one automated
                verification text from Daywagon at this number. Message and data
                rates may apply. Message frequency varies with your requests.
                Reply HELP for help or STOP to cancel. <SMSPolicyLinks />{' '}
                <a href="/?page=reservation-help">Need help?</a>
              </p>
            </>
          ) : (
            <>
              <p class="bf-verify-note">
                Verify your mobile number before{' '}
                {quote.needsReview ? 'saving your card' : 'paying your deposit'}
                . Enter a 10-digit US mobile number to get a one-time code by
                text.
              </p>
              <div class="verify-actions">
                <button
                  ref={sendCodeBtn}
                  id="bf-send-code"
                  type="button"
                  class="mp-btn bf-secondary"
                  disabled={
                    verifyBusy ||
                    sending ||
                    termsUnavailable ||
                    resendAt !== 0 ||
                    !normalizedPhone
                  }
                  aria-describedby={verifyError ? 'bf-verify-err' : undefined}
                  onClick={() => void sendCode()}
                >
                  {verifyAction === 'sending'
                    ? 'Sending code…'
                    : 'Text me a code'}
                </button>
              </div>
              <p class="bf-verify-consent">
                When you request a code, you consent to one automated
                verification text from Daywagon at this number. Message and data
                rates may apply. Message frequency varies with your requests.
                Reply HELP for help or STOP to cancel. <SMSPolicyLinks />{' '}
                <a href="/?page=reservation-help">Need help?</a>
              </p>
            </>
          )}
          {verifyError && (
            <p class="bf-error" id="bf-verify-err" role="alert">
              {verifyError}
            </p>
          )}
        </div>
      </div>
      {partyDelivery && (
        <>
          <Field id="bf-spot" label="Where should we leave it?">
            <select
              id="bf-spot"
              value={pd.spot}
              onChange={(e) => {
                const spot = e.currentTarget.value;
                setPd((cur) => ({ ...cur, spot }));
              }}
            >
              {LEAVE_SPOTS.map((x) => (
                <option key={x} value={x}>
                  {x}
                </option>
              ))}
            </select>
          </Field>
          <div class="bf-field">
            <label class="bf-agree" for="bf-stairs">
              <input
                id="bf-stairs"
                type="checkbox"
                checked={pd.stairs}
                onChange={(e) => {
                  const stairs = e.currentTarget.checked;
                  setPd((cur) => ({ ...cur, stairs }));
                }}
              />
              <span>There are stairs between the drop spot and the party</span>
            </label>
          </div>
          <Field id="bf-start" label="Party start time" hint="(optional)">
            <input
              id="bf-start"
              type="text"
              maxLength={MAX_START}
              placeholder="e.g. 2 PM"
              value={pd.start}
              onInput={(e) => {
                const start = e.currentTarget.value;
                setPd((cur) => ({ ...cur, start }));
              }}
            />
          </Field>
        </>
      )}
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
          aria-describedby={
            visible.notes ? 'bf-notes-help bf-notes-err' : 'bf-notes-help'
          }
        />
        <p class="bf-notes-help" id="bf-notes-help">
          {props.request.selfPickup
            ? 'Tell us anything that would help us prepare your order.'
            : 'Share parking tips, gate instructions, or anything that will help us find the right spot.'}
        </p>
      </Field>
      <Honeypot id="bf-website" value={website} onInput={setWebsite} />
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
      <p class="bf-checkout-note">
        {quote.needsReview
          ? `Stripe securely saves your card. You won’t be charged today. By continuing, you authorize Daywagon to charge the deposit if we approve your trip${quote.dueLaterCents > 0 ? `, and the remaining balance ${balanceTiming(quoteIsSelfPickup(quote.lines))}` : ''}.`
          : quote.dueLaterCents > 0
            ? `Stripe securely takes your deposit. By continuing, you authorize Daywagon to charge the remaining ${formatMoney(quote.dueLaterCents)} to this card ${balanceTiming(quoteIsSelfPickup(quote.lines))}.`
            : 'Stripe securely takes your deposit.'}
      </p>
      {message && (
        <p class="error-box" role="alert">
          {message}
        </p>
      )}
      {hasOriginal && !termsUnavailable && (
        <button
          type="button"
          class="link-button"
          disabled={sending}
          onClick={retryOriginal}
        >
          Retry original checkout
        </button>
      )}
    </form>
  );
}

function CheckoutSummary({
  quote,
  equipment,
  handoffAddresses,
  summary,
  holdExpiresAt,
}: Props) {
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    if (!holdExpiresAt) return;
    const timer = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(timer);
  }, [holdExpiresAt]);
  const seconds = Math.max(0, Math.ceil(((holdExpiresAt ?? 0) - now) / 1000));
  const minutes = Math.floor(seconds / 60);
  return (
    <section class="bf-order" aria-labelledby="bf-order-label">
      <div class="bf-order-head">
        <h2 id="bf-order-label">Order summary</h2>
        {holdExpiresAt &&
          (seconds <= 300 ? (
            <p class="bf-hold bf-hold--urgent" role="timer">
              {minutes}:{String(seconds % 60).padStart(2, '0')} left to book
            </p>
          ) : (
            <p class="bf-hold">
              Dates held until {formatClock(holdExpiresAt)} ·{' '}
              {Math.ceil(seconds / 60)} min left
            </p>
          ))}
      </div>
      <dl class="bf-order-list">
        {equipment && (
          <div>
            <dt>Equipment</dt>
            <dd>{equipment}</dd>
          </div>
        )}
        <div>
          <dt>Schedule</dt>
          <dd>{summary}</dd>
        </div>
        {handoffAddresses?.map(({ label, address }) => (
          <div key={label}>
            <dt>{label}</dt>
            <dd>{address}</dd>
          </div>
        ))}
      </dl>
      <dl class="bf-order-list bf-order-money">
        <div>
          <dt>{quote.needsReview ? 'Estimated total' : 'Total'}</dt>
          <dd>{formatMoney(quote.totalCents)}</dd>
        </div>
        <div>
          <dt>Due today</dt>
          <dd>{formatMoney(quote.needsReview ? 0 : quote.depositCents)}</dd>
        </div>
        {quote.needsReview && (
          <div>
            <dt>Deposit if approved</dt>
            <dd>{formatMoney(quote.depositCents)}</dd>
          </div>
        )}
        {quote.dueLaterCents > 0 && (
          <div>
            <dt>Remaining after deposit</dt>
            <dd>{formatMoney(quote.dueLaterCents)}</dd>
          </div>
        )}
      </dl>
    </section>
  );
}
