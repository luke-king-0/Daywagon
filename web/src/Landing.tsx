import type { ComponentChildren } from 'preact';
import type { Pricing } from './api';
import { dollars, weeksText } from './pricing';

const BUSINESS_NAME = 'ReadyBorrow Rentals';

function Icon({ children }: { children: ComponentChildren }) {
  return (
    <svg
      class="icon"
      viewBox="0 0 24 24"
      width="24"
      height="24"
      aria-hidden="true"
    >
      {children}
    </svg>
  );
}

function steps(
  p: Pricing,
): { title: string; text: string; icon: ComponentChildren }[] {
  return [
    {
      title: 'Get your price',
      text: 'Enter both addresses and see your total, including any distance fee.',
      icon: (
        <>
          <path d="M12 21s-6-5.2-6-10a6 6 0 0 1 12 0c0 4.8-6 10-6 10z" />
          <circle cx="12" cy="11" r="2" />
        </>
      ),
    },
    {
      title: 'Pick your dates',
      text: 'Choose a drop-off and pickup window.',
      icon: (
        <>
          <rect x="3" y="5" width="18" height="16" rx="2" />
          <path d="M3 10h18M8 3v4M16 3v4" />
        </>
      ),
    },
    {
      title: 'We drop off the kit',
      text: '20 big totes, 5 small totes and a dolly, delivered to your door.',
      icon: (
        <>
          <path d="M3 8h18l-2 12H5L3 8z" />
          <path d="M2 8h20M9 12h6" />
        </>
      ),
    },
    {
      title: 'We pick them up',
      text: `Stack the empty totes with their lids and we'll collect them, or return them yourself and save ${dollars(p.selfReturnDiscountCents)}.`,
      icon: (
        <>
          <path d="M3 7h11v9H3zM14 10h4l3 3v3h-7" />
          <circle cx="7" cy="18" r="1.5" />
          <circle cx="17" cy="18" r="1.5" />
        </>
      ),
    },
  ];
}

function included(p: Pricing): string[] {
  const [base, ...longer] = p.plans;
  const options = longer.map(
    (l) => `${weeksText(l.code)} +${dollars(l.extraCents)}`,
  );
  return [
    '20 big 27-gallon totes with lids',
    '5 small totes for books and heavy items',
    '1 dolly',
    `Delivery and pickup (first ${p.freeRoadMiles} road miles each way free)`,
    `${weeksText(base?.code ?? '1w')} rental${options.length ? ` (${options.join(', ')})` : ''}`,
  ];
}

function faqs(p: Pricing): { q: string; a: string }[] {
  return [
    {
      q: 'What if a tote is damaged or lost?',
      a: '[FOUNDER TO CONFIRM: damage and lost-tote policy]',
    },
    {
      q: 'What if I need to keep them longer?',
      a: 'Need longer? Message us before your pickup day. [FOUNDER TO CONFIRM: late fee]',
    },
    {
      q: 'Can I cancel?',
      a: 'Cancel 72 hours or more before drop-off for a full refund of your deposit.',
    },
    { q: 'Are the totes clean?', a: 'Every tote is cleaned between rentals.' },
    {
      q: 'How many totes do I need?',
      a: 'Most small moves fit the starter kit. Not sure? Use "Not sure how many totes? Tell us your home size" under the map and we\'ll suggest extras.',
    },
    {
      q: `What if I'm more than ${p.reviewRoadMiles} road miles away?`,
      a: "You'll still see a price. We'll confirm within a day, and nothing is charged until we do.",
    },
  ];
}

export function Landing({ pricing }: { pricing: Pricing }) {
  return (
    <>
      <div class="landing">
        <section class="land-section" id="how-it-works" aria-labelledby="how-h">
          <h2 id="how-h">How it works</h2>
          <ol class="steps">
            {steps(pricing).map((s, i) => (
              <li key={s.title} class="step">
                <span class="step-icon">
                  <Icon>{s.icon}</Icon>
                </span>
                <div>
                  <h3>
                    <span class="step-num">{i + 1}.</span> {s.title}
                  </h3>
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
              {included(pricing).map((t) => (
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
            <div class="photo-ph" role="img" aria-label="Photo placeholder">
              Photo: kit at a front door (coming soon)
            </div>
          </div>
        </section>

        <section class="land-section" id="faq" aria-labelledby="faq-h">
          <h2 id="faq-h">FAQ</h2>
          <div class="faq">
            {faqs(pricing).map((f) => (
              <details key={f.q}>
                <summary>{f.q}</summary>
                <p>{f.a}</p>
              </details>
            ))}
          </div>
        </section>

        <section class="land-section owner" id="owner" aria-labelledby="own-h">
          <div class="owner-photo" aria-hidden="true" />
          <div>
            <h2 id="own-h">Local and owner-run in Amelia</h2>
            <p class="owner-name">[Owner name]</p>
            <p>[FOUNDER TO CONFIRM: short intro]</p>
          </div>
        </section>
      </div>
      <footer class="site-footer">
        <div class="footer-inner">
          &copy; {new Date().getFullYear()} {BUSINESS_NAME}
        </div>
      </footer>
    </>
  );
}
