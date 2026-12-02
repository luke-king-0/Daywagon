// WebAuthn glue. The server speaks JSON with base64url fields; the browser wants ArrayBuffers.

export function b64urlToBuffer(value: string): ArrayBuffer {
  const b64 = value.replace(/-/g, '+').replace(/_/g, '/');
  const padded = b64 + '='.repeat((4 - (b64.length % 4)) % 4);
  const bin = atob(padded);
  const bytes = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
  return bytes.buffer;
}

export function bufferToB64url(buf: ArrayBuffer | ArrayBufferView): string {
  const bytes =
    buf instanceof ArrayBuffer
      ? new Uint8Array(buf)
      : new Uint8Array(buf.buffer, buf.byteOffset, buf.byteLength);
  let bin = '';
  for (const b of bytes) bin += String.fromCharCode(b);
  return btoa(bin).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
}

interface DescriptorJSON {
  id: string;
  type: string;
  transports?: string[];
}

function descriptors(list: DescriptorJSON[] | undefined) {
  return list?.map((d) => ({
    ...d,
    id: b64urlToBuffer(d.id),
  })) as PublicKeyCredentialDescriptor[] | undefined;
}

// go-webauthn answers {publicKey: {...}}; accept the bare form too.
function inner<T>(options: unknown): T {
  const o = options as { publicKey?: T };
  return (o.publicKey ?? o) as T;
}

export function creationOptions(
  options: unknown,
): PublicKeyCredentialCreationOptions {
  const o = inner<
    Record<string, unknown> & {
      challenge: string;
      user: { id: string };
      excludeCredentials?: DescriptorJSON[];
    }
  >(options);
  return {
    ...o,
    challenge: b64urlToBuffer(o.challenge),
    user: { ...o.user, id: b64urlToBuffer(o.user.id) },
    excludeCredentials: descriptors(o.excludeCredentials),
  } as unknown as PublicKeyCredentialCreationOptions;
}

export function requestOptions(
  options: unknown,
): PublicKeyCredentialRequestOptions {
  const o = inner<
    Record<string, unknown> & {
      challenge: string;
      allowCredentials?: DescriptorJSON[];
    }
  >(options);
  return {
    ...o,
    challenge: b64urlToBuffer(o.challenge),
    allowCredentials: descriptors(o.allowCredentials),
  } as unknown as PublicKeyCredentialRequestOptions;
}

// The credential as the server's parser expects it: every buffer base64url-encoded.
export function credentialToJSON(cred: PublicKeyCredential): unknown {
  const r = cred.response as AuthenticatorAttestationResponse &
    AuthenticatorAssertionResponse;
  const response: Record<string, unknown> = {
    clientDataJSON: bufferToB64url(r.clientDataJSON),
  };
  if (r.attestationObject) {
    response.attestationObject = bufferToB64url(r.attestationObject);
    if (typeof r.getTransports === 'function')
      response.transports = r.getTransports();
  }
  if (r.authenticatorData) {
    response.authenticatorData = bufferToB64url(r.authenticatorData);
    response.signature = bufferToB64url(r.signature);
    if (r.userHandle) response.userHandle = bufferToB64url(r.userHandle);
  }
  return {
    id: cred.id,
    rawId: bufferToB64url(cred.rawId),
    type: cred.type,
    authenticatorAttachment: cred.authenticatorAttachment ?? undefined,
    clientExtensionResults: cred.getClientExtensionResults?.() ?? {},
    response,
  };
}

// What went wrong with a passkey prompt. The browser's own error stays in cause, with its name.
//   unsupported: no WebAuthn here
//   cancelled:   the person dismissed the prompt (NotAllowedError)
//   failed:      anything else, including options the server sent that the browser can't use
export class PasskeyError extends Error {
  constructor(
    public kind: 'unsupported' | 'cancelled' | 'failed',
    cause?: unknown,
  ) {
    super(kind, { cause });
  }
}

function credentials(): CredentialsContainer {
  if (typeof navigator === 'undefined' || !navigator.credentials)
    throw new PasskeyError('unsupported');
  return navigator.credentials;
}

// Converts the server's options. A bad shape is a failure, not a cancel.
function build<T>(make: () => T): T {
  try {
    return make();
  } catch (e) {
    throw new PasskeyError('failed', e);
  }
}

async function ceremony(run: () => Promise<Credential | null>) {
  let cred: Credential | null;
  try {
    cred = await run();
  } catch (e) {
    const cancelled =
      (e as { name?: string } | null)?.name === 'NotAllowedError';
    throw new PasskeyError(cancelled ? 'cancelled' : 'failed', e);
  }
  if (!cred) throw new PasskeyError('cancelled');
  return credentialToJSON(cred as PublicKeyCredential);
}

export async function createPasskey(options: unknown): Promise<unknown> {
  const c = credentials();
  const publicKey = build(() => creationOptions(options));
  return ceremony(() => c.create({ publicKey }));
}

export async function getPasskey(options: unknown): Promise<unknown> {
  const c = credentials();
  const publicKey = build(() => requestOptions(options));
  return ceremony(() => c.get({ publicKey }));
}
