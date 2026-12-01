import { ReservationHelp, ReservationLookup } from './ReservationAccess';
import type { ComponentChildren } from 'preact';
import { useEffect, useState } from 'preact/hooks';
import { track } from './api';
import { restoreBalanceManage } from './balancePayment';
import { PrivacyPage, TermsPage } from './LegalPages';
import { QuotePage } from './QuotePage';
import { SiteFooter } from './SiteFooter';
import { captureSource } from './source';

const loadAdmin = () => import('./Admin');
const loadManage = () => import('./ManagePage');
const loadReturn = () => import('./ReturnPage');

// Loads a rarely used view's chunk on first render, so the customer quote bundle carries no admin, manage or return
// code. A chunk that has already arrived renders at once.
const arrived = new Map<() => Promise<unknown>, unknown>();

function Lazy<M>(props: {
  load: () => Promise<M>;
  children: (m: M) => ComponentChildren;
}) {
  const [mod, setMod] = useState<M | null>(
    () => (arrived.get(props.load) as M | undefined) ?? null,
  );
  const [failed, setFailed] = useState(false);
  useEffect(() => {
    if (mod) return;
    let cancelled = false;
    props
      .load()
      .then((m) => {
        arrived.set(props.load, m);
        if (!cancelled) setMod(m);
      })
      .catch(() => {
        if (!cancelled) setFailed(true);
      });
    return () => {
      cancelled = true;
    };
  }, []);
  if (mod) return <>{props.children(mod)}</>;
  return failed ? (
    <p role="alert">This page could not load. Reload to try again.</p>
  ) : (
    <p role="status" class="sr-only">
      Loading…
    </p>
  );
}

function View({ manage }: { manage: string | null }) {
  const params = new URLSearchParams(window.location.search);
  const page = params.get('page');
  if (page === 'terms') return <TermsPage version={params.get('version')} />;
  if (page === 'privacy') return <PrivacyPage />;
  if (page === 'reservation') return <ReservationLookup />;
  if (page === 'reservation-help') return <ReservationHelp />;
  if (manage) {
    return (
      <Lazy load={loadManage}>{(m) => <m.ManagePage token={manage} />}</Lazy>
    );
  }
  if (params.has('balanceReturn')) {
    return <ReservationLookup oldCheckout />;
  }
  const booking = params.get('booking');
  const status = params.get('status');
  if (booking && (status === 'success' || status === 'cancel')) {
    const receipt = new URLSearchParams(window.location.hash.slice(1)).get(
      'receipt',
    );
    if (!receipt || !/^[a-f0-9]{64}$/.test(receipt)) {
      return <ReservationLookup oldCheckout />;
    }
    return (
      <Lazy load={loadReturn}>
        {(m) => (
          <m.ReturnPage
            bookingId={booking}
            outcome={status}
            receipt={receipt}
          />
        )}
      </Lazy>
    );
  }
  return <QuotePage />;
}

// No router: the Checkout return URL carries ?booking=<id>&status=success|cancel, which shows the return page, and
// ?page=terms|privacy shows a legal page. Every view ends with the footer.
export function App() {
  const [hash, setHash] = useState(window.location.hash);
  useEffect(() => {
    const onHash = () => setHash(window.location.hash);
    window.addEventListener('hashchange', onHash);
    return () => window.removeEventListener('hashchange', onHash);
  }, []);
  // Admin views (#/admin...) and the manage link (?manage=<token>, a returning customer, not a visitor) fire no
  // funnel events. track() posts only step names, so the token in the URL never leaves for analytics.
  const admin = hash.startsWith('#/admin');
  const [manage] = useState(
    () =>
      new URLSearchParams(window.location.search).get('manage') ??
      restoreBalanceManage(),
  );
  const isManage =
    !!manage ||
    new URLSearchParams(window.location.search).has('balanceReturn') ||
    new URLSearchParams(window.location.search)
      .get('page')
      ?.startsWith('reservation');
  useEffect(() => {
    if (admin || isManage) return;
    captureSource();
    track('page_view');
  }, [admin, isManage]);
  if (admin) {
    return <Lazy load={loadAdmin}>{(m) => <m.Admin hash={hash} />}</Lazy>;
  }
  return (
    <div class="customer-shell">
      <View manage={manage} />
      <SiteFooter />
    </div>
  );
}
