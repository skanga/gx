// Adapted from vercel-labs/fx. See notices/fx-LICENSE.
import { hostFetch, pkceChallenge, randomSecret, readSignInAddress, signInError, wait } from "./oauth.mjs";

const chatgptIssuer = "https://auth.openai.com";
const chatgptClientId = "app_EMoamEEZ73f0CkXaXp7hrann";
const maxTokenBytes = 64 * 1024;
const encoder = new TextEncoder();

const redirectUri = "http://localhost:1455/auth/callback";
const deviceRedirectUri = `${chatgptIssuer}/deviceauth/callback`;
const scope = "openid profile email offline_access api.connectors.read api.connectors.invoke";
const deviceCodeLifetimeMs = 15 * 60 * 1000;

/** A non-empty, bounded credential field, or undefined when optional and absent. */
function tokenString(value, name, required, label) {
  if (value === undefined && !required) return undefined;
  if (typeof value !== "string" || value.length === 0) {
    throw new TypeError(`${label} credentials ${name} must be a non-empty string`);
  }
  if (encoder.encode(value).length > maxTokenBytes) {
    throw new RangeError(`${label} credentials ${name} exceeds ${maxTokenBytes} bytes`);
  }
  return value;
}

/** The claims of a JWT, or null when it is not one. Does not verify it. */
function jwtClaims(token) {
  const part = typeof token === "string" ? token.split(".")[1] : undefined;
  if (!part) return null;
  try {
    const base64 = part.replace(/-/g, "+").replace(/_/g, "/").padEnd(Math.ceil(part.length / 4) * 4, "=");
    const binary = atob(base64);
    const bytes = Uint8Array.from(binary, (char) => char.charCodeAt(0));
    const claims = JSON.parse(new TextDecoder().decode(bytes));
    return claims && typeof claims === "object" ? claims : null;
  } catch {
    return null;
  }
}

/**
 * Validates credentials from the host. `accountId` and `expiresAt` default to
 * the access token's claims.
 * Returns a new object.
 */
function normalizeChatgptCredentials(value) {
  const label = "ChatGPT";
  if (!value || typeof value !== "object" || Array.isArray(value)) {
    throw new TypeError("credentials() must return { accessToken, refreshToken?, accountId?, expiresAt? }");
  }
  const accessToken = tokenString(value.accessToken, "accessToken", true, label);
  const refreshToken = tokenString(value.refreshToken, "refreshToken", false, label);
  const claims = jwtClaims(accessToken);
  const accountId = value.accountId === undefined ? claims?.["https://api.openai.com/auth"]?.chatgpt_account_id : tokenString(value.accountId, "accountId", true, label);
  if (typeof accountId !== "string" || accountId.length === 0) {
    throw new TypeError(`${label} credentials need an accountId; it was not in the access token`);
  }
  let expiresAt = value.expiresAt;
  if (expiresAt === undefined && Number.isFinite(claims?.exp)) expiresAt = claims.exp * 1000;
  if (expiresAt !== undefined && !Number.isFinite(expiresAt)) {
    throw new TypeError(`${label} credentials expiresAt must be milliseconds since the epoch`);
  }
  return { accessToken, ...(refreshToken === undefined ? {} : { refreshToken }), accountId, ...(expiresAt === undefined ? {} : { expiresAt }) };
}

/**
 * Exchanges a refresh token at OpenAI. Keeps the old refresh token when the
 * response does not rotate it.
 */
async function refreshChatgptCredentials(credentials, { fetch, signal } = {}) {
  if (credentials.refreshToken === undefined) throw new TypeError("ChatGPT credentials have no refreshToken");
  const response = await hostFetch(fetch)(`${chatgptIssuer}/oauth/token`, {
    method: "POST",
    redirect: "error",
    headers: { "content-type": "application/json" },
    body: JSON.stringify({ client_id: chatgptClientId, grant_type: "refresh_token", refresh_token: credentials.refreshToken }),
    signal,
  });
  if (!response.ok) {
    await response.body?.cancel().catch(() => {});
    const error = new Error(`ChatGPT token refresh failed with HTTP ${response.status}`);
    error.code = "LIBFX_CHATGPT_REFRESH_FAILED";
    error.status = response.status;
    throw error;
  }
  const tokens = await response.json();
  const next = normalizeChatgptCredentials({
    accessToken: tokens.access_token,
    refreshToken: tokens.refresh_token ?? credentials.refreshToken,
    ...(Number.isFinite(tokens.expires_in) ? { expiresAt: Date.now() + tokens.expires_in * 1000 } : {}),
  });
  return next.accountId === credentials.accountId ? next : { ...next, accountId: credentials.accountId };
}

/** Starts a sign-in. Keep the result on the server: `verifier` is secret. */
export async function startSignIn() {
  const verifier = randomSecret();
  const state = randomSecret();
  const challenge = await pkceChallenge(verifier);
  const url = new URL(`${chatgptIssuer}/oauth/authorize`);
  for (const [key, value] of Object.entries({
    response_type: "code",
    client_id: chatgptClientId,
    redirect_uri: redirectUri,
    scope,
    code_challenge: challenge,
    code_challenge_method: "S256",
    id_token_add_organizations: "true",
    codex_cli_simplified_flow: "true",
    state,
    originator: "gx",
  })) url.searchParams.set(key, value);
  return { url: url.href, state, verifier };
}

