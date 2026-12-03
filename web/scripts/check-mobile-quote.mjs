import assert from 'node:assert/strict';
import { mkdir, readFile } from 'node:fs/promises';
import { createRequire } from 'node:module';
import { tmpdir } from 'node:os';
import { extname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const preview =
  process.env.DAYWAGON_PREVIEW_URL ?? process.env.READYBORROW_PREVIEW_URL;
const previewURL = preview ? new URL(preview) : null;
if (
  previewURL &&
  (previewURL.protocol !== 'https:' ||
    previewURL.username ||
    previewURL.password)
) {
  throw new Error(
    'DAYWAGON_PREVIEW_URL must be an HTTPS site URL without credentials.',
  );
}
const origin = previewURL?.origin ?? 'http://daywagon.test';
const dist = fileURLToPath(new URL('../dist', import.meta.url));
const output = resolve(process.argv[2] ?? join(tmpdir(), 'daywagon-mobile'));
const hub = { lat: 39.072735, lng: -84.338062 };
const drop = {
  placeId: 'drop',
  label: '10 Drop St, Batavia',
  lat: 39.07,
  lng: -84.17,
};
const pick = {
  placeId: 'pick',
  label: '20 Pick Rd, Mount Orab',
  lat: 39.02,
  lng: -83.92,
};
const split = [-84.075, 39.024];
const quote = {
  lines: [
    {
      code: 'base',
      label: 'Starter kit',
      amountCents: 13900,
      why: '1-week rental',
    },
    {
      code: 'pickup',
      label: 'Collection mileage',
      amountCents: 2800,
      why: '14 paid road miles',
    },
  ],
  trips: [
    {
      kind: 'dropoff',
      roadMiles: 5.2,
      billedMiles: 6,
      billableMiles: 0,
      feeCents: 0,
      needsReview: false,
      freePath: [
        [hub.lng, hub.lat],
        [drop.lng, drop.lat],
      ],
      paidPath: [],
    },
    {
      kind: 'pickup',
      roadMiles: 25.8,
      billedMiles: 26,
      billableMiles: 14,
      feeCents: 2800,
      needsReview: false,
      freePath: [[hub.lng, hub.lat], split],
      paidPath: [split, [pick.lng, pick.lat]],
    },
  ],
  subtotalCents: 16700,
  taxCents: 1127,
  totalCents: 17827,
  depositCents: 2500,
  dueLaterCents: 15327,
  needsReview: false,
  pricingVersion: 'smoke',
};
const pricing = {
  freeRoadMiles: 12,
  perMileCents: 200,
  reviewRoadMiles: 30,
  baseCents: 13900,
  selfReturnDiscountCents: 2000,
  depositCents: 2500,
  plans: [
    { code: '4d', name: '4-day rental', extraCents: -3000, days: 4 },
    { code: '1w', name: '1-week rental', extraCents: 0, days: 7 },
    { code: '2w', name: '2-week rental', extraCents: 4000, days: 14 },
  ],
  addOns: [{ key: 'bigTotes', qty: 5, priceCents: 2000, max: 10 }],
  party: {
    deliveryCents: 4000,
    minOrderCents: 5000,
    items: {
      chairs: { label: 'White folding chair', priceCents: 250, max: 48 },
      tables6: { label: '6 ft folding table', priceCents: 1200, max: 8 },
      coolers: { label: 'Large cooler', priceCents: 1500, max: 4 },
    },
  },
  version: 'smoke',
  termsVersion: '2026-12-02.preview.1',
};

const types = {
  '.html': 'text/html',
  '.js': 'text/javascript',
  '.mjs': 'text/javascript',
  '.css': 'text/css',
  '.svg': 'image/svg+xml',
  '.woff2': 'font/woff2',
};

async function mock(route) {
  const request = route.request();
  const url = new URL(request.url());
  if (url.origin !== origin) {
    throw new Error(`Unexpected external request to ${url.origin}`);
  }
  switch (url.pathname) {
    case '/api/events':
      return route.fulfill({ status: 204 });
    case '/api/pricing':
      return route.fulfill({ json: pricing });
    case '/api/quote': {
      const selection = request.postDataJSON();
      if (selection.product === 'party') {
        return route.fulfill({
          json: {
            ...quote,
            lines: [
              {
                code: 'chairs',
                label: '16 × White folding chair',
                amountCents: 4000,
                why: 'One weekend',
              },
              {
                code: 'tables6',
                label: '4 × 6 ft folding table',
                amountCents: 4800,
                why: 'One weekend',
              },
              {
                code: 'party_delivery',
                label: 'Delivery and collection',
                amountCents: 4000,
                why: 'Flat fee',
              },
              {
                code: 'dropoff_distance',
                label: 'Delivery distance',
                amountCents: 2800,
                why: '',
              },
              {
                code: 'pickup_distance',
                label: 'Collection distance',
                amountCents: 2800,
                why: '',
              },
            ],
            trips: [{ ...quote.trips[1], kind: 'dropoff' }, quote.trips[1]],
            subtotalCents: 18400,
            taxCents: 1242,
            totalCents: 19642,
            dueLaterCents: 17142,
          },
        });
      }
      const plan = pricing.plans.find((p) => p.code === selection.plan);
      const subtotalCents =
        (selection.selfReturn ? 11900 : quote.subtotalCents) + plan.extraCents;
      const taxCents = Math.round(subtotalCents * 0.0675);
      const totalCents = subtotalCents + taxCents;
      return route.fulfill({
        json: {
          ...quote,
          lines: [
            ...(selection.selfReturn ? [quote.lines[0]] : quote.lines),
            ...(plan.extraCents
              ? [
                  {
                    code: 'plan',
                    label: plan.name,
                    amountCents: plan.extraCents,
                  },
                ]
              : []),
            ...(selection.selfReturn
              ? [
                  {
                    code: 'self_return',
                    label: 'Return it yourself',
                    amountCents: -2000,
                    why: 'No pickup trip',
                  },
                ]
              : []),
          ],
          trips: selection.selfReturn ? quote.trips.slice(0, 1) : quote.trips,
          subtotalCents,
          taxCents,
          totalCents,
          dueLaterCents: totalCents - quote.depositCents,
        },
      });
    }
    case '/api/places/suggest': {
      if (url.searchParams.get('q') === 'party test') {
        return route.fulfill({
          json: {
            suggestions: [
              ...Array.from({ length: 4 }, (_, i) => ({
                ...drop,
                label: i + 1 + ' Elm Street',
              })),
              pick,
            ],
          },
        });
      }
      const { label, placeId } =
        url.searchParams.get('q') === 'pickup test' ? pick : drop;
      return route.fulfill({ json: { suggestions: [{ label, placeId }] } });
    }
    case '/api/places/drop':
      return route.fulfill({ json: drop });
    case '/api/places/pick':
      return route.fulfill({ json: pick });
    case '/api/availability':
      return route.fulfill({ json: { days: [] } });
    case '/api/map-config':
      return route.fulfill({
        json: { stage: 'local', hub, styleUrl: origin + '/mock-map.json' },
      });
    case '/mock-map.json':
      assert.equal(url.searchParams.get('color-scheme'), 'Light');
      return route.fulfill({
        json: {
          version: 8,
          sources: {},
          layers: [
            {
              id: 'background',
              type: 'background',
              paint: { 'background-color': '#edf2ed' },
            },
          ],
        },
      });
    default: {
      const staticPath =
        url.pathname === '/' ||
        url.pathname === '/favicon.svg' ||
        /^\/assets\/[\w.-]+$/.test(url.pathname) ||
        /^\/fonts\/[\w-]+\.woff2$/.test(url.pathname);
      if (request.method() !== 'GET' || !staticPath) {
        throw new Error(
          `Unexpected request ${request.method()} ${url.pathname}`,
        );
      }
      const name = url.pathname === '/' ? 'index.html' : url.pathname.slice(1);
      if (preview) {
        const response = await route.fetch({ maxRedirects: 0 });
        assert.equal(response.status(), 200, `preview asset ${url.pathname}`);
        return route.fulfill({ response });
      }
      return route.fulfill({
        body: await readFile(join(dist, name)),
        contentType: types[extname(name)] ?? 'application/octet-stream',
      });
    }
  }
}

async function assertRouteLabelsFit(map, bounds, mode) {
  for (const stop of ['Delivery', 'Collection']) {
    const pill = map.locator('.map-pill').filter({ hasText: stop });
    await pill.waitFor();
    const label = await pill.boundingBox();
    assert.ok(
      label &&
        label.x >= bounds.x &&
        label.y >= bounds.y &&
        label.x + label.width <= bounds.x + bounds.width + 1 &&
        label.y + label.height <= bounds.y + bounds.height + 1,
      `${stop} label must fit inside the ${mode} map`,
    );
  }
}

async function assertDocked(action, description) {
  const geometry = await action.evaluate((el) => {
    const bar = el.closest('.storefront-action, .checkout-bar');
    const bounds = el.getBoundingClientRect();
    return {
      position: getComputedStyle(bar).position,
      top: bounds.top,
      bottom: bounds.bottom,
      unobscured: el.contains(
        document.elementFromPoint(
          (bounds.left + bounds.right) / 2,
          (bounds.top + bounds.bottom) / 2,
        ),
      ),
      clearance: innerHeight - bounds.bottom,
      scrollPadding: Number.parseFloat(
        getComputedStyle(document.documentElement).scrollPaddingBottom,
      ),
      barHeight: bar.getBoundingClientRect().height,
    };
  });
  assert.equal(geometry.position, 'fixed', description);
  assert.ok(
    geometry.top >= 0 && geometry.clearance >= 8,
    `${description} is inside the viewport with bottom padding`,
  );
  assert.ok(geometry.unobscured, `${description} is not overlapped`);
  assert.ok(
    geometry.scrollPadding >= geometry.barHeight,
    `${description} leaves enough room for scrolled and focused content`,
  );
}

async function inspect(browser, width) {
  const height = 844;
  const context = await browser.newContext({
    viewport: { width, height },
    isMobile: width < 850,
    hasTouch: width < 850,
    reducedMotion: 'reduce',
    serviceWorkers: 'block',
  });
  try {
    const page = await context.newPage();
    const errors = [];
    page.on('pageerror', (error) => errors.push(error.message));
    page.on('console', (message) => {
      if (message.type() === 'error') errors.push(message.text());
    });
    await context.route('**/*', async (route) => {
      try {
        await mock(route);
      } catch (error) {
        errors.push(error.message);
        await route.abort();
      }
    });
    await page.goto(origin);
    await page.evaluate(() => document.fonts.ready);
    const entry = page.getByRole('combobox', { name: /delivery address/i });
    const pickup = page.getByRole('combobox', { name: /collection address/i });
    for (const input of [entry, pickup]) {
      assert.ok(
        await input.evaluate(
          (el) => Number.parseFloat(getComputedStyle(el).fontSize) >= 16,
        ),
        'address input should prevent iOS zoom',
      );
    }
    assert.ok(
      await page.getByRole('radio', { name: '4 days $109' }).isVisible(),
    );
    assert.ok(
      await page.getByRole('radio', { name: '1 week $139' }).isVisible(),
    );
    assert.equal(
      await entry.evaluate((el) =>
        Boolean(
          document.querySelector('.options').compareDocumentPosition(el) &
          Node.DOCUMENT_POSITION_FOLLOWING,
        ),
      ),
      true,
      'equipment precedes the address fields',
    );
    await entry.fill('dropoff test');
    await page.getByRole('option', { name: drop.label }).click();
    await pickup.fill('pickup test');
    await page.getByRole('option', { name: pick.label }).click();
    await page.getByText('Your total, all in').waitFor();
    const action = page.getByRole('button', { name: 'Pick delivery dates' });
    assert.ok(await action.isEnabled());
    assert.equal(
      await page.getByText('Equipment photo coming soon').count(),
      0,
    );
    const sidebar = page.getByRole('complementary', {
      name: 'Booking summary',
    });
    assert.equal(
      await sidebar.evaluate((el) => getComputedStyle(el).position),
      width >= 850 ? 'sticky' : 'static',
    );
    if (width < 850) {
      await page.evaluate(() => scrollTo(0, 0));
      await assertDocked(action, 'quote CTA');
    }
    const map = page.locator('.map-box');
    assert.equal(
      await map.count(),
      0,
      'map must not load before it is requested',
    );
    await page.screenshot({
      path: join(output, width + '-quote.png'),
      fullPage: true,
    });
    await page.getByText('View route map').click();
    await map.waitFor();
    const expanded = await map.boundingBox();
    assert.ok(
      expanded && expanded.height > 160,
      'map must render at usable height',
    );
    await assertRouteLabelsFit(map, expanded, 'expanded');
    await page.screenshot({
      path: join(output, width + '-expanded.png'),
      fullPage: true,
    });
    assert.equal(
      await page.evaluate(
        () => document.documentElement.scrollWidth > innerWidth,
      ),
      false,
      'document should fit phone width',
    );
    const savings = page.getByRole('switch', { name: /return it myself/i });
    assert.match(
      await savings.innerText(),
      /Save \$48 before tax.*\$28 in collection mileage/s,
    );
    await savings.click();
    await page.getByText('$127.03', { exact: true }).first().waitFor();
    assert.match(await savings.innerText(), /Save \$48 before tax/);
    await page.getByRole('radio', { name: '2 weeks $179' }).click();
    await page.getByText('$169.73', { exact: true }).first().waitFor();
    assert.match(await savings.innerText(), /Save \$48 before tax/);
    await page.screenshot({
      path: join(output, width + '-savings.png'),
      fullPage: true,
    });
    const party = page.getByRole('radio', {
      name: /party tables & chairs.*chairs \$2\.50/i,
    });
    await party.click();
    await page.getByText('No chairs or tables selected.').waitFor();
    assert.equal(await page.getByText('$40.00', { exact: true }).count(), 0);
    assert.ok(
      await page.getByText(/Party dates run Friday through Sunday/).isVisible(),
    );
    await page
      .getByText(
        '$40 flat for delivery and collection, plus $2 per road mile beyond 12 each way.',
      )
      .waitFor();
    await page.getByRole('button', { name: /^16 guests, / }).click();
    const partyAddress = page.getByRole('combobox', { name: 'Party address' });
    if (width < 850) {
      await page.getByRole('button', { name: 'Enter party address' }).tap();
      assert.ok(
        await partyAddress.evaluate((el) => el === document.activeElement),
      );
      await page.setViewportSize({ width, height: 400 });
    }
    await partyAddress.fill('party test');
    if (width < 850) {
      const list = page.getByRole('listbox', {
        name: 'Party address suggestions',
      });
      await list.waitFor();
      assert.ok(
        await list.evaluate((el) => {
          const bounds = el.getBoundingClientRect();
          const { offsetTop, height } = visualViewport;
          return (
            bounds.height >= 44 &&
            bounds.top >= offsetTop &&
            bounds.bottom <= offsetTop + height
          );
        }),
        'the party address suggestions fit above the simulated keyboard',
      );
    }
    await page.getByRole('option', { name: pick.label }).click();
    await page
      .getByRole('button', { name: 'Edit party address', exact: true })
      .waitFor();
    if (width < 850) await page.setViewportSize({ width, height });
    await page.getByText('$196.42', { exact: true }).first().waitFor();
    await page.getByText('Price breakdown').click();
    await page
      .locator('.line')
      .filter({ hasText: 'Flat fee for both trips' })
      .getByText('$40.00', { exact: true })
      .waitFor();
    await page.getByText('$56.00', { exact: true }).waitFor();
    await page.getByText('View route map').click();
    await map.locator('.map-pill').getByText('Party location').waitFor();
    assert.equal(
      await map.locator('.map-pill').count(),
      1,
      'a party quotes one location, not two duplicate map labels',
    );
    await page.screenshot({
      path: join(output, width + '-party.png'),
      fullPage: true,
    });
    await page
      .getByRole('button', { name: 'Check dates for 16 chairs, 4 6 ft tables' })
      .click();
    const order = page.getByRole('region', { name: 'Your rental' });
    await order.getByText('16 chairs, 4 6 ft tables').waitFor();
    await order.getByText(pick.label).waitFor();
    const hold = page.getByRole('button', { name: 'Hold these dates' });
    assert.ok(await hold.isDisabled());
    if (width < 850) await assertDocked(hold, 'hold dates CTA');
    assert.deepEqual(errors, []);
    console.log(
      `${width}px OK (${Math.round(expanded.height)}px optional map)`,
    );
  } finally {
    await context.close();
  }
}

(async () => {
  const load = createRequire(import.meta.url);
  const { chromium } = load('playwright-core');
  if (!preview) {
    await readFile(join(dist, 'index.html')).catch((error) => {
      if (error.code === 'ENOENT')
        throw new Error('Build the site first with make build-web.');
      throw error;
    });
  }
  await mkdir(output, { recursive: true });
  const browser = await chromium.launch({
    executablePath: process.env.CHROMIUM_PATH,
    args: [
      '--use-gl=angle',
      '--use-angle=swiftshader',
      '--enable-unsafe-swiftshader',
    ],
  });
  try {
    for (const width of [360, 390, 430, 1280]) {
      console.log(`Checking ${width}px`);
      await inspect(browser, width);
    }
    console.log(`Screenshots saved to ${output}`);
  } finally {
    await browser.close();
  }
})().catch((err) => {
  console.error(err);
  process.exitCode = 1;
});
