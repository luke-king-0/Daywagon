import { CopyButton } from '../shared/CopyButton';
import { useEffect, useState } from 'preact/hooks';
import { AdminError, adminApi, type Device } from './adminApi';
import {
  LoadState,
  QrCode,
  RecoveryCodes,
  Title,
  formatWhen,
  useAdminData,
} from './AdminParts';

export function AdminDevices(props: { onExpired: () => void }) {
  const state = useAdminData(() => adminApi.devices(), [], props.onExpired);
  const [confirming, setConfirming] = useState('');
  const [message, setMessage] = useState('');
  const [invite, setInvite] = useState<{
    link: string;
    expires: string;
  } | null>(null);
  const [codes, setCodes] = useState<string[] | null>(null);
  const [confirmCodes, setConfirmCodes] = useState(false);

  // An invite link is good for 15 minutes; once it has expired it is dropped so a dead link isn't left on screen.
  useEffect(() => {
    if (!invite) return;
    const left = Date.parse(invite.expires) - Date.now();
    if (Number.isNaN(left)) return;
    const t = setTimeout(
      () => setInvite(null),
      Math.min(Math.max(left, 0), 2 ** 31 - 1),
    );
    return () => clearTimeout(t);
  }, [invite]);

  // Any call here can find the session gone.
  function fail(e: unknown, fallback: string) {
    if (e instanceof AdminError && e.status === 401) props.onExpired();
    else if (e instanceof AdminError && e.code === 'last_device')
      setMessage("You can't remove your only device.");
    else setMessage(fallback);
  }

  async function remove(d: Device) {
    setMessage('');
    setConfirming('');
    try {
      await adminApi.removeDevice(d.id);
      if (d.current) props.onExpired();
      else void state.reload();
    } catch (e) {
      fail(e, "Couldn't remove that device. Try again.");
    }
  }

  async function makeInvite() {
    setMessage('');
    try {
      const inv = await adminApi.invite();
      setInvite({ link: inv.link, expires: inv.expiresAt });
    } catch (e) {
      fail(e, "Couldn't make a link. Try again.");
    }
  }

  async function regenerate() {
    setMessage('');
    setConfirmCodes(false);
    try {
      setCodes((await adminApi.regenerate()).recoveryCodes);
    } catch (e) {
      fail(e, "Couldn't make new codes. Try again.");
    }
  }

  return (
    <div class="step-panel">
      <div class="step-nav">
        <a class="step-back" href="#/admin">
          ← All days
        </a>
      </div>
      <Title>Devices &amp; recovery</Title>
      {message && (
        <p class="hint error" role="alert">
          {message}
        </p>
      )}
      <LoadState state={state}>
        <ul class="admin-list">
          {state.data?.devices.map((d, i) => (
            <li class="admin-stop" key={d.id}>
              <div class="admin-stop-head">
                <strong>Phone {i + 1}</strong>
                {d.current && <span class="badge">This phone</span>}
              </div>
              <p class="admin-packs">
                Added {formatWhen(d.createdAt)}. Last used{' '}
                {formatWhen(d.lastUsedAt)}.
              </p>
              {confirming === d.id ? (
                <div
                  class="admin-confirm"
                  role="group"
                  aria-label={`Remove phone ${i + 1}`}
                >
                  <p>
                    <strong>
                      Remove Phone {i + 1}
                      {d.current ? ' (this phone)' : ''}?
                    </strong>
                  </p>
                  {d.current && (
                    <p class="admin-warn">
                      This is the phone you are signed in with. Removing it will
                      sign you out right away.
                    </p>
                  )}
                  <div class="admin-actions">
                    <button
                      type="button"
                      class="admin-btn admin-btn--danger"
                      onClick={() => remove(d)}
                    >
                      {d.current
                        ? 'Yes, remove and sign out'
                        : 'Yes, remove it'}
                    </button>
                    <button
                      type="button"
                      class="link-button"
                      onClick={() => setConfirming('')}
                    >
                      Cancel
                    </button>
                  </div>
                </div>
              ) : (
                <button
                  type="button"
                  class="admin-btn"
                  aria-label={`Remove phone ${i + 1}${d.current ? ' (this phone)' : ''}`}
                  onClick={() => setConfirming(d.id)}
                >
                  Remove
                </button>
              )}
            </li>
          ))}
        </ul>
      </LoadState>

      <section class="admin-card">
        <h2 class="admin-window">Add a backup phone</h2>
        <p class="due">
          Open the link on the second phone, or scan the code. It works once and
          expires in 15 minutes.
        </p>
        {invite ? (
          <>
            <QrCode text={invite.link} />
            <p class="admin-link-text">{invite.link}</p>
            <div class="admin-actions">
              <CopyButton text={invite.link} label="Copy link" />
              <button type="button" class="admin-btn" onClick={makeInvite}>
                Make a new link
              </button>
            </div>
          </>
        ) : (
          <button type="button" class="admin-btn" onClick={makeInvite}>
            Add a backup phone
          </button>
        )}
      </section>

      <section class="admin-card">
        <h2 class="admin-window">Recovery codes</h2>
        {codes ? (
          <RecoveryCodes codes={codes} onContinue={() => setCodes(null)} />
        ) : confirmCodes ? (
          <>
            <p class="due">
              This replaces your old codes. Any codes you saved stop working.
            </p>
            <div class="admin-actions">
              <button type="button" class="admin-btn" onClick={regenerate}>
                Yes, make new codes
              </button>
              <button
                type="button"
                class="link-button"
                onClick={() => setConfirmCodes(false)}
              >
                Cancel
              </button>
            </div>
          </>
        ) : (
          <button
            type="button"
            class="admin-btn"
            onClick={() => setConfirmCodes(true)}
          >
            Make new recovery codes
          </button>
        )}
      </section>
    </div>
  );
}
