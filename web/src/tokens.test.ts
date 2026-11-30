import { describe, expect, it } from 'vitest';
import { COLOR_FALLBACKS } from './map';
import css from './styles.css?raw';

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

describe('Porch Light contrast', () => {
  it.each([
    ['--white', '--drop', 4.5],
    ['--white', '--pickup', 4.5],
    ['--map-drop', '--map-casing', 3],
    ['--map-free', '--map-casing', 3],
    ['--map-paid', '--map-casing', 3],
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
