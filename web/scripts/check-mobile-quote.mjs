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
const pricing = {
  deliveryZones: [
    {
      maxRoadMiles: 6,
      legCents: 1500,
      standardPairCents: 2700,
      flexPairCents: 2300,
    },
    {
      maxRoadMiles: 12,
      legCents: 2500,
      standardPairCents: 4500,
      flexPairCents: 3800,
    },
    {
      maxRoadMiles: 20,
      legCents: 4000,
      standardPairCents: 7200,
      flexPairCents: 6500,
    },
  ],
  perMileCents: 250,
  reviewRoadMiles: 30,
  baseCents: 6500,
  selfPickupAvailable: true,
  handoffLabel: 'Extra Space Storage on Beechmont Ave',
  depositCents: 2500,
  plans: [
    { code: '4d', name: '4-day rental', extraCents: -1000, days: 4 },
    { code: '1w', name: '1-week rental', extraCents: 0, days: 7 },
    { code: '2w', name: '2-week rental', extraCents: 3000, days: 14 },
  ],
  addOns: [
    { key: 'bigTotes', qty: 5, priceCents: 2000, max: 10 },
    { key: 'dollies', qty: 1, priceCents: 1000, max: 10 },
  ],
  party: {
    pickupMinimumCents: 3500,
    minOrderCents: 5000,
    items: {
      chairs: { label: 'White folding chair', priceCents: 325, max: 48 },
      tables6: { label: '6 ft folding table', priceCents: 1400, max: 8 },
      coolers: { label: 'Large cooler', priceCents: 1500, max: 4 },
    },
  },
  version: 'smoke',
  termsVersion: '2026-12-02.preview.2',
};

const handoff = {
  label: 'Beechmont handoff',
  address: '7890 Beechmont Ave',
  instructions: 'Text when you arrive.',
};
const legacyBooking = {
  status: 'confirmed',
  firstName: 'Dana',
  reference: 'DW-TEST',
  dropoffDate: '2026-12-05',
  dropoffWindowLabel: 'Sat 8–11 AM',
  pickupDate: '2026-12-12',
  pickupWindowLabel: '',
  selfPickup: false,
  selfReturn: true,
  packs: { bigTotes: 25, dollies: 1 },
  depositCents: 2500,
  dueLaterCents: 6016,
  balanceCents: 6016,
  deliverySlot: {
    start: '2026-12-05T13:00:00Z',
    end: '2026-12-05T16:00:00Z',
  },
};

const appointmentBooking = {
  ...legacyBooking,
  pickupWindowLabel: '10–10:30 am',
  collectionSlot: {
    start: '2026-12-12T15:00:00Z',
    end: '2026-12-12T15:30:00Z',
  },
};

const types = {
  '.html': 'text/html',
  '.js': 'text/javascript',
  '.mjs': 'text/javascript',
  '.css': 'text/css',
  '.svg': 'image/svg+xml',
  '.woff2': 'font/woff2',
};

function smokeQuote(selection, longRoute = false) {
  assert.equal(selection.pricingModel, 'visit-zones');
  const party = selection.product === 'party';
  const paired = !selection.selfPickup && !selection.selfReturn;
  const lines = [];
  if (party) {
    assert.equal(selection.selfPickup, selection.selfReturn);
    for (const [sku, quantity] of Object.entries(selection.items)) {
      const item = pricing.party.items[sku];
      lines.push({
        code: sku,
        label: quantity + ' × ' + item.label,
        amountCents: quantity * item.priceCents,
        why: 'Weekend rental',
      });
    }
  } else {
    const plan = pricing.plans.find((p) => p.code === selection.plan);
    lines.push({
      code: 'base',
      label: 'Starter kit',
      amountCents: pricing.baseCents,
      why: 'One-week kit rental',
    });
    if (plan.extraCents)
      lines.push({
        code: 'plan_' + plan.code,
        label: plan.name,
        amountCents: plan.extraCents,
        why: plan.name,
      });
  }
  const trips = [];
  function visit(kind, label, spot, location) {
    assert.deepEqual(location, { lat: spot.lat, lng: spot.lng });
    const near = spot === drop;
    const zone =
      near && !longRoute ? pricing.deliveryZones[0] : pricing.deliveryZones[2];
    const roadMiles = longRoute ? 35.2 : near ? 5.2 : 25.8;
    const billedMiles = Math.ceil(roadMiles);
    const beyondZone = Math.max(0, billedMiles - zone.maxRoadMiles);
    const needsReview = roadMiles > pricing.reviewRoadMiles;
    const zoneFee = paired ? zone.standardPairCents / 2 : zone.legCents;
    const feeCents = zoneFee + beyondZone * pricing.perMileCents;
    trips.push({
      kind,
      roadMiles,
      billedMiles,
      zoneMaxRoadMiles: zone.maxRoadMiles,
      billableMiles: beyondZone,
      feeCents,
      needsReview,
      path: [
        [hub.lng, hub.lat],
        [spot.lng, spot.lat],
      ],
    });
    lines.push({
      code: kind + '_distance',
      label: label + (paired ? ' (paired rate)' : ''),
      amountCents: feeCents,
      why: beyondZone
        ? billedMiles +
          ' billed road mi from Beechmont (' +
          beyondZone +
          ' mi beyond the 20 mi zone)'
        : '6 billed road mi from Beechmont (up to 6 mi zone)',
    });
  }
  if (selection.selfPickup) assert.equal(selection.dropoff, undefined);
  else visit('dropoff', 'Delivery', party ? pick : drop, selection.dropoff);
  if (selection.selfReturn || party) assert.equal(selection.pickup, undefined);
  if (!selection.selfReturn)
    visit(
      'pickup',
      'Collection',
      pick,
      party ? selection.dropoff : selection.pickup,
    );
  const subtotalCents = lines.reduce((sum, line) => sum + line.amountCents, 0);
  const taxCents = Math.round((subtotalCents * 675) / 10000);
  const totalCents = subtotalCents + taxCents;
  return {
    lines,
    trips,
    subtotalCents,
    taxCents,
    totalCents,
    depositCents: pricing.depositCents,
    dueLaterCents: totalCents - pricing.depositCents,
    needsReview: trips.some((trip) => trip.needsReview),
    pricingVersion: pricing.version,
    pricingModel: 'visit-zones',
  };
}

