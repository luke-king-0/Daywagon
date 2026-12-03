import type { ComponentChildren } from 'preact';
import { TERMS_VERSION } from './storefront/pricing';
import { SiteBrand } from './shared/SiteHeader';
import { SupportContact } from './shared/SupportContact';

const UPDATED = '2026-12-01';
const TBC = '[FOUNDER TO CONFIRM]';

function LegalPage(props: {
  title: string;
  children: ComponentChildren;
  archived?: boolean;
  reviewDraft?: boolean;
  updated?: string;
}) {
  return (
    <>
      <header class="site-header">
        <div class="header-inner">
          <SiteBrand href="/" />
        </div>
      </header>
      <main class="page legal">
        <h1>
          {props.title}{' '}
          {(props.archived || props.reviewDraft) && (
            <span class="badge">Draft</span>
          )}
        </h1>
        <p class="legal-updated">Last updated: {props.updated ?? UPDATED}</p>
        {props.reviewDraft && (
          <p class="legal-note">
            For review only. These terms do not apply to existing bookings and
            are not approved for live bookings.
          </p>
        )}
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

function PilotPoliciesDraft() {
  return (
    <LegalPage
      title="Pilot rental terms and privacy"
      updated="2026-12-03"
      reviewDraft
    >
      <Section title="Booking and payment">
        <p>
          Verify your booking phone before checkout. Your quote shows the total,
          deposit and remaining balance. For a booking that needs review, we
          save your payment method and do not charge the deposit unless the
          booking is approved. After approval, you may need to follow a link to
          pay the deposit. We normally attempt to charge the balance after we
          record delivery or customer pickup. An incomplete party handoff can
          pause collection. If a charge fails, check Manage reservation for
          available payment options.
        </p>
      </Section>
      <Section title="Pickup, delivery, return and collection">
        <p>
          Check both handoffs in your reservation. Customer pickup and return
          have no visit fee. For a Beechmont handoff, meet Daywagon at your car
          at the location and time shown in the reservation. Come during the
          assigned return appointment if you are returning the equipment
          yourself. Delivery and collection use the addresses and windows on
          your booking. Setup and takedown are not included.
        </p>
        <p>
          Return totes empty, clean and dry, with their lids stacked for
          handoff. Wipe food off party equipment, stack chairs and fold tables.
          Coolers come empty.
        </p>
      </Section>
      <Section title="Cancel or change dates">
        <p>
          Count back from the scheduled start of your delivery window or pickup
          appointment. Cancel at least 72 hours ahead for moving rentals or at
          least 48 hours for party rentals for a full refund of the deposit you
          paid. Inside the cutoff the deposit is kept. If we did not charge a
          deposit, there is nothing to refund. If Daywagon cannot serve your
          booking, we will initiate a refund of any paid deposit. Refunds go
          back to the original payment method.
        </p>
        <p>
          At or before the same cutoff, eligible bookings can change dates up to
          twice, subject to availability. While your booking is awaiting review,
          you cannot change its dates in Manage reservation. The cutoff is based
          on the current booking. Use Manage reservation to see the options for
          your booking.
        </p>
      </Section>
      <Section title="Replacement prices">
        <ul>
          <li>Chair — $15</li>
          <li>Table — $50</li>
          <li>Cooler — $75</li>
          <li>Tote — $20</li>
          <li>Dolly — $50</li>
        </ul>
      </Section>
      <Section title="Frequently asked questions">
        <h3>What if I need more time?</h3>
        <p>
          Ask before your return appointment. An extension depends on
          availability and the price agreed with Daywagon. Keep your booked
          return until a change is confirmed.
        </p>
        <h3>Which time should I use for my return?</h3>
        <p>
          Use the appointment in your reservation details. The return
          appointment may differ from your pickup time.
        </p>
      </Section>
      <Section title="Booking data and privacy">
        <p>
          We use the contact details, handoff information and rental selections
          you give us to quote, manage and fulfil your reservation. Our payment
          processor handles card entry. Daywagon keeps booking and payment
          references to track charges and refunds.
        </p>
        <p>
          We use the number you enter to send a verification code when you
          request one at checkout or in Manage reservation. Opening a saved
          reservation link does not send a code. Message and data rates may
          apply. These codes are for verification, not marketing. We use your
          booking email for reservation confirmation.
        </p>
        <p>
          When local storage is available, this browser remembers your choice of
          moving or party rentals for future visits. We use browser session
          storage for booking and referral information, and short-lived cookies
          for verified reservation access. Quote and booking records can include
          campaign labels and the referring site’s host. We also count steps in
          the booking flow.
        </p>
      </Section>
      <Section title="Reservation help">
        <p>
          Use <a href="/?page=reservation">Manage reservation</a> with your
          booking phone. If you no longer have access to that number, see{' '}
          <a href="/?page=reservation-help">Reservation help</a>. Keep your
          booking reference handy. Never share a sign-in code or full card
          number.
        </p>
      </Section>
    </LegalPage>
  );
}

export function TermsPage({ version }: { version: string | null }) {
  if (version === '2026-12-03.pilot-draft') return <PilotPoliciesDraft />;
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
