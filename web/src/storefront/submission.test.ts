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
  it('reuses a party attempt on retry and issues a new id for a replacement hold', () => {
    const party = {
      ...REQ,
      product: 'party',
      plan: 'party-weekend',
      items: { chairs: 24, tables6: 4 },
    };
    const first = submissionIdFor(party);
    expect(
      submissionIdFor({ ...party, items: { ...party.items } } as typeof party),
    ).toBe(first);
    const amended = {
      ...party,
      holdId: 'new-hold',
      items: { chairs: 25, tables6: 4 },
    };
    expect(submissionIdFor(amended)).not.toBe(first);
  });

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

describe('legacy sessionStorage entry', () => {
  const legacyBody = {
    ...REQ,
    notes: 'gate code 1234',
    agreedTerms: true,
  };

  it('keeps its id, becomes {id, digest} and drops the raw contact', () => {
    sessionStorage.setItem(
      'readyborrow.submission',
      JSON.stringify({ key: JSON.stringify(legacyBody), id: 'legacy-id' }),
    );
    expect(
      submissionIdFor({ ...REQ, notes: 'gate code 1234' } as AttemptRequest),
    ).toBe('legacy-id');
    const raw = sessionStorage.getItem('readyborrow.submission') ?? '';
    expect(JSON.parse(raw)).toEqual({
      id: 'legacy-id',
      digest: requestDigest({ ...REQ, notes: 'gate code 1234' }),
    });
    expect(raw).not.toContain('pat@example.com');
    expect(raw).not.toContain('555');
    expect(raw).not.toContain('gate code');
  });

  it('gives a changed request a new id after migrating', () => {
    sessionStorage.setItem(
      'readyborrow.submission',
      JSON.stringify({ key: JSON.stringify(legacyBody), id: 'legacy-id' }),
    );
    expect(
      submissionIdFor({ ...REQ, plan: '2w', notes: 'gate code 1234' }),
    ).not.toBe('legacy-id');
  });

  it('drops an entry it cannot read, rather than leave its contact behind', () => {
    sessionStorage.setItem(
      'readyborrow.submission',
      JSON.stringify({ key: '{"contact":"pat@example.com"', id: 'legacy-id' }),
    );
    const id = submissionIdFor(REQ);
    expect(id).not.toBe('legacy-id');
    expect(sessionStorage.getItem('readyborrow.submission')).not.toContain(
      'pat@example.com',
    );
  });
});
