import '../shared/checkoutReceipt.css';
import { normalizePhone } from '../storefront/BookingForm';
import { useEffect, useRef, useState } from 'preact/hooks';
import {
  getReservationDirectory,
  openDirectoryReservation,
  signOutDirectory,
  type ReservationDirectoryEntry,
  RequestError,
  sendReservationCode,
  verifyReservationCode,
} from '../api';
import { SiteHeader } from '../shared/SiteHeader';
import { formatDay } from '../shared/dates';
import { SMSPolicyLinks } from '../shared/SMSPolicyLinks';
import { SupportContact } from '../shared/SupportContact';
import { SITE_CONTENT } from '../shared/siteContent';

export function ReservationHelp() {
  return (
    <>
      <SiteHeader />
      <main class="page mp">
        <h1>Reservation help</h1>
        <p>
          {SITE_CONTENT.supportEmail || SITE_CONTENT.bookingPhone
            ? 'If you have lost access to your booking phone, contact Daywagon with your booking reference.'
            : 'If you still have your booking confirmation open on the device you used to book, try Manage my reservation there. Otherwise, phone recovery needs assistance from Daywagon.'}{' '}
          Don’t share any sign-in code or card details.
        </p>
        <SupportContact />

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
  const [results, setResults] = useState<ReservationDirectoryEntry[] | null>();
  const [working, setWorking] = useState(false);
  const [error, setError] = useState('');
  const reads = useRef(0);

  const loadDirectory = async (signal?: AbortSignal) => {
    const sequence = ++reads.current;
    const current = () => !signal?.aborted && sequence === reads.current;
    try {
      const rows = await getReservationDirectory(signal);
      if (current()) setResults(rows);
    } catch (err) {
      if (!current()) return;
      setResults(null);
      if (!(err instanceof RequestError && err.status === 401))
        setError(smsError(err));
    }
  };
  useEffect(() => {
    const ctrl = new AbortController();
    void loadDirectory(ctrl.signal);
    const onShow = () => {
      if (document.visibilityState === 'visible')
        void loadDirectory(ctrl.signal);
    };
    document.addEventListener('visibilitychange', onShow);
    return () => {
      ctrl.abort();
      reads.current++;
      document.removeEventListener('visibilitychange', onShow);
    };
  }, []);

  const open = async (token: string) => {
    setWorking(true);
    setError('');
    try {
      await openDirectoryReservation(token);
      reads.current++;
      window.location.assign(`/?manage=${encodeURIComponent(token)}`);
    } catch (err) {
      if (err instanceof RequestError && err.status === 401) {
        setResults(null);
        setError('Verify your phone again to open a reservation.');
      } else {
        setError(smsError(err));
      }
      setWorking(false);
    }
  };

  const signOut = async () => {
    setWorking(true);
    setError('');
    try {
      await signOutDirectory();
      reads.current++;
      setResults(null);
    } catch (err) {
      setError(smsError(err));
    } finally {
      setWorking(false);
    }
  };

  return (
    <>
      <SiteHeader />
      <main class="page mp">
        <h1>Find your reservation</h1>
        {props.oldCheckout && (
          <p>
            Your checkout receipt is no longer available here. Sign in below to
            see your booking and payment status.
          </p>
        )}
        {results === undefined ? (
          <p role="status">Looking for your reservations…</p>
        ) : results === null ? (
          <ReservationSignIn
            onVerified={() => {
              setError('');
              void loadDirectory();
            }}
          />
        ) : (
          <section
            class="mp-card reservation-access"
            aria-label="Verified reservations"
          >
            <h2>Your reservations</h2>
            {results.length === 0 && (
              <p>
                No reservations found for this number. If you used a different
                number to book, sign out and try that number.
              </p>
            )}
            {results.length > 0 && (
              <ul>
                {results.map((b) => (
                  <li key={b.token}>
                    <button
                      class="mp-btn"
                      disabled={working}
                      onClick={() => void open(b.token)}
                    >
                      {b.product === 'party'
                        ? 'Party equipment rental'
                        : 'Moving tote rental'}{' '}
                      · {formatDay(b.date)}
                    </button>
                  </li>
                ))}
              </ul>
            )}
            <button
              class="mp-btn"
              disabled={working}
              type="button"
              onClick={() => void signOut()}
            >
              Sign out
            </button>
            <p>
              <a href="/?page=reservation-help">
                Get help finding a reservation
              </a>
            </p>
          </section>
        )}
        {error && (
          <p class="error-box" role="alert">
            {error}
          </p>
        )}
      </main>
    </>
  );
}

export function ReservationSignIn(props: {
  token?: string;
  onVerified: () => void;
}) {
  const [phone, setPhone] = useState('');
  const [simulated, setSimulated] = useState(false);
  const [challenge, setChallenge] = useState('');
  const [code, setCode] = useState('');
  const [busy, setBusy] = useState(false);
  const [resendAt, setResendAt] = useState(0);
  const [error, setError] = useState('');
  const phoneInput = useRef<HTMLInputElement>(null);
  const refocusPhone = useRef(false);
  const codeInput = useRef<HTMLInputElement>(null);
  useEffect(() => {
    if (challenge) codeInput.current?.focus();
    else if (refocusPhone.current) {
      refocusPhone.current = false;
      phoneInput.current?.focus();
    }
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
    if (busy || resendAt > Date.now() || !normalizePhone(phone)) return;
    setBusy(true);
    setError('');
    try {
      const next = await sendReservationCode(props.token, phone);
      setSimulated(next.simulated === true);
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
      <h2>Sign in by text</h2>
      <p>
        Enter the mobile number you used to book. We’ll text you a one-time code
        to open your reservation. Keep the code private.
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
            ref={phoneInput}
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
        <p class="verification-disclosure">
          When you request a code, you consent to one automated verification
          text from Daywagon at this number. Message and data rates may apply.
          Message frequency varies with your requests. Reply HELP for help or
          STOP to cancel. <SMSPolicyLinks />
        </p>
        {challenge ? (
          <>
            <p role="status">
              {simulated
                ? 'Dev test: check the private admin SMS outbox for the code. No text is sent to your phone.'
                : 'If the details match a reservation, a code will arrive shortly.'}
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
            <div class="verify-actions">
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
                  refocusPhone.current = true;
                  setChallenge('');
                  setError('');
                  setCode('');
                }}
              >
                Change number
              </button>
            </div>
          </>
        ) : (
          <>
            <button
              class="mp-btn"
              type="submit"
              disabled={busy || resendAt !== 0 || !normalizePhone(phone)}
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
      {props.token && (
        <p>
          <a href="/?page=reservation">Find a reservation without a link</a>
        </p>
      )}
    </section>
  );
}
