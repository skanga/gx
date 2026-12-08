import type { ProviderSpec } from "./subscription.mjs";
export declare function isGoogleRequest(url: string | URL): boolean;
export declare function googleApiKeySpec(sessionId: () => string | undefined): ProviderSpec;
