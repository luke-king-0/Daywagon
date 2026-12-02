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
const hub = { lat: 39.028, lng: -84.218 };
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
  addOns: [],
  version: 'smoke',
  termsVersion: '2026-12-01.draft',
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
      const { label, placeId } =
        url.searchParams.get('q') === 'pickup test' ? pick : drop;
      return route.fulfill({ json: { suggestions: [{ label, placeId }] } });
    }
    case '/api/places/drop':
      return route.fulfill({ json: drop });
    case '/api/places/pick':
      return route.fulfill({ json: pick });
    case '/api/map-config':
      return route.fulfill({
        json: { stage: 'local', hub, styleUrl: origin + '/mock-map.json' },
      });
    case '/mock-map.json':
      assert.equal(url.searchParams.get('color-scheme'), 'Dark');
      return route.fulfill({
        json: {
          version: 8,
          sources: {},
          layers: [
            {
              id: 'background',
              type: 'background',
              paint: { 'background-color': '#17221e' },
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

async function assertFeeLabelsFit(map, bounds, mode) {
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
      `${stop} fee label must fit inside the ${mode} map`,
    );
  }
}

async function inspect(browser, width) {
  const height = 844;
  const context = await browser.newContext({
    viewport: { width, height },
    isMobile: true,
    hasTouch: true,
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
    await entry.fill('dropoff test');
    await page.getByRole('option', { name: drop.label }).click();
    await pickup.fill('pickup test');
    await page.getByRole('option', { name: pick.label }).click();
    await page.getByRole('heading', { name: 'Your price' }).waitFor();
    const action = page.getByRole('button', { name: 'Pick delivery dates' });
    await action.waitFor();
    const bar = await page.locator('.sticky-bar').boundingBox();
    assert.ok(
      bar && Math.abs(bar.y + bar.height - height) <= 1,
      'sticky bar should sit at the viewport bottom',
    );
    const map = page.locator('.map-box');
    const expand = page.getByRole('button', { name: /expand map/i });
    await expand.waitFor();
    const collapsed = await map.boundingBox();
    assert.ok(
      collapsed && collapsed.height > 160,
      'map must render at usable height',
    );
    await assertFeeLabelsFit(map, collapsed, 'collapsed');
    await page.screenshot({
      path: join(output, width + '-quote.png'),
      fullPage: true,
    });
    await expand.click();
    await page.getByRole('button', { name: /collapse map/i }).waitFor();
    // The map box grows before MapLibre's resize observer refits the routes.
    await page.waitForFunction(() => {
      const container = document.querySelector('.map-canvas');
      const canvas = container?.querySelector('canvas');
      return (
        canvas && Math.abs(canvas.clientHeight - container.clientHeight) <= 1
      );
    });
    const expanded = await map.boundingBox();
    assert.ok(
      expanded && expanded.height > collapsed.height,
      'expanded map should grow',
    );
    await assertFeeLabelsFit(map, expanded, 'expanded');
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
    await page.getByRole('radio', { name: '2 weeks (+$40)' }).click();
    await page.getByText('$169.73', { exact: true }).first().waitFor();
    assert.match(await savings.innerText(), /Save \$48 before tax/);
    await page.screenshot({
      path: join(output, width + '-savings.png'),
      fullPage: true,
    });
    assert.deepEqual(errors, []);
    console.log(
      width +
        'px OK (' +
        collapsed.height +
        'px → ' +
        expanded.height +
        'px map)',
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
    for (const width of [360, 390, 430]) {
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
