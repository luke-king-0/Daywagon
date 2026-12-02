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

  // Reads the data back out of a version 6 code with its own reader (two blocks), then checks the bytes and that
  // each block's Reed-Solomon codewords are the ones the data implies.
  it('round-trips the bytes of a multi-block code', () => {
    const text =
      'https://d2yrxmkwct0uh0.cloudfront.net/#/admin/enrol?token=' +
      'Qz9-_'.repeat(12);
    expect(new TextEncoder().encode(text).length).toBeGreaterThan(106);
    const m = qrMatrix(text);
    const n = m.length;
    expect(n).toBe(41); // version 6

    const mask = ((formatBits(m) ^ 0x5412) >>> 10) & 7;
    const masks = [
      (x: number, y: number) => (x + y) % 2 === 0,
      (_x: number, y: number) => y % 2 === 0,
      (x: number) => x % 3 === 0,
      (x: number, y: number) => (x + y) % 3 === 0,
      (x: number, y: number) =>
        (Math.floor(x / 3) + Math.floor(y / 2)) % 2 === 0,
      (x: number, y: number) => ((x * y) % 2) + ((x * y) % 3) === 0,
      (x: number, y: number) => (((x * y) % 2) + ((x * y) % 3)) % 2 === 0,
      (x: number, y: number) => (((x + y) % 2) + ((x * y) % 3)) % 2 === 0,
    ];
    const reserved = (x: number, y: number) =>
      (x < 9 && y < 9) ||
      (x >= n - 8 && y < 9) ||
      (x < 9 && y >= n - 8) ||
      x === 6 ||
      y === 6 ||
      (Math.abs(x - 34) <= 2 && Math.abs(y - 34) <= 2);

    const bits: number[] = [];
    for (let right = n - 1; right >= 1; right -= 2) {
      if (right === 6) right = 5;
      for (let vert = 0; vert < n; vert++) {
        for (let j = 0; j < 2; j++) {
          const x = right - j;
          const y = ((right + 1) & 2) === 0 ? n - 1 - vert : vert;
          if (!reserved(x, y)) bits.push(m[y][x] !== masks[mask](x, y) ? 1 : 0);
        }
      }
    }
    const words: number[] = [];
    for (let i = 0; i + 8 <= bits.length; i += 8)
      words.push(bits.slice(i, i + 8).reduce((v, b) => (v << 1) | b, 0));
    expect(words.length).toBe(172);

    // Two blocks of 68 data and 18 check codewords, interleaved.
    const blocks = [0, 1].map((j) => ({
      data: Array.from({ length: 68 }, (_, i) => words[i * 2 + j]),
      ecc: Array.from({ length: 18 }, (_, i) => words[136 + i * 2 + j]),
    }));
    for (const b of blocks) expect(rsRemainder(b.data, 18)).toEqual(b.ecc);

    const data = [...blocks[0].data, ...blocks[1].data];
    const stream = data.flatMap((w) =>
      Array.from({ length: 8 }, (_, i) => (w >> (7 - i)) & 1),
    );
    const take = (from: number, len: number) =>
      stream.slice(from, from + len).reduce((v, b) => (v << 1) | b, 0);
    expect(take(0, 4)).toBe(0b0100);
    const len = take(4, 8);
    const out = Array.from({ length: len }, (_, i) => take(12 + i * 8, 8));
    expect(new TextDecoder().decode(new Uint8Array(out))).toBe(text);
  });
});
