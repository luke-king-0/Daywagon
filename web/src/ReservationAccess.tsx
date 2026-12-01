import { useEffect, useRef, useState } from 'preact/hooks';
import {
  lookupReservation,
  RequestError,
  sendReservationCode,
  verifyReservationCode,
} from './api';
import { SiteHeader } from './SiteHeader';
import { SMSPolicyLinks } from './SMSPolicyLinks';
import { SITE_CONTENT } from './siteContent';

export function ReservationHelp() {
  const contact = SITE_CONTENT.bookingPhone;
  return (
    <>
      <SiteHeader />
      <main class="page mp">
        <h1>Reservation help</h1>
        <p>
          If you can no longer use the phone number on your booking, contact
          ReadyBorrow for help. Don’t share any sign-in code or card details.
        </p>
        {contact ? (
          <p>
            <a href={`sms:${contact.replace(/[^\d+]/g, '')}`}>
              Text ReadyBorrow at {contact}
            </a>
          </p>
        ) : (
          <p>
            Use the contact details from your booking confirmation, or reply to
            the booking email if you received one.
          </p>
        )}
        <p>
          <a href="/?page=reservation">Find my reservation</a>
        </p>
      </main>
    </>
  );
}

function smsError(err: unknown): string {
  if (err instanceof RequestError) {
    switch (err.code) {
      case 'invalid_phone':
        return 'Enter the 10-digit US phone number used for the booking.';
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

export function ReservationLookup(props: { oldCheckout?: boolean }) {
  const [phone, setPhone] = useState('');
  const [busy, setBusy] = useState(false);
  const [accepted, setAccepted] = useState(false);
  const [error, setError] = useState('');
  return (
    <>
      <SiteHeader />
      <main class="page mp">
        <h1>Find your reservation</h1>
        {props.oldCheckout && (
          <p>Use the phone number on your booking to check its status.</p>
        )}
        <form
          class="mp-card reservation-access"
          onSubmit={async (e) => {
            e.preventDefault();
            if (busy) return;
            setBusy(true);
            setError('');
            setAccepted(false);
            try {
              await lookupReservation(phone);
              setAccepted(true);
            } catch (err) {
              setError(smsError(err));
            } finally {
              setBusy(false);
            }
          }}
        >
          <div class="bf-field">
            <label for="lookup-phone">Phone number on your booking</label>
            <input
              id="lookup-phone"
              type="tel"
              autoComplete="tel"
              maxLength={32}
              required
              value={phone}
              onInput={(e) => setPhone(e.currentTarget.value)}
            />
          </div>
          <p>
            By choosing “Text me my reservation link,” you request a text from
            ReadyBorrow at this number with a sign-in link. To open your
            reservation, request a separate code on the sign-in screen and enter
            the code sent to the phone number on your booking.
          </p>
          <p>
            Message and data rates may apply. Reply STOP to opt out or HELP for
            help. Each request sends one message. <SMSPolicyLinks />
          </p>
          <button class="mp-btn" disabled={busy} type="submit">
            Text me my reservation link
          </button>
          {accepted && (
            <p role="status">
              If there’s a reservation for that number and it can receive our
              texts, a sign-in link will arrive shortly.
            </p>
          )}
          {error && (
            <p class="error-box" role="alert">
              {error}
            </p>
          )}
        </form>
        <p>
          <a href="/?page=reservation-help">Need help with your reservation?</a>
        </p>
      </main>
    </>
  );
}

export function ReservationSignIn(props: {
  token: string;
  onVerified: () => void;
}) {
  const [phone, setPhone] = useState('');
  const [challenge, setChallenge] = useState('');
  const [code, setCode] = useState('');
  const [busy, setBusy] = useState(false);
  const [resendAt, setResendAt] = useState(0);
  const [error, setError] = useState('');
  const codeInput = useRef<HTMLInputElement>(null);
  useEffect(() => {
    if (!challenge) return;
    codeInput.current?.focus();
  }, [challenge]);
  useEffect(() => {
    if (resendAt === 0) return;
    const timer = setTimeout(
      () => setResendAt(0),
      Math.max(0, resendAt - Date.now()),
    );
    return () => clearTimeout(timer);
  }, [resendAt]);
  const send = async () => {
    if (busy || resendAt > Date.now()) return;
    setBusy(true);
    setError('');
    try {
      const next = await sendReservationCode(props.token, phone);
      setChallenge(next.challengeId);
      setResendAt(Date.now() + next.resendAfter * 1000);
      setCode('');
    } catch (err) {
      setError(smsError(err));
    } finally {
      setBusy(false);
    }
  };
  return (
    <section class="mp-card reservation-access">
      <h2>Verify your phone number</h2>
      <p>
        Use the phone number on your booking. We’ll text you a separate one-time
        code. Keep your sign-in code private.
      </p>
      <form
        onSubmit={async (e) => {
          e.preventDefault();
          if (busy) return;
          if (!challenge) {
            await send();
            return;
          }
          setBusy(true);
          setError('');
          try {
            await verifyReservationCode(props.token, phone, challenge, code);
            props.onVerified();
          } catch (err) {
            setError(smsError(err));
          } finally {
            setBusy(false);
          }
        }}
      >
        <div class="bf-field">
          <label for="verify-phone">Phone number on your booking</label>
          <input
            id="verify-phone"
            type="tel"
            autoComplete="tel"
            maxLength={32}
            required
            value={phone}
            readOnly={!!challenge}
            onInput={(e) => setPhone(e.currentTarget.value)}
          />
        </div>
        {challenge ? (
          <>
            <p role="status">
              If this link and phone number match a booking, a code will arrive
              shortly.
            </p>
            <div class="bf-field">
              <label for="verify-code">One-time code</label>
              <input
                ref={codeInput}
                id="verify-code"
                type="text"
                autoComplete="one-time-code"
                inputMode="numeric"
                maxLength={12}
                required
                value={code}
                onInput={(e) => setCode(e.currentTarget.value)}
              />
            </div>
            <button class="mp-btn" type="submit" disabled={busy}>
              Verify code
            </button>{' '}
            <button
              class="mp-btn"
              type="button"
              disabled={busy || resendAt !== 0}
              onClick={() => void send()}
            >
              Send a new code
            </button>{' '}
            <button
              class="mp-btn"
              type="button"
              disabled={busy}
              onClick={() => {
                setChallenge('');
                setError('');
                setCode('');
              }}
            >
              Change number
            </button>
          </>
        ) : (
          <>
            <p>
              Each request sends one message. Message and data rates may apply.
              Reply STOP to opt out or HELP for help. <SMSPolicyLinks />
            </p>
            <button
              class="mp-btn"
              type="submit"
              disabled={busy || resendAt !== 0}
            >
              Text me a code
            </button>
          </>
        )}
        {error && (
          <p class="error-box" role="alert">
            {error}
          </p>
        )}
      </form>
      <p>
        <a href="/?page=reservation-help">
          Can’t use the phone number on your booking?
        </a>
      </p>
      <p>
        <a href="/?page=reservation">Request a reservation link</a>
      </p>
    </section>
  );
}