async function mock(route, booking) {
  const request = route.request();
  const url = new URL(request.url());
  if (url.origin !== origin) {
    throw new Error(`Unexpected external request to ${url.origin}`);
  }
  switch (url.pathname) {
    case '/api/events':
      return route.fulfill({ status: 204 });
    case '/api/bookings/fixture':
      return route.fulfill({
        json: {
          ...booking,
          handoffLabel: handoff.label,
          handoffAddress: handoff.address,
          handoffInstructions: handoff.instructions,
        },
      });
    case '/api/manage/tok_abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG':
      return route.fulfill({
        json: { ...booking, handoff, dropoffLabel: drop.label },
      });
    case '/api/pricing':
      return route.fulfill({ json: pricing });
    case '/api/quote':
      return route.fulfill({ json: smokeQuote(request.postDataJSON()) });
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
    let booking = legacyBooking;
    await context.route('**/*', async (route) => {
      try {
        await mock(route, booking);
      } catch (error) {
        errors.push(error.message);
        await route.abort();
      }
    });
    if (!preview) {
      for (booking of [legacyBooking, appointmentBooking]) {
        for (const path of [
          '/?booking=fixture&status=success',
          '/?manage=tok_abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG',
        ]) {
          await page.goto(origin + path);
          await page.getByText(booking.reference, { exact: true }).waitFor();
          await page.getByText(handoff.address, { exact: true }).waitFor();
          await page.getByRole('link', { name: /add to calendar/i }).waitFor();
          const stops = page.locator('.handoff-pass-stops');
          if (width >= 700 && path.includes('booking=')) {
            assert.equal(
              await stops
                .locator('.route-stop')
                .first()
                .evaluate((el) => getComputedStyle(el, '::after').content),
              'none',
            );
          }
          const stopText = await stops.innerText();
          if (booking === appointmentBooking) {
            assert.match(stopText, /Return(?:: |\n)Sat Dec 12, 10–10:30 am/i);
            assert.doesNotMatch(stopText, /Return by/i);
          } else {
            assert.match(stopText, /Return by(?:: |\n)Sat Dec 12$/i);
          }
          assert.equal(
            await stops.evaluate(
              (el) =>
                getComputedStyle(el).gridTemplateColumns.split(' ').length,
            ),
            width >= 700 ? 2 : 1,
          );
          assert.equal(
            await page.getByText(drop.label, { exact: true }).count(),
            path.includes('manage') ? 1 : 0,
          );
          assert.ok(
            await page.evaluate(
              () => document.documentElement.scrollWidth <= innerWidth,
            ),
          );
        }
      }
    }
    await page.goto(origin);
    await page.evaluate(() => document.fonts.ready);
    const entry = page.getByRole('combobox', { name: /delivery address/i });
    const pickup = page.getByRole('combobox', { name: /collection address/i });
    const hubPickup = page.getByRole('switch', { name: /pick it up myself/i });
    const hubReturn = page.getByRole('switch', { name: /return it myself/i });
    await page.getByText('$69.39', { exact: true }).first().waitFor();
    assert.equal(await hubPickup.getAttribute('aria-checked'), 'true');
    assert.equal(await hubReturn.getAttribute('aria-checked'), 'true');
    assert.ok(await entry.isHidden());
    assert.ok(await pickup.isHidden());
    await page
      .getByText('You pick up and return at ' + pricing.handoffLabel + '.')
      .waitFor();
    const zones = page.getByText('Delivery and collection prices', {
      exact: true,
    });
    await zones.click();
    for (const values of [
      ['$15', '$27'],
      ['$25', '$45'],
      ['$40', '$72'],
    ]) {
      const row = page.getByRole('row').filter({
        has: page.getByRole('cell', { name: values[0], exact: true }),
      });
      await row.getByRole('cell', { name: values[1], exact: true }).waitFor();
    }
    await zones.click();
    await hubPickup.click();
    await hubReturn.click();
    for (const input of [entry, pickup]) {
      assert.ok(
        await input.evaluate(
          (el) => Number.parseFloat(getComputedStyle(el).fontSize) >= 16,
        ),
        'address input should prevent iOS zoom',
      );
    }
    assert.ok(
      await page.getByRole('radio', { name: '4 days $55' }).isVisible(),
    );
    assert.ok(
      await page.getByRole('radio', { name: '1 week $65' }).isVisible(),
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
    await page.getByText('$138.24', { exact: true }).first().waitFor();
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
    await hubReturn.click();
    await page.getByText('$85.40', { exact: true }).first().waitFor();
    assert.ok(await pickup.isHidden());
    await page.getByRole('radio', { name: '2 weeks $95' }).click();
    await page.getByText('$117.43', { exact: true }).first().waitFor();
    await page.screenshot({
      path: join(output, width + '-hub-return.png'),
      fullPage: true,
    });
    const party = page.getByRole('radio', {
      name: /party tables & chairs.*chairs \$3\.25/i,
    });
    await party.click();
    await page
      .getByRole('button', { name: /^16 guests, /, pressed: true })
      .waitFor();
    await page.getByText(/Party dates run Friday through Sunday/).waitFor();
    const partyHub = page.getByRole('switch', { name: /pick up and return/i });
    assert.equal(await partyHub.getAttribute('aria-checked'), 'true');
    await page
      .getByText('$35 equipment minimum for pick-up and return.')
      .waitFor();
    await page.getByText('$115.29', { exact: true }).first().waitFor();
    await partyHub.click();
    await page.getByText('$50 equipment minimum for delivery.').waitFor();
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
    await page.getByText('$224.18', { exact: true }).first().waitFor();
    await page.getByText('Tax', { exact: true }).waitFor();
    for (const stop of ['Delivery', 'Collection']) {
      const line = page
        .locator('.line')
        .filter({ hasText: stop + ' (paired rate)' });
      await line.getByText('$51.00', { exact: true }).waitFor();
      await line.getByText(/6 mi beyond the 20 mi zone/).waitFor();
    }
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
    await page
      .getByRole('region', { name: 'Your schedule' })
      .getByText(pick.label)
      .first()
      .waitFor();
    const hold = page.getByRole('button', { name: 'Hold these dates' });
    assert.ok(await hold.isDisabled());
    if (width < 850) await assertDocked(hold, 'hold dates CTA');
    if (!preview) {
      let reviewQuote;
      await context.route('**/api/quote', (route) => {
        reviewQuote = smokeQuote(route.request().postDataJSON(), true);
        return route.fulfill({ json: reviewQuote });
      });
      await page.evaluate(() => {
        sessionStorage.clear();
        localStorage.clear();
      });
      await page.goto(origin);
      await page.getByText('$69.39', { exact: true }).first().waitFor();
      await hubPickup.click();
      await entry.fill('dropoff test');
      await page.getByRole('option', { name: drop.label }).click();
      await page.getByText('Estimated total, including tax').waitFor();
      const disclosure = page.getByText(/Nothing is charged until we confirm/);
      await disclosure.waitFor();
      assert.notEqual(reviewQuote.depositCents, reviewQuote.dueLaterCents);
      assert.ok(
        (await disclosure.innerText()).includes(
          'If confirmed, $' +
            (reviewQuote.depositCents / 100).toFixed(2).replace(/\.00$/, '') +
            ' deposit and $' +
            (reviewQuote.dueLaterCents / 100).toFixed(2).replace(/\.00$/, '') +
            ' balance.',
        ),
      );
      assert.equal(await page.getByText(/deposit today/i).count(), 0);
      await page.getByText('Tax', { exact: true }).waitFor();
      const reviewAction = page.getByRole('button', {
        name: /Pick dates.*confirm/,
      });
      if (width < 850) await assertDocked(reviewAction, 'review CTA');
    }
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
    for (const width of [320, 390, 768, 1280]) {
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
