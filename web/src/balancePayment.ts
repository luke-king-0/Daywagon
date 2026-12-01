const storageKey = 'readyborrow.balance-manage';
const returnPath = '/?balanceReturn=1';

export function paymentReturnURL(token: string): string {
  // The payment script and redirects only see a token-free address.
  try {
    sessionStorage.setItem(storageKey, token);
  } catch {
    // The open manage page still has the token.
  }
  window.history.replaceState(null, '', returnPath);
  return new URL(returnPath, window.location.origin).href;
}

export function restoreBalanceManage(): string | null {
  const params = new URLSearchParams(window.location.search);
  if (!params.has('balanceReturn')) return null;
  // Stripe appends intent data after a redirect. Remove it without using it.
  window.history.replaceState(null, '', returnPath);
  try {
    return sessionStorage.getItem(storageKey);
  } catch {
    return null;
  }
}

export function clearBalanceManage(): void {
  try {
    sessionStorage.removeItem(storageKey);
  } catch {
    // Storage can be unavailable in private browsing.
  }
}

type StripeResult = {
  error?: { type?: string };
  paymentIntent?: { status: string };
};

export interface PaymentElement {
  mount(element: HTMLElement): void;
  destroy(): void;
}

export interface Elements {
  create(
    type: 'payment',
    options: { wallets: { applePay: 'never'; googlePay: 'never' } },
  ): PaymentElement;
}

export interface StripeClient {
  elements(options: { clientSecret: string }): Elements;
  handleNextAction(options: { clientSecret: string }): Promise<StripeResult>;
  confirmPayment(options: {
    elements: Elements;
    confirmParams: { return_url: string };
    redirect: 'if_required';
  }): Promise<StripeResult>;
}

type StripeWindow = Window & { Stripe?: (key: string) => StripeClient };
let loading: Promise<void> | undefined;

export async function loadBalanceStripe(key: string): Promise<StripeClient> {
  const browser = window as StripeWindow;
  if (!browser.Stripe) {
    if (!loading) {
      loading = new Promise<void>((resolve, reject) => {
        const script = document.createElement('script');
        script.src = 'https://js.stripe.com/v3';
        script.async = true;
        script.onload = () => resolve();
        script.onerror = () => {
          script.remove();
          reject(new Error('Stripe.js could not load'));
        };
        document.head.append(script);
      }).catch((err: unknown) => {
        loading = undefined;
        throw err;
      });
    }
    await loading;
  }
  if (!browser.Stripe) throw new Error('Stripe.js unavailable');
  return browser.Stripe(key);
}
