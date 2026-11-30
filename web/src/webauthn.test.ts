import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  b64urlToBuffer,
  bufferToB64url,
  creationOptions,
  createPasskey,
  credentialToJSON,
  getPasskey,
  PasskeyError,
  requestOptions,
} from './webauthn';

const bytes = (b: ArrayBuffer) => Array.from(new Uint8Array(b));

describe('base64url helpers', () => {
  it('decodes known values, with and without padding', () => {
    expect(bytes(b64urlToBuffer('aGVsbG8'))).toEqual([104, 101, 108, 108, 111]);
    expect(bytes(b64urlToBuffer('aGVsbG8='))).toEqual([
      104, 101, 108, 108, 111,
    ]);
  });

  it('uses the URL-safe alphabet and no padding', () => {
    const buf = new Uint8Array([251, 255, 254]).buffer;
    expect(bufferToB64url(buf)).toBe('-__-');
    expect(bytes(b64urlToBuffer('-__-'))).toEqual([251, 255, 254]);
    expect(bufferToB64url(new Uint8Array([1]).buffer)).toBe('AQ');
  });

  it('round-trips every length and accepts typed-array views', () => {
    for (let n = 0; n < 40; n++) {
      const src = Uint8Array.from({ length: n }, (_, i) => (i * 37 + 11) % 256);
      expect(bytes(b64urlToBuffer(bufferToB64url(src.buffer)))).toEqual(
        Array.from(src),
      );
    }
    const view = new Uint8Array([9, 1, 2, 3]).subarray(1);
    expect(bufferToB64url(view)).toBe('AQID');
  });
});

describe('options conversion', () => {
  it('turns the creation options fields into buffers', () => {
    const o = creationOptions({
      publicKey: {
        challenge: 'AQID',
        rp: { name: 'RB' },
        user: { id: 'BAU', name: 'owner', displayName: 'Owner' },
        excludeCredentials: [{ id: 'Bg', type: 'public-key' }],
      },
    });
    expect(bytes(o.challenge as ArrayBuffer)).toEqual([1, 2, 3]);
    expect(bytes(o.user.id as ArrayBuffer)).toEqual([4, 5]);
    expect(o.user.name).toBe('owner');
    expect(bytes(o.excludeCredentials![0].id as ArrayBuffer)).toEqual([6]);
  });

  it('turns the request options fields into buffers, with or without a wrapper', () => {
    const wrapped = requestOptions({
      publicKey: {
        challenge: 'AQID',
        allowCredentials: [{ id: 'Bw', type: 'public-key' }],
      },
    });
    expect(bytes(wrapped.challenge as ArrayBuffer)).toEqual([1, 2, 3]);
    expect(bytes(wrapped.allowCredentials![0].id as ArrayBuffer)).toEqual([7]);
    const bare = requestOptions({ challenge: 'AQID' });
    expect(bytes(bare.challenge as ArrayBuffer)).toEqual([1, 2, 3]);
    expect(bare.allowCredentials).toBeUndefined();
  });
});

describe('credentialToJSON', () => {
  it('encodes an attestation', () => {
    const json = credentialToJSON({
      id: 'abc',
      rawId: new Uint8Array([1, 2, 3]).buffer,
      type: 'public-key',
      authenticatorAttachment: 'platform',
      getClientExtensionResults: () => ({}),
      response: {
        clientDataJSON: new Uint8Array([1]).buffer,
        attestationObject: new Uint8Array([2]).buffer,
        getTransports: () => ['internal'],
      },
    } as unknown as PublicKeyCredential);
    expect(json).toMatchObject({
      id: 'abc',
      rawId: 'AQID',
      type: 'public-key',
      response: {
        clientDataJSON: 'AQ',
        attestationObject: 'Ag',
        transports: ['internal'],
      },
    });
  });

  it('encodes an assertion', () => {
    const json = credentialToJSON({
      id: 'abc',
      rawId: new Uint8Array([1]).buffer,
      type: 'public-key',
      getClientExtensionResults: () => ({}),
      response: {
        clientDataJSON: new Uint8Array([1]).buffer,
        authenticatorData: new Uint8Array([2]).buffer,
        signature: new Uint8Array([3]).buffer,
        userHandle: new Uint8Array([4]).buffer,
      },
    } as unknown as PublicKeyCredential);
    expect(json).toMatchObject({
      response: {
        authenticatorData: 'Ag',
        signature: 'Aw',
        userHandle: 'BA',
      },
    });
  });
});

type Failure = PasskeyError & { cause: { name: string } };
const failure = (p: Promise<unknown>) =>
  p.then(
    () => {
      throw new Error('expected a rejection');
    },
    (e) => e as Failure,
  );

describe('passkey ceremonies', () => {
  const options = {
    publicKey: {
      challenge: 'AQID',
      rp: { name: 'RB' },
      user: { id: 'BAU', name: 'o', displayName: 'o' },
    },
  };
  const stubCredentials = (value: unknown) =>
    Object.defineProperty(navigator, 'credentials', {
      value,
      configurable: true,
    });
  afterEach(() => stubCredentials(undefined));

  it('treats NotAllowedError as a cancel and keeps the original as the cause', async () => {
    const err = new DOMException('no', 'NotAllowedError');
    stubCredentials({ create: vi.fn().mockRejectedValue(err) });
    const e = await failure(createPasskey(options));
    expect(e).toBeInstanceOf(PasskeyError);
    expect(e.kind).toBe('cancelled');
    expect(e.cause).toBe(err);
    expect(e.cause.name).toBe('NotAllowedError');
  });

  it('reports other errors as a failure with the cause', async () => {
    const err = new DOMException('boom', 'InvalidStateError');
    stubCredentials({ get: vi.fn().mockRejectedValue(err) });
    const e = await failure(getPasskey({ publicKey: { challenge: 'AQID' } }));
    expect(e.kind).toBe('failed');
    expect(e.cause.name).toBe('InvalidStateError');
  });

  it('reports malformed server options as a failure, without calling the browser', async () => {
    const create = vi.fn();
    stubCredentials({ create });
    const e = await failure(createPasskey({ publicKey: { rp: {} } }));
    expect(e.kind).toBe('failed');
    expect(e.cause).toBeInstanceOf(Error);
    expect(create).not.toHaveBeenCalled();
  });

  it('treats a null credential as a cancel and a missing API as unsupported', async () => {
    stubCredentials({ create: vi.fn().mockResolvedValue(null) });
    expect((await failure(createPasskey(options))).kind).toBe('cancelled');
    stubCredentials(undefined);
    expect((await failure(createPasskey(options))).kind).toBe('unsupported');
  });
});
