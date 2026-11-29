import { QuotePage } from './QuotePage';
import { ReturnPage } from './ReturnPage';

// No router: the Checkout return URL carries ?booking=<id>&status=success|cancel, which shows the return page.
export function App() {
  const params = new URLSearchParams(window.location.search);
  const booking = params.get('booking');
  const status = params.get('status');
  if (booking && (status === 'success' || status === 'cancel')) {
    return <ReturnPage bookingId={booking} outcome={status} />;
  }
  return <QuotePage />;
}
