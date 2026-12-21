export interface ProviderCredentials {
  accessToken: string;
  refreshToken?: string;
  accountId?: string;
  expiresAt?: number;
}

export interface CredentialRequest {
  provider: string;
  sessionId?: string;
}

export type HostFetch = (url: string, init: RequestInit) => Promise<Response>;
export interface ProviderSpec {
  provider: string;
  matches(url: string | URL): boolean;
  sessionId(headers: Headers): string | null | undefined;
  normalize(value: unknown): ProviderCredentials;
  authorize(headers: Headers, endpoint: string, credentials: ProviderCredentials): void;
  refresh?(credentials: ProviderCredentials, options: { fetch?: HostFetch; signal?: AbortSignal }): Promise<ProviderCredentials>;
}

export declare const credentialMemory: unique symbol;
export interface CredentialMemory {
  descendants: Map<string, ProviderCredentials>;
  refreshing: Map<string, Promise<ProviderCredentials>>;
  saved: WeakMap<ProviderCredentials, Map<string | undefined, Promise<void>>>;
}
export declare function createCredentialMemory(): CredentialMemory;
export declare function needsRefresh(credentials: ProviderCredentials, nowMs: number): boolean;
export declare function createSubscriptionAuthorizer(specs: ProviderSpec[], options: {
  credentials(request: CredentialRequest): unknown;
  onCredentials?(credentials: ProviderCredentials, request: CredentialRequest): void | Promise<void>;
  refreshLock?(request: CredentialRequest, refresh: () => Promise<void>): void | Promise<void>;
  fetch?: HostFetch;
  now?: () => number;
  memory?: CredentialMemory;
}): {
  specFor(url: string | URL): ProviderSpec | undefined;
  fetch(spec: ProviderSpec, endpoint: string | URL, hostFetch: HostFetch, input: string | URL, init?: RequestInit): Promise<Response>;
};

export declare function tokenString(value: unknown, name: string, required: true, label: string): string;
export declare function tokenString(value: unknown, name: string, required: boolean, label: string): string | undefined;
/** Decodes the payload without verifying its signature. */
export declare function jwtClaims(token: unknown): Record<string, unknown> | null;
export declare function normalizeCredentials(value: unknown, options: {
  label: string;
  accountClaim(claims: Record<string, unknown> | null): unknown;
}): ProviderCredentials & { accountId: string };
