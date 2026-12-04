import { z } from "zod";

// The upload format sent by `ccunified sync` to POST /agent/ingest.
//
// This Zod schema is the single source of truth: schema/ingest.schema.json is
// generated from it (see test/schema.test.ts), and the Go agent's tests check
// their payloads against that JSON Schema and the shared examples in
// schema/examples/.
//
// Format 3 adds, per model, the token counts weighted by the vendors'
// surcharges (`priced`), for working out costs from the dashboard's own
// prices. Format 2 carries usage from every tool ccusage reads (Claude Code,
// Codex, Gemini CLI, …). Format 1, from ccunified 0.1, carries Claude Code
// only. Both are still accepted.

/** The newest upload format. */
export const INGEST_SCHEMA_VERSION = 3;

/** Every upload format this dashboard accepts, oldest first. */
export const INGEST_SCHEMA_VERSIONS = [1, 2, 3] as const;

/** Upper bounds that keep a single upload small. The agent splits larger backfills. */
export const LIMITS = {
  /** Longest date range (inclusive) one upload may cover. */
  maxRangeDays: 100,
  /** Format 1: one entry per day. */
  maxDaysPerUpload: 100,
  /** Format 2: one entry per tool and day. */
  maxEntriesPerUpload: 1000,
  maxSources: 64,
  maxModelsPerDay: 50,
  maxBodyBytes: 256 * 1024,
} as const;

/**
 * A tool's id, as ccusage names it: "claude" (Claude Code), "codex",
 * "gemini", "copilot", "opencode", …
 */
export const SourceId = z
  .string()
  .regex(/^[a-z][a-z0-9_-]{0,31}$/, "a lowercase tool id such as claude or codex");

const MAX_TOKENS = 1_000_000_000_000_000; // 1e15, well inside the safe integer range

const versionString = z
  .string()
  .min(1)
  .max(64)
  .regex(/^[0-9A-Za-z.+-]+$/, "letters, digits, '.', '+' and '-' only");

const tokenCount = z.int().min(0).max(MAX_TOKENS);

export const ModelUsage = z.strictObject({
  model: z
    .string()
    .min(1)
    .max(200)
    .regex(/^[\x21-\x7e]+$/, "printable ASCII without spaces"),
  input_tokens: tokenCount,
  output_tokens: tokenCount,
  cache_creation_tokens: tokenCount,
  cache_read_tokens: tokenCount,
  cost_usd: z.number().min(0).max(1_000_000_000),
});

/**
 * A priced token count: tokens weighted by what the vendor charges on top of
 * the base price, such as Fast mode, long prompts, 1-hour cache writes or
 * US-only inference. The surcharges multiply token counts by at most a few
 * dozen.
 */
const pricedCount = z
  .number()
  .min(0)
  .max(MAX_TOKENS * 1000);

/**
 * Format 3: the token counts weighted by the vendors' surcharges, so that a
 * cost is these numbers times the base price of each kind of token. Left out
 * when they equal the token counts (no surcharges, or none known).
 */
export const Priced = z.strictObject({
  input: pricedCount,
  output: pricedCount,
  cache_write: pricedCount,
  cache_read: pricedCount,
});

const modelList = <T extends z.ZodType<{ model: string }>>(model: T) =>
  z
    .array(model)
    .max(LIMITS.maxModelsPerDay)
    .refine((list) => new Set(list.map((m) => m.model)).size === list.length, {
      message: "each model may appear only once per day",
    });

/** One tool's usage on one day, split by model. */
export const DayUsage = z.strictObject({
  date: z.iso.date(),
  source: SourceId,
  models: modelList(ModelUsage),
});

/** Format 3: a day whose models may say their priced token counts. */
const DayUsageV3 = DayUsage.extend({
  models: modelList(ModelUsage.extend({ priced: Priced.optional() })),
});

const isoDate = z.iso.date();

/** Number of calendar days from `from` to `to`, inclusive. */
export function daySpan(from: string, to: string): number {
  return Math.round((Date.parse(to) - Date.parse(from)) / 86_400_000) + 1;
}

const agent = z.strictObject({
  version: versionString,
  os: z.enum(["windows", "linux", "darwin"]),
  arch: z.enum(["amd64", "arm64"]),
  ccusage_version: versionString,
  sync_interval_minutes: z.union([z.literal(15), z.literal(30), z.literal(60)]),
});

/**
 * The dates an upload covers. The server replaces all of this machine's rows
 * in the range (for the tools the upload covers), so days with no usage are
 * cleared too.
 */
const range = z.strictObject({ from: isoDate, to: isoDate });

const V1 = z.strictObject({
  schema_version: z.literal(1),
  agent,
  timezone: z.string().min(1).max(64),
  range,
  days: z.array(DayUsage.extend({ source: z.literal("claude") })).max(LIMITS.maxDaysPerUpload),
});

/** Formats 2 and 3: every tool's usage, one entry per tool and day. */
const everyTool = <V extends number, D extends z.ZodType<{ source: string }>>(version: V, day: D) =>
  z
    .strictObject({
      schema_version: z.literal(version),
      agent,
      timezone: z.string().min(1).max(64),
      range,
      /**
       * The tools this upload covers: every tool ccusage looked for, whether or
       * not it found any usage. Only these tools' rows in the range are replaced.
       */
      sources: z.array(SourceId).min(1).max(LIMITS.maxSources),
      days: z.array(day).max(LIMITS.maxEntriesPerUpload),
    })
    .refine((p) => new Set(p.sources).size === p.sources.length, {
      message: "each source may appear only once",
      path: ["sources"],
    })
    .refine((p) => p.days.every((d) => p.sources.includes(d.source)), {
      message: "every day's source must be listed in sources",
      path: ["days"],
    });

const V2 = everyTool(2, DayUsage);
const V3 = everyTool(3, DayUsageV3);

export const IngestPayload = z
  .discriminatedUnion("schema_version", [V1, V2, V3])
  .refine((p) => p.range.from <= p.range.to, {
    message: "range.from must not be after range.to",
    path: ["range"],
  })
  .refine((p) => daySpan(p.range.from, p.range.to) <= LIMITS.maxRangeDays, {
    message: `range may cover at most ${LIMITS.maxRangeDays} days`,
    path: ["range"],
  })
  .refine((p) => p.days.every((d) => d.date >= p.range.from && d.date <= p.range.to), {
    message: "every day must fall inside range",
    path: ["days"],
  })
  .refine((p) => new Set(p.days.map((d) => `${d.source}/${d.date}`)).size === p.days.length, {
    message: "each (source, date) may appear only once",
    path: ["days"],
  });

export type IngestPayload = z.infer<typeof IngestPayload>;
export type DayUsage = z.infer<typeof DayUsage>;
export type ModelUsage = z.infer<typeof ModelUsage>;
export type Priced = z.infer<typeof Priced>;

/** The tools an upload covers; format 1 is Claude Code only. */
export function sourcesOf(p: IngestPayload): string[] {
  return p.schema_version === 1 ? ["claude"] : p.sources;
}
