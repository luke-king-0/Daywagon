import { useEffect } from 'preact/hooks';
import { track } from './api';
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
  useEffect(() => {
    captureSource();
    track('page_view');
  }, []);
  return (
    <>
      <View />
      <SiteFooter />
    </>
  );
}
