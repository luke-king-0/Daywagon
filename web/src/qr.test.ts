import { describe, expect, it } from 'vitest';
import { qrMatrix, qrPath, rsRemainder } from './qr';

// The 15 format bits, read from the copy around the top-left finder.
function formatBits(m: boolean[][]): number {
  const at = [
    [8, 0],
    [8, 1],
    [8, 2],
    [8, 3],
    [8, 4],
    [8, 5],
    [8, 7],
    [8, 8],
    [7, 8],
    [5, 8],
    [4, 8],
    [3, 8],
    [2, 8],
    [1, 8],
    [0, 8],
  ]; // [x, y] for bits 0..14
  return at.reduce((v, [x, y], i) => v | ((m[y][x] ? 1 : 0) << i), 0);
}

function validFormat(bits: number): boolean {
  let rem = bits ^ 0x5412;
  for (let i = 14; i >= 10; i--) if ((rem >>> i) & 1) rem ^= 0x537 << (i - 10);
  return rem === 0;
}

describe('qr', () => {
  it('computes Reed-Solomon codewords (the HELLO WORLD 1-M example)', () => {
    const data = [
      32, 91, 11, 120, 209, 114, 220, 77, 67, 64, 236, 17, 236, 17, 236, 17,
    ];
    expect(rsRemainder(data, 10)).toEqual([
      196, 35, 39, 119, 235, 215, 231, 226, 93, 23,
    ]);
  });

  it('sizes the code by the text length', () => {
    expect(qrMatrix('hi')).toHaveLength(21);
    expect(qrMatrix('x'.repeat(30))).toHaveLength(25);
    expect(qrMatrix('x'.repeat(250)).length).toBeGreaterThan(50);
    expect(() => qrMatrix('x'.repeat(300))).toThrow(RangeError);
  });

  it('draws finder patterns, timing and a valid format word', () => {
    const link =
      'https://example.cloudfront.net/#/admin/enrol?token=' + 'a'.repeat(43);
    const m = qrMatrix(link);
    const n = m.length;
    for (const [ox, oy] of [
      [0, 0],
      [n - 7, 0],
      [0, n - 7],
    ]) {
      expect(m[oy][ox]).toBe(true);
      expect(m[oy + 3][ox + 3]).toBe(true);
      expect(m[oy + 1][ox + 1]).toBe(false);
      expect(m[oy + 6][ox + 6]).toBe(true);
    }
    expect(m[6][8]).toBe(true);
    expect(m[6][9]).toBe(false);
    expect(m[n - 8][8]).toBe(true); // the always-dark module
    expect(validFormat(formatBits(m))).toBe(true);
  });

  it('is deterministic and gives an svg path', () => {
    expect(qrMatrix('same')).toEqual(qrMatrix('same'));
    const { path, size } = qrPath('hi');
    expect(size).toBe(29);
    expect(path.startsWith('M')).toBe(true);
  });
});
