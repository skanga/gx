// Adapted from vercel-labs/fx. See notices/fx-LICENSE.
const maxTokenBytes = 64 * 1024;
const encoder = new TextEncoder();

/** A non-empty, bounded credential field, or undefined when optional and absent. */
export function tokenString(value, name, required, label) {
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
export function jwtClaims(token) {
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
 * the access token's claims, `accountClaim(claims)` picking the account.
 * Returns a new object.
 */
export function normalizeCredentials(value, { label, accountClaim }) {
  if (!value || typeof value !== "object" || Array.isArray(value)) {
    throw new TypeError("credentials() must return { accessToken, refreshToken?, accountId?, expiresAt? }");
  }
  const accessToken = tokenString(value.accessToken, "accessToken", true, label);
  const refreshToken = tokenString(value.refreshToken, "refreshToken", false, label);
  const claims = jwtClaims(accessToken);
  const accountId = value.accountId === undefined ? accountClaim(claims) : tokenString(value.accountId, "accountId", true, label);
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
