import { describe, expect, it } from 'vitest';
import { COLOR_FALLBACKS } from './shared/map';
import css from './styles.css?raw';
import responsive from './responsive.css?raw';

const root = /:root\s*{([^}]*)}/.exec(css)?.[1] ?? '';

function token(name: string): string | undefined {
  return new RegExp(`${name}\\s*:\\s*([^;]+);`)
    .exec(root)?.[1]
    .trim()
    .toLowerCase();
}

describe('map colour fallbacks', () => {
  for (const [name, fallback] of Object.entries(COLOR_FALLBACKS)) {
    it(`${name} matches the :root token in styles.css`, () => {
      expect(token(name)).toBe(fallback.toLowerCase());
    });
  }
});

function luminance(hex: string): number {
  const rgb = [1, 3, 5].map((offset) => {
    const s = parseInt(hex.slice(offset, offset + 2), 16) / 255;
    return s <= 0.04045 ? s / 12.92 : ((s + 0.055) / 1.055) ** 2.4;
  });
  return rgb[0] * 0.2126 + rgb[1] * 0.7152 + rgb[2] * 0.0722;
}

describe('Customer palette contrast', () => {
  it.each([
    ['--white', '--primary', 4.5],
    ['--bg', '--green', 4.5],
    ['--fg', '--sun', 4.5],
    ['--sun', '--green', 3],
    ['--focus', '--bg', 3],
    ['--muted', '--bg', 4.5],
    ['--white', '--drop', 4.5],
    ['--white', '--pickup', 4.5],
    ['--map-drop', '--map-casing', 3],
    ['--map-drop-line', '--map-casing', 3],
    ['--map-collection-line', '--map-casing', 3],
    ['--muted-pin', '--map-casing', 3],
    ['--field-border', '--surface', 3],
    ['--field-border', '--bg', 3],
    ['--gray-500', '--surface', 3],
  ])('%s against %s meets %s:1', (foreground, background, minimum) => {
    const a = luminance(token(foreground) ?? '');
    const b = luminance(token(background) ?? '');
    expect(
      (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05),
    ).toBeGreaterThanOrEqual(minimum);
  });
});

describe('18b-W3 layout and target rules', () => {
  const w3 = responsive.slice(responsive.indexOf('/* 18b-W3 */'));

  it('includes landscape height media query unsticking the bar and capping the map', () => {
    expect(w3).toContain('@media (max-height: 500px)');
    expect(w3).toMatch(/\.sticky-bar[\s\S]*?position:\s*static;/);
    expect(w3).toContain('55svh');
  });

  it('enforces >= 44px map zoom and footer targets, scrollable suggestions, and readable FAQ width', () => {
    expect(w3).toMatch(
      /\.map-box \.maplibregl-ctrl-group button\s*\{[^}]*width:\s*44px;[^}]*height:\s*44px;/,
    );
    expect(w3).toMatch(
      /\.footer-links a\s*\{[^}]*min-width:\s*44px;[^}]*min-height:\s*44px;/,
    );
    expect(w3).toMatch(/\.suggestions\s*\{[^}]*overflow-y:\s*auto;/);
    expect(w3).toMatch(/\.faq\s*\{[^}]*max-width:\s*46rem;/);
  });

  it('aligns tablet quote flow, prevents desktop duplicate illustration and stretched checklist', () => {
    expect(w3).toContain('@media (min-width: 700px) and (max-width: 1023px)');
    expect(w3).toContain('.customer-shell:has(.hero-art) .included .kit-art');
    expect(w3).toMatch(/\.included\s*\{[^}]*align-items:\s*start;/);
  });
});
