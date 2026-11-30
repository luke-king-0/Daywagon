import { useEffect, useState } from 'preact/hooks';
import { Admin } from './Admin';
import { track } from './api';
import { ManagePage } from './ManagePage';
import { PrivacyPage, TermsPage } from './LegalPages';
import { QuotePage } from './QuotePage';
import { ReturnPage } from './ReturnPage';
import { SiteFooter } from './SiteFooter';
import { captureSource } from './source';

function View() {
  const params = new URLSearchParams(window.location.search);
  const page = params.get('page');
  if (page === 'terms') return <TermsPage version={params.get('version')} />;
  if (page === 'privacy') return <PrivacyPage />;
  const manage = params.get('manage');
  if (manage) return <ManagePage token={manage} />;
  const booking = params.get('booking');
  const status = params.get('status');
  if (booking && (status === 'success' || status === 'cancel')) {
    return <ReturnPage bookingId={booking} outcome={status} />;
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
  const manage = new URLSearchParams(window.location.search).has('manage');
  useEffect(() => {
    if (admin || manage) return;
    captureSource();
    track('page_view');
  }, [admin, manage]);
  if (admin) return <Admin hash={hash} />;
  return (
    <div class="customer-shell">
      <View />
      <SiteFooter />
    </div>
  );
}
