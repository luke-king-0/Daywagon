import type { Pricing } from '../api';
import { SeatingWaitlist } from './SeatingWaitlist';
import { dollars } from './pricing';
import { SITE_CONTENT } from '../shared/siteContent';

function partySteps(): { title: string; text: string }[] {
  return [
    {
      title: 'Pick your items',
      text: 'Choose a guest count or set quantities for chairs, tables and a cooler.',
    },
    {
      title: 'Pick your party date',
      text: 'Choose your party date and handoff appointments.',
    },
    {
      title: 'Get your equipment',
      text: 'Pick up at our handoff spot when offered, or book delivery to a ground-level spot at your event. You set up.',
    },
    {
      title: 'Wipe, stack, done',
      text: 'Wipe off food, stack the chairs and fold the tables. We collect them, or you can choose free pickup and return.',
    },
  ];
}

function partyFaqs(p: Pricing): { q: string; a: string }[] {
  const min = dollars(p.party?.minOrderCents ?? 0);
  return [
    {
      q: 'How long do I have the items?',
      a: 'Your reservation shows your pickup or delivery and your return or collection appointments.',
    },
    {
      q: 'Is there a minimum order?',
      a: `Delivery needs at least ${min} of items. Pickup needs at least ${dollars(p.party?.pickupMinimumCents ?? 0)} of items.`,
    },
    {
      q: 'Do you set up the tables and chairs?',
      a: 'No. Setup and takedown are not included.',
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

function steps(): { title: string; text: string }[] {
  return [
    {
      title: 'Get your price',
      text: 'Choose your kit, then select delivery or pickup to see your total.',
    },
    {
      title: 'Pick your dates',
      text: 'Choose dates for your handoffs.',
    },
    {
      title: 'Get your moving kit',
      text: 'The base kit has 25 large 27-gallon totes with lids, and a dolly.',
    },
    {
      title: 'Return the totes',
      text: 'Stack the empty totes with their lids. Return them yourself for free, or book collection from your new address.',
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
      q: 'How many totes do I need?',
      a: 'Most 1–2 bedroom moves fit the starter kit (25 large totes and a dolly). Pick your home size to pre-fill extras or add packs of 5 anytime.',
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
    a: `Customer pickup and return have no visit fee. A staffed visit costs ${pricing.deliveryZones.map((zone) => `${dollars(zone.legCents)} up to ${zone.maxRoadMiles} road miles`).join(', ')}. Book both visits for 10% off each base visit fee, even when the addresses are in different zones. Each started mile beyond ${pricing.deliveryZones.at(-1)?.maxRoadMiles} adds ${dollars(pricing.perMileCents)} to that visit.`,
  };
  return (
    <div class="landing">
      <section class="land-section" id="how-it-works" aria-labelledby="how-h">
        <h2 id="how-h">How it works</h2>
        <ol class="steps" role="list">
          {(party ? partySteps() : steps()).map((s, i) => (
            <li key={s.title} class="step">
              <span class="step-num" aria-hidden="true">
                {i + 1}
              </span>
              <div>
                <h3>{s.title}</h3>
                <p>{s.text}</p>
              </div>
            </li>
          ))}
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
