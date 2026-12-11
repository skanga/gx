import type { Durability } from "../durable.mjs";

export type { Durability } from "../durable.mjs";

/** Options for `local()`. */
export interface LocalOptions {
  /** Where the sessions live. */
  dir?: string;
  /** Each delivery runs as if its function stopped after this long, as on Vercel, at most 2147483647. No limit by default. */
  maxDurationMs?: number;
  /** How long before the deadline each delivery stops. Default 30000. */
  reserveMs?: number;
}

/** Keeps sessions in files on this machine. A session held by a process that died is free at once. */
export declare function local(options?: LocalOptions): Durability;
