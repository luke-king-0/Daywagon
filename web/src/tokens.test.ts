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
