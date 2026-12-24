import { api, ApiError, type PasskeySupport, type User } from "./api";

// Binary fields cross the API as base64url, which the browser's own decoder
// does not read.
function encode(b: ArrayBuffer | null): string {
  let s = "";
  for (const x of new Uint8Array(b ?? new ArrayBuffer(0))) s += String.fromCharCode(x);
  return btoa(s).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

function decode(s: string): Uint8Array<ArrayBuffer> {
  const raw = atob(s.replace(/-/g, "+").replace(/_/g, "/"));
  const out = new Uint8Array(raw.length);
  for (let i = 0; i < raw.length; i++) out[i] = raw.charCodeAt(i);
  return out;
}

/** Why passkeys cannot be used on this page, or "" when they can. */
export function passkeyProblem(support?: PasskeySupport): string {
  if (!support) return "Passkeys are not available.";
  if (!support.available) return `Not available here: ${support.reason}.`;
  if (support.origin !== window.location.origin) return `Passkeys work only at ${support.origin}.`;
  if (!window.PublicKeyCredential) return "This browser does not support passkeys.";
  return "";
}

/** A name for a passkey made on this device, such as "Chrome on Android". */
export function deviceName(): string {
  const ua = navigator.userAgent;
  const find = (names: [RegExp, string][]) => names.find(([re]) => re.test(ua))?.[1];
  const browser = find([[/Edg/, "Edge"], [/OPR\//, "Opera"], [/Firefox|FxiOS/, "Firefox"], [/Chrome|CriOS/, "Chrome"], [/Safari/, "Safari"]]);
  const system = find([[/Android/, "Android"], [/iPhone/, "iPhone"], [/iPad/, "iPad"], [/Mac OS X/, "Mac"], [/Windows/, "Windows"], [/Linux/, "Linux"]]);
  return [browser, system].filter(Boolean).join(" on ") || "Passkey";
}

// The browser reports a cancelled prompt, a timeout and "no passkey here" all
// as NotAllowedError, on purpose, so the message cannot say which it was.
function explain(err: any, cancelled: string): Error {
  if (err instanceof ApiError) return err;
  if (err?.name === "NotAllowedError" || err?.name === "AbortError") return new Error(cancelled);
  if (err?.name === "InvalidStateError") return new Error("This device already has a passkey for your account.");
  return new Error(err?.message || cancelled);
}

export async function createPasskey(user: User, name: string) {
  const o = await api.passkeyAddBegin();
  let cred: PublicKeyCredential | null;
  try {
    cred = await navigator.credentials.create({
      publicKey: {
        challenge: decode(o.challenge),
        rp: { id: o.rpId, name: "FileYard" },
        user: { id: decode(o.userHandle), name: user.email, displayName: user.displayName || user.email },
        pubKeyCredParams: o.algorithms.map((alg) => ({ type: "public-key", alg })),
        excludeCredentials: o.exclude.map((id) => ({ type: "public-key", id: decode(id) })),
        authenticatorSelection: { residentKey: "required", requireResidentKey: true, userVerification: "required" },
        attestation: "none",
      },
    }) as PublicKeyCredential | null;
  } catch (err) {
    throw explain(err, "No passkey was created.");
  }
  if (!cred) throw new Error("No passkey was created.");
  const res = cred.response as AuthenticatorAttestationResponse;
  const publicKey = res.getPublicKey?.();
  if (!publicKey) throw new Error("This browser is too old to register a passkey here.");
  return api.passkeyAdd({
    name,
    clientDataJSON: encode(res.clientDataJSON),
    authenticatorData: encode(res.getAuthenticatorData()),
    publicKey: encode(publicKey),
  });
}

async function sign(o: { challenge: string; rpId: string; allow?: string[] }) {
  let cred: PublicKeyCredential | null;
  try {
    cred = await navigator.credentials.get({
      publicKey: {
        challenge: decode(o.challenge),
        rpId: o.rpId,
        allowCredentials: (o.allow ?? []).map((id) => ({ type: "public-key", id: decode(id) })),
        userVerification: "required",
      },
    }) as PublicKeyCredential | null;
  } catch (err) {
    throw explain(err, "No passkey was used.");
  }
  if (!cred) throw new Error("No passkey was used.");
  const res = cred.response as AuthenticatorAssertionResponse;
  return {
    credentialId: encode(cred.rawId),
    clientDataJSON: encode(res.clientDataJSON),
    authenticatorData: encode(res.authenticatorData),
    signature: encode(res.signature),
  };
}

/** Asks the browser to stop offering a passkey this server no longer accepts. */
export async function forgetPasskey(rpId: string, credentialId: string) {
  try {
    await (window.PublicKeyCredential as any)?.signalUnknownCredential?.({ rpId, credentialId });
  } catch {
    // Only some browsers support it, and nothing depends on it.
  }
}

export async function signInWithPasskey() {
  const o = await api.passkeyLoginBegin();
  const signed = await sign(o);
  try {
    return await api.passkeyLogin(signed);
  } catch (err) {
    if (err instanceof ApiError && err.body?.unknownPasskey) await forgetPasskey(o.rpId, signed.credentialId);
    throw err;
  }
}

export async function confirmWithPasskey() {
  await api.passkeyReauth(await sign(await api.passkeyReauthBegin()));
}
