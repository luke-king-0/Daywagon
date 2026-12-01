import { afterEach, describe, expect, it } from 'vitest';
import {
  clearSubmission,
  requestDigest,
  sha256Hex,
  submissionIdFor,
  type AttemptRequest,
} from './submission';

const REQ: AttemptRequest = {
  holdId: 'h1',
  plan: '1w',
  selfReturn: false,
  addOns: { bigTotes: 1, smallTotes: 0, dollies: 0 },
  dropoff: { placeId: 'd1' },
  pickup: { placeId: 'p1' },
  contact: {
    name: 'Pat Lee',
    phone: '(513) 555-0142',
    email: 'pat@example.com',
  },
  termsVersion: 'v1',
};

afterEach(() => {
  sessionStorage.clear();
  clearSubmission();
});

describe('sha256Hex', () => {
  it('matches the standard test vectors', () => {
    expect(sha256Hex('')).toBe(
      'e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855',
    );
    expect(sha256Hex('abc')).toBe(
      'ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad',
    );
    expect(
      sha256Hex('abcdbcdecdefdefgefghfghighijhijkijkljklmklmnlmnomnopnopq'),
    ).toBe('248d6a61d20638b8e5c026930c3e6039a33ce45964ff2167f6ecedd419db06c1');
    expect(sha256Hex('é'.repeat(100))).toHaveLength(64);
  });
});

describe('requestDigest', () => {
  it('ignores formatting of the contact and the spelling of dates', () => {
    const same = requestDigest({
      ...REQ,
      contact: {
        name: ' Pat Lee ',
        phone: '+1 513 555 0142',
        email: ' PAT@example.com',
      },
      notes: '  ',
    });
    expect(same).toBe(requestDigest(REQ));
    expect(requestDigest({ ...REQ, ...{ dropoffDate: '2026-12-05' } })).toBe(
      requestDigest(REQ),
    );
  });

  it('changes with the details that make a different request', () => {
    const base = requestDigest(REQ);
    expect(requestDigest({ ...REQ, notes: 'side door' })).not.toBe(base);
    expect(requestDigest({ ...REQ, holdId: 'h2' })).not.toBe(base);
    expect(
      requestDigest({
        ...REQ,
        contact: { ...REQ.contact, phone: '5135550143' },
      }),
    ).not.toBe(base);
  });
});

describe('submissionIdFor', () => {
  it('stores the id and digest only', () => {
    const id = submissionIdFor(REQ);
    expect(
      JSON.parse(sessionStorage.getItem('readyborrow.submission')!),
    ).toEqual({
      id,
      digest: requestDigest(REQ),
    });
  });
});
