import type { Pricing } from '../api';
import { SeatingWaitlist } from './SeatingWaitlist';
import { dollars } from './pricing';
import { SITE_CONTENT } from '../shared/siteContent';

function partySteps(): { title: string; text: string }[] {
  return [
    {
      title: 'Pick your items',
      text: 'Tap your guest count or set chairs, tables and a cooler yourself, then enter the party address.',
    },
    {
      title: 'Pick your party date',
      text: 'Choose the day, then a delivery time the day before or that morning and a collection time after.',
    },
    {
      title: 'We drop it off',
      text: 'We carry everything to a ground-level spot at your place and leave it stacked. You set up.',
    },
    {
      title: 'Wipe, stack, done',
      text: 'Wipe off food, stack the chairs and fold the tables. We collect them, or you return them to save the delivery fee.',
    },
  ];
}

function partyFaqs(p: Pricing): { q: string; a: string }[] {
  const min = dollars(p.party?.minOrderCents ?? 0);
  return [
    {
      q: 'How long do I have the items?',
      a: 'One price covers the weekend. We deliver the day before or the morning of your party and collect the next day, or Monday for a Saturday party.',
    },
    {
      q: 'Is there a minimum order?',
      a: `Delivery needs at least ${min} of items. Pickup needs at least ${dollars(p.party?.pickupMinimumCents ?? 0)} of items.`,
    },
    {
      q: 'Do you set up the tables and chairs?',
      a: 'Not yet. We leave everything stacked at a ground-level spot within about 50 feet of our vehicle, such as a driveway, garage or gate.',
    },
    {
      q: 'What if it rains?',
      a: 'Cancel 48 hours or more before delivery for a free reschedule or a full deposit refund. Everything is weatherproof, so stand tables on end or cover them overnight.',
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

function steps(p: Pricing): { title: string; text: string }[] {
  return [
    {
      title: 'Get your price',
      text: 'Choose your kit, then select delivery or pickup to see your total.',
    },
    {
      title: 'Pick your dates',
      text: 'Choose a delivery and collection window.',
    },
    {
      title: 'We deliver the kit',
      text: 'The base kit has 25 large 27-gallon totes with lids, and a dolly.',
    },
    {
      title: 'We collect them',
      text: `Stack the empty totes with their lids and we'll collect them, or return them yourself to save ${dollars(p.selfReturnDiscountCents)} and skip any collection mileage fees.`,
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
      a: 'Cancel at least 72 hours before delivery for a full deposit refund. Inside 72 hours the deposit is kept.',
    },

    {
      q: 'How many totes do I need?',
      a: 'Most 1–2 bedroom moves fit the starter kit (25 large totes and a dolly). Pick your home size to pre-fill extras or add packs of 5 anytime.',
    },
    {
      q: `What if I'm more than ${p.reviewRoadMiles} road miles away?`,
      a: "You'll still see a price. We'll confirm within a day, and nothing is charged until we do.",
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
  return (
    <div class="landing">
      <section class="land-section" id="how-it-works" aria-labelledby="how-h">
        <h2 id="how-h">How it works</h2>
        <ol class="steps" role="list">
          {(party ? partySteps() : steps(pricing)).map((s, i) => (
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
          {(party ? partyFaqs(pricing) : faqs(pricing)).map((f) => (
            <details key={f.q}>
              <summary>{f.q}</summary>
              <p>
                {f.a}{' '}
                {f.q === 'What if I need to keep them longer?' && (
                  <a href="/?page=reservation-help">Reservation help</a>
                )}
              </p>
            </details>
          ))}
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
