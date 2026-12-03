import type { ComponentChildren } from 'preact';
import { TERMS_VERSION } from './storefront/pricing';
import { SupportContact } from './shared/SupportContact';

const UPDATED = '2026-12-01';
const TBC = '[FOUNDER TO CONFIRM]';

function LegalPage(props: {
  title: string;
  children: ComponentChildren;
  archived?: boolean;
  updated?: string;
}) {
  return (
    <>
      <header class="site-header">
        <div class="header-inner">
          <a class="brand-name" href="/">
            Daywagon
          </a>
        </div>
      </header>
      <main class="page legal">
        <h1>
          {props.title} {props.archived && <span class="badge">Draft</span>}
        </h1>
        <p class="legal-updated">Last updated: {props.updated ?? UPDATED}</p>
        {props.archived && (
          <p class="legal-note">
            This is a draft and is not final. Items marked {TBC} are not decided
            yet.
          </p>
        )}
        {props.children}
        <p>
          <a href="/">Back to Daywagon</a>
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
  if (
    !version ||
    version === TERMS_VERSION ||
    version === '2026-12-02.preview.1'
  )
    return (
      <LegalPage
        title="Rental terms"
        updated={version === '2026-12-02.preview.1' ? UPDATED : '2026-12-02'}
      >
        <p>
          Daywagon Rentals · Based in Amelia and Batavia, serving the Cincinnati
          area. These terms cover the reservation shown in your quote.
        </p>
        <Section title="Equipment and handoffs">
          <p>
            Your quote lists the items, handoff method, delivery fees and dates.
            For moving rentals, keep totes and lids clean and dry, and stack
            them for collection. For party rentals, tables and chairs arrive
            stacked. Setup and takedown are not included. Wipe off food and fold
            tables before return. Coolers are supplied empty.
          </p>
        </Section>
        {version !== '2026-12-02.preview.1' && (
          <Section title="Delivery and collection charges">
            <p>
              Customer pickup and return are free. Each visit by Daywagon is
              priced by road distance from our hub to its address. Booking both
              delivery and collection reduces each base visit fee by 10%. Miles
              beyond the outer zone are charged at the full rate per started
              mile. Your quote shows the charges before checkout.
            </p>
          </Section>
        )}
        <Section title="Deposit and balance">
          <p>
            You verify your booking phone before checkout. Your quote shows the
            total, deposit and remaining balance. For a booking that needs
            approval, we save the card and wait for approval before charging the
            deposit. We normally charge the remaining rental balance within one
            business day after we drop off the equipment or you pick it up. A
            late handoff record or a payment retry can delay the charge.
          </p>
        </Section>
        <Section title="Cancellation">
          <p>
            For moving totes, cancel at least 72 hours before delivery or
            pick-up for a full deposit refund. You can change dates up to twice
            before that cutoff, subject to availability. For party rentals the
            cutoff is 48 hours. Inside the applicable cutoff the deposit is
            kept. If Daywagon cannot serve your booking, your full deposit is
            refunded. Refunds go to the original card and may take 5–10 business
            days.
          </p>
        </Section>
        <Section title="Manage a reservation">
          <p>
            We email the booking details after confirmation. To change dates or
            cancel, open <a href="/?page=reservation">Manage reservation</a> and
            verify your booking phone.
          </p>
        </Section>
        <Section title="Before public launch">
          <p>
            Operator details and policies for damage, late returns, missed
            handoffs and liability are pending publication.
          </p>
        </Section>
        <Section title="Contact">
          <SupportContact />
        </Section>
      </LegalPage>
    );
  const previous = version === '2026-12-01.draft';
  const previousAccess = previous || version === '2026-12-01.draft.2';
  if (
    version !== null &&
    version !== TERMS_VERSION &&
    !previousAccess &&
    version !== '2026-12-01.draft.3'
  ) {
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
    <LegalPage title="Rental terms" archived>
      <Section title="Business">
        <p>Business name and address: {TBC}</p>
      </Section>
      <Section title="What's included">
        <p>
          The tote kit and any extras you chose at booking, as listed in your
          quote, with delivery and collection as quoted.
        </p>
      </Section>
      <Section title="Deposit and balance">
        <p>
          You pay a deposit when you book. The amount is shown before you pay.
          {previous ? (
            <>The rest of the total is due {TBC}.</>
          ) : (
            <>
              We normally charge any remaining rental balance within one
              business day after we drop off your equipment or you pick it up.
              If we record the handoff late or your payment needs another
              attempt, the charge may appear later.
            </>
          )}
        </p>
      </Section>
      {!previousAccess && (
        <Section title="Booking verification and confirmation">
          <p>
            Before submitting your booking, request a one-time text and enter
            the code to verify your mobile number. We send your booking details
            by email once your reservation is confirmed.
          </p>
        </Section>
      )}
      <Section title="Delivery and collection windows">
        <p>
          You choose a delivery window and a collection window when you book. We
          arrive within the window you chose. If you return the totes yourself,
          you return them by the date you chose.
        </p>
      </Section>
      <Section title="Care of totes (moving rentals)">
        <p>
          Keep the totes and lids clean and dry. Stack the empty totes with
          their lids for collection.
        </p>
      </Section>
      <Section title="Damage or lost items">
        <p>{TBC}</p>
      </Section>
      <Section title="Late return">
        <p>{TBC}</p>
      </Section>
      <Section title="Cancellation">
        <ul>
          <li>
            Moving tote rentals: cancel at least 72 hours before delivery and
            your full deposit is refunded.
          </li>
          <li>
            Moving tote rentals: change your dates free up to 72 hours before
            delivery, up to 2 times. Your deposit moves with you.
          </li>
          <li>
            Moving tote rentals: inside 72 hours of delivery the deposit is
            kept, because we have already reserved your kit and cleaning time.
          </li>
          <li>
            Party rentals: cancel or change your dates free at least 48 hours
            before delivery (or pick-up) for a full deposit refund, subject to
            availability. Inside 48 hours the deposit is kept.
          </li>
          <li>
            If Daywagon can&apos;t serve your booking, your full deposit is
            refunded.
          </li>
          <li>
            Refunds go back to your original card within 5–10 business days.
          </li>
          <li>
            If nobody is there at your window, or we can&apos;t reach the
            address, we may charge {TBC}.
          </li>
          <li>
            Please contact us before disputing a charge with your bank, so we
            can fix it quickly.
          </li>
        </ul>
        <p>
          {previousAccess ? (
            <>
              Use the private link from your confirmation to change dates or
              cancel.
            </>
          ) : (
            <>
              To change dates or cancel, open{' '}
              <a href="/?page=reservation">Manage my reservation</a> and verify
              the phone number you booked with.
            </>
          )}
        </p>
      </Section>
      <Section title="Party rentals (tables, chairs, coolers and games)">
        <p class="legal-note">
          Draft party terms. The wording is not final and every amount below
          needs the founder&apos;s sign-off: {TBC}
        </p>
        <ul>
          <li>
            A party booking holds only party items. Tote and party items
            can&apos;t share a booking, so book each separately.
          </li>
          <li>
            One price covers a weekend. We deliver the day before or the morning
            of your party and collect the next day (Monday for a Saturday
            party), in the windows you chose.
          </li>
          <li>
            We leave the items stacked at a ground-level spot within about 50
            feet of our vehicle. Setup and takedown are not included.
          </li>
          <li>
            We count the items with you or at the spot at delivery and again at
            collection.
          </li>
          <li>
            Weather and cancellation: cancel at least 48 hours before delivery
            (or pick-up) and your full deposit is refunded, or move to another
            date free, subject to availability. Inside 48 hours the deposit is
            kept, and after delivery there are no weather refunds. Please stand
            tables on end or bring items under cover overnight.
          </li>
          <li>
            Cleaning: wipe off food, stack the chairs and fold the tables. If
            items come back with food or grime we may charge a $25 cleaning fee.{' '}
            {TBC}
          </li>
          <li>
            Damage or loss: there is no damage-waiver fee. A lost or broken item
            is charged at its replacement cost to the card you saved, after we
            send you photos: chair $15, table $50, cooler $75. Replacement
            amounts for Giant Four-in-a-Row and Giant Stacking Blocks are
            pending. Normal wear is free. {TBC}
          </li>
          <li>Coolers are rented empty. Ice is not included.</li>
        </ul>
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
            For a booking: your name, phone, email and the delivery and
            collection addresses (for a party rental, the party address).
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
        </ul>
      </Section>
      <Section title="Why we collect it">
        <p>
          To deliver and collect rental equipment, contact you about your
          booking, take your payment, plan our routes and prices, and see how
          visitors find us.
        </p>
      </Section>
      <Section title="Reservation verification">
        <p>
          When you request a code at checkout or to manage a reservation, we use
          the mobile number you enter to send a one-time verification text.
          Message and data rates may apply. We use AWS to deliver and validate
          the code. We do not use these texts for booking updates or marketing.{' '}
          <a href="/?page=reservation-help">Contact Daywagon</a> if you need
          help.
        </p>
      </Section>
      <Section title="How long we keep it">
        <p>Retention details will be published before launch.</p>
      </Section>
      <Section title="Cookies">
        <p>
          We use essential cookies to verify the phone number on your
          reservation and keep you signed in. We don&apos;t use third-party
          trackers.
        </p>
      </Section>
      <Section title="Asking us to delete your data">
        <SupportContact />
      </Section>
    </LegalPage>
  );
}
