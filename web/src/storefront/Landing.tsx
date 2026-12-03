import type { Pricing } from '../api';
import { SeatingWaitlist } from './SeatingWaitlist';
import { dollars } from './pricing';
import { SITE_CONTENT } from '../shared/siteContent';

function partyFaqs(p: Pricing): { q: string; a: string }[] {
  const min = dollars(p.party?.minOrderCents ?? 0);
  const outbound = p.selfPickupAvailable ? 'pickup or delivery' : 'delivery';
  const inbound = p.selfPickupAvailable ? 'Return or collection' : 'Collection';
  return [
    {
      q: 'How long do I have the items?',
      a: `For Friday–Sunday parties, choose an available ${outbound} slot the day before or the morning of your party. ${inbound} slots depend on availability the next day, or on Monday for Saturday parties.`,
    },
    {
      q: 'Is there a minimum order?',
      a: p.selfPickupAvailable
        ? `Delivery needs at least ${min} of items. Pickup needs at least ${dollars(p.party?.pickupMinimumCents ?? 0)} of items.`
        : `Delivery needs at least ${min} of items.`,
    },
    {
      q: 'What if it rains?',
      a: 'The regular cancellation rule applies. Cancel at least 48 hours before the scheduled start of your delivery window or pickup appointment for a full refund of the deposit you paid, or use Manage reservation to see whether your booking can change dates.',
    },
    {
      q: 'What if something is damaged?',
      a:
        SITE_CONTENT.damagePolicy ??
        'The damage policy will be published before launch.',
    },
    {
      q: 'Can I add totes to the same booking?',
      a: 'Not in the same booking. Switch to Moving totes and book again.',
    },
  ];
}

function faqs(p: Pricing): { q: string; a: string }[] {
  const { damagePolicy, lateFeePolicy } = SITE_CONTENT;
  return [
    ...(damagePolicy
      ? [{ q: 'What if a tote is damaged or lost?', a: damagePolicy }]
      : []),
    {
      q: 'What if I need to keep them longer?',
      a: `Contact Daywagon before your return date to ask for extra days. We’ll check availability and confirm the price before you decide.${
        lateFeePolicy ? ` ${lateFeePolicy}` : ''
      }`,
    },
    {
      q: 'Can I cancel?',
      a: 'Cancel at least 72 hours before the scheduled start of your delivery window or pickup appointment for a full refund of the deposit you paid. Inside 72 hours the deposit is kept.',
    },

    {
      q: `What if I'm more than ${p.reviewRoadMiles} road miles away?`,
      a: 'You’ll still see a price. If the booking needs review, we save your payment method but do not charge a deposit unless we approve the booking.',
    },
  ];
}

export function Landing({
  pricing,
  party = false,
  showWaitlist = false,
}: {
  pricing: Pricing;
  party?: boolean;
  showWaitlist?: boolean;
}) {
  const { owner } = SITE_CONTENT;
  const visitFaq = {
    q: 'How much are delivery and collection?',
    a: `${pricing.selfPickupAvailable ? 'Customer pickup and return have no visit fee. ' : ''}A staffed visit costs ${pricing.deliveryZones.map((zone) => `${dollars(zone.legCents)} up to ${zone.maxRoadMiles} road miles`).join(', ')}. Book both visits for 10% off each base visit fee, even when the addresses are in different zones. Each started mile beyond ${pricing.deliveryZones.at(-1)?.maxRoadMiles} adds ${dollars(pricing.perMileCents)} to that visit.`,
  };
  return (
    <div class="landing">
      <section class="land-section" id="how-it-works" aria-labelledby="how-h">
        <h2 id="how-h">
          {party ? 'Plan your party rental' : 'Plan your moving rental'}
        </h2>
        <ol class="steps" role="list">
          <li class="step">
            <span class="step-num" aria-hidden="true">
              1
            </span>
            <div>
              <h3>{party ? 'Plan your layout' : 'Pack and move yourself'}</h3>
              <p>
                {party
                  ? 'Use the guest preset as a starting point. Adjust chairs for your guest list and allow room for a separate food or drinks table. Add a cooler or a giant game if you need one.'
                  : 'The totes come with lids. You pack and move your belongings. If you’re picking up the kit, check how much cargo space you have for the stacked totes, lids and dolly before booking.'}
              </p>
            </div>
          </li>
          <li class="step">
            <span class="step-num" aria-hidden="true">
              2
            </span>
            <div>
              <h3>Plan both handoffs</h3>
              <p>
                {party
                  ? 'For delivery, clear a ground-level spot within about 50 feet of our vehicle, such as a driveway, garage or gate. We drop off the equipment there. You set it up.'
                  : 'Set the starting address for delivery and the destination address for collection. They can be different. Daywagon moves the rental equipment only.'}
              </p>
              {pricing.selfPickupAvailable && (
                <p>
                  {party
                    ? 'You can also pick up and return the equipment yourself.'
                    : 'Choose customer pickup, customer return, or both.'}{' '}
                  For your scheduled appointment, meet Daywagon at your car at{' '}
                  {pricing.handoffLabel ?? 'the pickup location'}.
                </p>
              )}
            </div>
          </li>
          <li class="step">
            <span class="step-num" aria-hidden="true">
              3
            </span>
            <div>
              <h3>Get ready for return</h3>
              <p>
                {party
                  ? 'Wipe off any food, stack the chairs, fold the tables and gather any game pieces before handoff.'
                  : 'Empty and stack the totes, gather the lids and have the dolly ready for your return appointment or collection window.'}
              </p>
            </div>
          </li>
        </ol>
      </section>

      <section class="land-section" id="faq" aria-labelledby="faq-h">
        <h2 id="faq-h">FAQ</h2>
        <div class="faq">
          {[visitFaq, ...(party ? partyFaqs(pricing) : faqs(pricing))].map(
            (f) => (
              <details key={f.q}>
                <summary>{f.q}</summary>
                <p>
                  {f.a}{' '}
                  {f.q === 'What if I need to keep them longer?' && (
                    <a href="/?page=reservation-help">Reservation help</a>
                  )}
                </p>
              </details>
            ),
          )}
        </div>
      </section>

      {showWaitlist && <SeatingWaitlist />}

      {owner && (
        <section class="land-section owner" id="owner" aria-labelledby="own-h">
          {owner.photoSrc && (
            <img
              class="owner-photo"
              src={owner.photoSrc}
              alt=""
              width="80"
              height="80"
            />
          )}
          <div>
            <h2 id="own-h">Local and owner-run in Amelia</h2>
            <p class="owner-name">{owner.name}</p>
            <p>{owner.intro}</p>
          </div>
        </section>
      )}
    </div>
  );
}