async function exchangeCode({ code, verifier, redirect, fetch, signal }) {
  const response = await hostFetch(fetch)(`${chatgptIssuer}/oauth/token`, {
    method: "POST",
    redirect: "error",
    headers: { "content-type": "application/x-www-form-urlencoded" },
    body: new URLSearchParams({ grant_type: "authorization_code", client_id: chatgptClientId, code, code_verifier: verifier, redirect_uri: redirect }).toString(),
    signal,
  });
  if (response.status === 400 || response.status === 401) {
    await response.body?.cancel().catch(() => {});
    throw signInError("LIBFX_CHATGPT_SIGN_IN_EXPIRED", "This sign-in expired or was already used. Start again.", { status: response.status });
  }
  if (!response.ok) {
    await response.body?.cancel().catch(() => {});
    throw signInError("LIBFX_CHATGPT_SIGN_IN_FAILED", `OpenAI could not finish the sign-in (HTTP ${response.status}).`, { status: response.status });
  }
  const tokens = await response.json();
  return normalizeChatgptCredentials({
    accessToken: tokens.access_token,
    refreshToken: tokens.refresh_token,
    ...(Number.isFinite(tokens.expires_in) ? { expiresAt: Date.now() + tokens.expires_in * 1000 } : {}),
  });
}

/** Finishes a sign-in from the address the user pasted. */
export async function finishSignIn(signIn, address, { fetch, signal } = {}) {
  if (!signIn || typeof signIn.state !== "string" || typeof signIn.verifier !== "string") {
    throw new TypeError("finishSignIn() needs the object startSignIn() returned");
  }
  const { code, state } = readSignInAddress(address, { prefix: "LIBFX_CHATGPT", issuer: "OpenAI", redirectUri });
  if (state !== signIn.state) {
    throw signInError("LIBFX_CHATGPT_SIGN_IN_STATE_MISMATCH", "That address is from a different sign-in. Start again and paste the address from this one.");
  }
  return exchangeCode({ code, verifier: signIn.verifier, redirect: redirectUri, fetch, signal });
}

/** Starts a device code sign-in. Show `userCode` and `verificationUrl`. */
export async function startDeviceSignIn({ fetch, signal } = {}) {
  const response = await hostFetch(fetch)(`${chatgptIssuer}/api/accounts/deviceauth/usercode`, {
    method: "POST",
    redirect: "error",
    headers: { "content-type": "application/json" },
    body: JSON.stringify({ client_id: chatgptClientId }),
    signal,
  });
  if (!response.ok) {
    await response.body?.cancel().catch(() => {});
    throw signInError("LIBFX_CHATGPT_DEVICE_CODE_UNAVAILABLE", `OpenAI did not issue a device code (HTTP ${response.status}).`, { status: response.status });
  }
  const body = await response.json();
  const userCode = body.user_code ?? body.usercode;
  if (typeof userCode !== "string" || typeof body.device_auth_id !== "string") {
    throw signInError("LIBFX_CHATGPT_DEVICE_CODE_UNAVAILABLE", "OpenAI returned a device code response gx does not understand.");
  }
  const interval = Number(body.interval);
  return {
    verificationUrl: `${chatgptIssuer}/codex/device`,
    userCode,
    deviceAuthId: body.device_auth_id,
    intervalMs: Math.max(Number.isFinite(interval) ? interval : 5, 1) * 1000,
    expiresAt: Date.now() + deviceCodeLifetimeMs,
  };
}

/** Checks a device sign-in once: credentials when the user has entered the code, otherwise null. */
export async function pollDeviceSignIn(device, { fetch, signal } = {}) {
  if (!device || typeof device.deviceAuthId !== "string" || typeof device.userCode !== "string") {
    throw new TypeError("pollDeviceSignIn() needs the object startDeviceSignIn() returned");
  }
  if (Date.now() > device.expiresAt) {
    throw signInError(
      "LIBFX_CHATGPT_DEVICE_CODE_EXPIRED",
      "The code expired before it was entered. If OpenAI's page said device code sign-in is off, turn it on in ChatGPT's security settings, or ask your workspace admin.",
    );
  }
  const response = await hostFetch(fetch)(`${chatgptIssuer}/api/accounts/deviceauth/token`, {
    method: "POST",
    redirect: "error",
    headers: { "content-type": "application/json" },
    body: JSON.stringify({ device_auth_id: device.deviceAuthId, user_code: device.userCode }),
    signal,
  });
  if (response.status === 403 || response.status === 404) {
    await response.body?.cancel().catch(() => {});
    return null;
  }
  if (!response.ok) {
    await response.body?.cancel().catch(() => {});
    throw signInError("LIBFX_CHATGPT_SIGN_IN_FAILED", `OpenAI could not finish the sign-in (HTTP ${response.status}).`, { status: response.status });
  }
  const grant = await response.json();
  return exchangeCode({ code: grant.authorization_code, verifier: grant.code_verifier, redirect: deviceRedirectUri, fetch, signal });
}

/** Waits until the user enters the code, polling at OpenAI's interval. */
export async function completeDeviceSignIn(device, { fetch, signal } = {}) {
  for (;;) {
    const credentials = await pollDeviceSignIn(device, { fetch, signal });
    if (credentials) return credentials;
    await wait(device.intervalMs, signal);
  }
}

/** Refreshes credentials. Codex agents refresh on their own; this is for hosts. */
export function refreshCredentials(credentials, { fetch, signal } = {}) {
  return refreshChatgptCredentials(normalizeChatgptCredentials(credentials), { fetch, signal });
}
