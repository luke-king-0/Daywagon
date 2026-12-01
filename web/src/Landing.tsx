import type { Pricing } from './api';
import { KitIllustration } from './KitIllustration';
import { PartyIllustration } from './PartyIllustration';
import { SeatingWaitlist } from './SeatingWaitlist';
import { dollars, planDurationText } from './pricing';
import { SITE_CONTENT } from './siteContent';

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

function partyIncluded(p: Pricing): string[] {
  const party = p.party;
  const price = (sku: string) => dollars(party?.items[sku]?.priceCents ?? 0);
  return [
    `White folding chairs, ${price('chairs')} each`,
    `6 ft fold-in-half tables, ${price('tables6')} each`,
    `Large coolers, ${price('coolers')} each (ice not included)`,
    `One price covers your whole weekend`,
    `Delivery and collection ${dollars(party?.deliveryCents ?? 0)} flat (first ${p.freeRoadMiles} road miles each way free)`,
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
      a: `Delivery needs at least ${min} of items. There is no minimum if you pick up and return them yourself.`,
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
      a: 'Normal wear is free. Draft replacement charges ($30 chair, $75 table, $80 cooler) and cleaning fee ($25 for food or grime) are [FOUNDER TO CONFIRM] in our rental terms.',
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
      text: 'Enter both addresses and see your total, including any distance fee.',
    },
    {
      title: 'Pick your dates',
      text: 'Choose a delivery and collection window.',
    },
    {
      title: 'We deliver the kit',
      text: '20 big totes, 5 small totes and a dolly, delivered to your door.',
    },
    {
      title: 'We collect them',
      text: `Stack the empty totes with their lids and we'll collect them, or return them yourself to save ${dollars(p.selfReturnDiscountCents)} and skip any collection mileage fees.`,
    },
  ];
}

function included(p: Pricing): string[] {
  const base = p.plans.find((x) => x.extraCents === 0) ?? p.plans[0];
  const options = p.plans
    .filter((x) => x !== base)
    .map((l) =>
      l.extraCents < 0
        ? `${planDurationText(l.code)} −${dollars(-l.extraCents)}`
        : `${planDurationText(l.code)} +${dollars(l.extraCents)}`,
    );
  return [
    '20 big 27-gallon totes with lids',
    '5 small totes for books and heavy items',
    '1 dolly',
    `Delivery and collection (first ${p.freeRoadMiles} road miles each way free)`,
    `${planDurationText(base?.code ?? '1w')} rental${options.length ? ` (${options.join(', ')})` : ''}`,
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
      a: `Need longer? Message us before your collection day.${
        lateFeePolicy ? ` ${lateFeePolicy}` : ''
      }`,
    },
    {
      q: 'Can I cancel?',
      a: 'Cancel 72 hours or more before delivery for a full refund of your deposit.',
    },
    { q: 'Are the totes clean?', a: 'Every tote is cleaned between rentals.' },
    {
      q: 'How many totes do I need?',
      a: 'Most 1–2 bedroom moves fit the starter kit (20 big totes, 5 small and a dolly). Once you enter your addresses and see your price, you can pick your home size to pre-fill extras or add packs of 5 anytime.',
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
}: {
  pricing: Pricing;
  party?: boolean;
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

      <section class="land-section" id="included" aria-labelledby="inc-h">
        <h2 id="inc-h">What&apos;s included</h2>
        <div class="included">
          <ul class="checklist">
            {(party ? partyIncluded(pricing) : included(pricing)).map((t) => (
              <li key={t}>
                <svg
                  class="tick"
                  viewBox="0 0 24 24"
                  width="20"
                  height="20"
                  aria-hidden="true"
                >
                  <path d="M5 12.5l4.5 4.5L19 7.5" />
                </svg>
                <span>{t}</span>
              </li>
            ))}
          </ul>
          <div class="kit-art">
            {party ? <PartyIllustration /> : <KitIllustration />}
          </div>
        </div>
      </section>

      <section class="land-section" id="faq" aria-labelledby="faq-h">
        <h2 id="faq-h">FAQ</h2>
        <div class="faq">
          {(party ? partyFaqs(pricing) : faqs(pricing)).map((f) => (
            <details key={f.q}>
              <summary>{f.q}</summary>
              <p>{f.a}</p>
            </details>
          ))}
        </div>
      </section>

      {!pricing.party && <SeatingWaitlist />}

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
