import type { ComponentChildren } from 'preact';
import { TERMS_VERSION } from './pricing';

const UPDATED = '2026-11-29';
const TBC = '[FOUNDER TO CONFIRM]';

function LegalPage(props: { title: string; children: ComponentChildren }) {
  return (
    <>
      <header class="site-header">
        <div class="header-inner">
          <a class="brand-name" href="/">
            ReadyBorrow
          </a>
        </div>
      </header>
      <main class="page legal">
        <h1>
          {props.title} <span class="badge">Draft</span>
        </h1>
        <p class="legal-updated">Last updated: {UPDATED}</p>
        <p class="legal-note">
          This is a draft and is not final. Items marked {TBC} are not decided
          yet.
        </p>
        {props.children}
        <p>
          <a href="/">Back to ReadyBorrow</a>
        </p>
      </main>
    </>
  );
}

function Section(props: { title: string; children: ComponentChildren }) {
  return (
    <section class="legal-section">
      <h2>{props.title}</h2>
      {props.children}
    </section>
  );
}

export function TermsPage({ version }: { version: string | null }) {
  if (version !== null && version !== TERMS_VERSION) {
    return (
      <LegalPage title="Rental terms">
        <p role="alert">
          This version of the rental terms is unavailable. Reload the booking
          page and open the rental terms again.
        </p>
      </LegalPage>
    );
  }
  return (
    <LegalPage title="Rental terms">
      <Section title="Business">
        <p>Business name and address: {TBC}</p>
      </Section>
      <Section title="What's included">
        <p>
          The tote kit and any extras you chose at booking, as listed in your
          quote, with delivery and pickup as quoted.
        </p>
      </Section>
      <Section title="Deposit and balance">
        <p>
          You pay a deposit when you book. The amount is shown before you pay.
          The rest of the total is due {TBC}.
        </p>
      </Section>
      <Section title="Drop-off and pickup windows">
        <p>
          You choose a drop-off window and a pickup window when you book. We
          arrive within the window you chose. If you return the totes yourself,
          you return them by the date you chose.
        </p>
      </Section>
      <Section title="Care of totes">
        <p>
          Keep the totes and lids clean and dry. Stack the empty totes with
          their lids for pickup.
        </p>
      </Section>
      <Section title="Damage or lost items">
        <p>{TBC}</p>
      </Section>
      <Section title="Late return">
        <p>{TBC}</p>
      </Section>
      <Section title="Cancellation">
        <p>
          Cancel at least 72 hours before drop-off and your full deposit is
          refunded. If ReadyBorrow can&apos;t serve your booking, your full
          deposit is refunded. Cancellation inside 72 hours: {TBC}.
        </p>
      </Section>
      <Section title="Liability">
        <p>{TBC}</p>
      </Section>
      <Section title="Contact">
        <p>{TBC}</p>
      </Section>
    </LegalPage>
  );
}

export function PrivacyPage() {
  return (
    <LegalPage title="Privacy">
      <Section title="What we collect">
        <ul>
          <li>
            For a booking: your name, phone, email and the drop-off and pickup
            addresses.
          </li>
          <li>
            Card details are handled by Stripe. We never see or store them.
          </li>
          <li>
            When you get a quote: the mileage of the trip, without the
            addresses.
          </li>
          <li>
            If available, the campaign labels and referring website host for
            your quote or booking.
          </li>
          <li>
            Anonymous step counts, such as how many people reach the dates step.
            They are not linked to you.
          </li>
          <li>
            If you join the seating waitlist: your email and any event month,
            guest count or notes you provide.
          </li>
        </ul>
      </Section>
      <Section title="Why we collect it">
        <p>
          To deliver and pick up your totes, contact you about your booking,
          take your payment, plan our routes and prices, see how visitors find
          us, and tell waitlist members when seating opens.
        </p>
      </Section>
      <Section title="How long we keep it">
        <p>{TBC}</p>
      </Section>
      <Section title="Cookies">
        <p>We don&apos;t use cookies or third-party trackers.</p>
      </Section>
      <Section title="Asking us to delete your data">
        <p>{TBC}</p>
      </Section>
    </LegalPage>
  );
}
