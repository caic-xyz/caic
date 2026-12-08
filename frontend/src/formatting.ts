// Shared formatting utilities for caic web UI values.

import type { EventChangeStat, TaskState } from "@sdk/types.gen";

// countLabel pairs a count with its noun, pluralized with "s".
export function countLabel(count: number, noun: string): string {
  return `${count} ${noun}${count === 1 ? "" : "s"}`;
}

/** Returns the currency symbol for a currency code. Unknown codes return "??". */
export function currencySign(currency: string): string {
  if (currency === "CNY") return "¥";
  if (currency === "USD") return "$";
  return "??";
}

/** Formats a monetary balance value. */
export function formatBalance(currency: string, total: number): string {
  return `${currencySign(currency)}${formatMoney(total, 2)}`;
}

// formatMoney renders an amount with the given decimal places, dropping a
// fractional part that is entirely zero so 200.00 reads as 200.
export function formatMoney(amount: number, decimals: number): string {
  return amount.toFixed(decimals).replace(/\.0+$/, "");
}

// formatPercent keeps one decimal below 100%; at or above it, the fraction is
// noise next to the magnitude, so 812.4% reads as 812%.
export function formatPercent(value: number): string {
  const tenths = Math.round(value * 10) / 10;
  return `${Math.abs(tenths) >= 100 ? Math.round(value) : tenths.toFixed(1)}%`;
}

// formatUSD keeps four decimals below one cent so small turn costs stay visible.
export function formatUSD(usd: number): string {
  return `$${formatMoney(usd, usd < 0.01 ? 4 : 2)}`;
}

// formatChangeStat summarizes a generated change; an aggregate counts file
// changes because the same file can change in several turns.
export function formatChangeStat(stat: EventChangeStat, aggregate: boolean): string {
  const files = aggregate
    ? `${stat.files} ${stat.files === 1 ? "file change" : "file changes"}`
    : `${stat.files} ${stat.files === 1 ? "file" : "files"}`;
  const binary = stat.binaryFiles > 0 ? ` · ${stat.binaryFiles} ${stat.binaryFiles === 1 ? "binary" : "binaries"}` : "";
  return `${files} · +${stat.linesAdded} −${stat.linesDeleted}${binary}`;
}

export function formatCost(usd: number): string {
  if (usd === 0) return "$0";
  if (Math.abs(usd) < 0.01) return usd < 0 ? ">-$0.01" : "<$0.01";
  return usd < 0 ? `-$${formatMoney(-usd, 2)}` : `$${formatMoney(usd, 2)}`;
}

const costUnits = [
  { scale: 1_000_000, suffix: "M" },
  { scale: 1_000, suffix: "k" },
];

// formatCostShort rounds a cost from one dollar up to three significant digits
// so a table column stays narrow: $2.99k, $915, $47.6, $8.39. Smaller amounts
// keep formatCost's cents.
export function formatCostShort(usd: number): string {
  const abs = Math.abs(usd);
  if (abs < 1) return formatCost(usd);
  // Round first so $999.60 reads as $1k rather than $1000.
  const step = 10 ** (Math.floor(Math.log10(abs)) - 2);
  const rounded = Math.round(abs / step) * step;
  const unit = costUnits.find((u) => rounded >= u.scale) ?? { scale: 1, suffix: "" };
  const value = rounded / unit.scale;
  const text = formatMoney(value, Math.max(0, 2 - Math.floor(Math.log10(value))));
  return `${usd < 0 ? "-" : ""}$${text}${unit.suffix}`;
}

// tokenUnits lists the scaled token magnitudes, largest first. Counts below one
// kilotoken stay in plain tokens.
const tokenUnits = [
  { scale: 1_000_000_000, suffix: "Gt" },
  { scale: 1_000_000, suffix: "Mt" },
  { scale: 1_000, suffix: "kt" },
];

// formatTokens scales a token count to the largest unit that keeps it readable
// with three significant digits: a round limit stays 245kt while a per-turn
// count keeps its tenth of a kilotoken, and a zero fraction is dropped so
// 500.0Mt reads as 500Mt.
export function formatTokens(n: number): string {
  if (n < 1) return `${n}t`;
  // Round first so a value just below a unit boundary displays in the next one.
  const step = 10 ** (Math.floor(Math.log10(n)) - 2);
  const total = Math.round(n / step) * step;
  for (const unit of tokenUnits) {
    if (total < unit.scale) continue;
    const value = total / unit.scale;
    return `${value < 100 ? formatMoney(value, 1) : String(Math.round(value))}${unit.suffix}`;
  }
  return `${Math.round(total)}t`;
}

export function formatDuration(seconds: number): string {
  if (seconds < 1) return `${Math.round(seconds * 1000)}ms`;
  return `${seconds.toFixed(1)}s`;
}

const byteUnits = ["B", "KiB", "MiB", "GiB"];

// Returns the largest binary unit index that keeps bytes at or above 1.
function byteUnit(bytes: number): number {
  let unit = 0;
  for (let value = bytes; value >= 1024 && unit < byteUnits.length - 1; value /= 1024) unit++;
  return unit;
}

// Sub-10 amounts keep one decimal so a trickle of bytes stays readable; larger
// amounts round to whole units.
function formatScaled(bytes: number, unit: number): string {
  const value = bytes / 1024 ** unit;
  return value < 10 ? value.toFixed(1) : value.toFixed(0);
}

export function formatBytes(bytes: number): string {
  if (bytes <= 0) return "0 B";
  const unit = byteUnit(bytes);
  return `${formatScaled(bytes, unit)} ${byteUnits[unit]}`;
}

// Formats used / total in the total's unit, e.g. "30 / 32 GiB". An unknown
// total (<= 0) keeps used in its own unit: "500 MiB / —".
export function formatByteRatio(used: number, total: number): string {
  if (total <= 0) return `${formatBytes(used)} / —`;
  const unit = byteUnit(total);
  return `${used <= 0 ? "0" : formatScaled(used, unit)} / ${formatScaled(total, unit)} ${byteUnits[unit]}`;
}

export function formatTime(date: Date): string {
  return date.toLocaleString();
}

// Formats an elapsed duration given in milliseconds.
//
// Call formatElapsed(seconds * 1000) for API durations.
export function formatElapsed(ms: number): string {
  const s = Math.floor(ms / 1000);
  if (s < 60) return `${s}s`;
  const m = Math.floor(s / 60);
  if (m < 60) return s % 60 ? `${m}m ${s % 60}s` : `${m}m`;
  const h = Math.floor(m / 60);
  return m % 60 ? `${h}h ${m % 60}m` : `${h}h`;
}

export function tokenColor(current: number, limit: number): string {
  if (limit <= 0) return "inherit";
  const ratio = current / limit;
  if (ratio >= 0.9) return "var(--color-danger)";
  if (ratio >= 0.75) return "var(--color-warning-text)";
  return "inherit";
}

export function stateColor(state: TaskState): string {
  switch (state) {
    case "running":
    case "branching":
    case "provisioning":
    case "starting":
    case "pending":
      return "var(--color-state-active-bg)";
    case "asking":
      return "var(--color-state-asking-bg)";
    case "has_plan":
      return "var(--color-state-plan-bg)";
    case "crashed":
      return "var(--color-state-crashed-bg)";
    case "failed":
      return "var(--color-state-failed-bg)";
    case "purging":
    case "stopping":
      return "var(--color-state-stopping-bg)";
    case "purged":
      return "var(--color-state-purged-bg)";
    case "stopped":
      return "var(--color-state-stopped-bg)";
    case "waiting":
      return "var(--color-state-waiting-bg)";
    case "out_of_quota":
      return "var(--color-state-out-of-quota-bg)";
  }
}

/** True when the prompt cache has expired. Returns false when cacheExpiresAt is unset (no data from backend). */
export function isCacheStale(nowMs: number, cacheExpiresAt?: Date): boolean {
  if (!cacheExpiresAt) return false;
  const expiresMs = cacheExpiresAt.getTime();
  return expiresMs > 0 && nowMs > expiresMs;
}

/** Returns a redder variant of the state color when the cache is stale. */
export function staleStateColor(state: TaskState): string {
  return `color-mix(in srgb, ${stateColor(state)} 75%, var(--color-danger))`;
}

function pathFromInput(input: Record<string, unknown>): string {
  for (const key of ["file_path", "filePath", "path", "notebook_path"]) {
    const value = input[key];
    if (typeof value === "string" && value) return value;
  }
  return "";
}

/** True for file-path tools whose summary shows the path and elides from the start. */
export function isPathTool(name: string): boolean {
  switch (name.toLowerCase()) {
    case "read":
    case "write":
    case "edit":
    case "multiedit":
    case "notebookedit":
      return true;
    default:
      return false;
  }
}

/** Trims a leading harness working directory from path, keeping a non-empty relative path. */
export function trimPathPrefix(path: string, startDir: string): string {
  const base = startDir.replace(/\/+$/, "");
  if (!base) return path;
  const prefix = `${base}/`;
  return path.startsWith(prefix) && path.length > prefix.length ? path.slice(prefix.length) : path;
}

export function toolCallDetail(name: string, input: Record<string, unknown>): string {
  switch (name.toLowerCase()) {
    case "read":
    case "write":
    case "edit":
    case "multiedit":
      return pathFromInput(input);
    case "bash":
      return typeof input.command === "string" ? input.command.trimStart() : "";
    case "grep":
      return typeof input.pattern === "string" ? input.pattern : "";
    case "glob":
      return typeof input.pattern === "string" ? input.pattern : "";
    case "task":
      return typeof input.description === "string" ? input.description : "";
    case "agent":
    case "subagent":
      return typeof input.description === "string" ? input.description : "";
    case "monitor":
      if (typeof input.description === "string" && input.description) return input.description;
      return typeof input.command === "string" ? input.command.trimStart() : "";
    case "webfetch":
      return typeof input.url === "string" ? input.url : "";
    case "websearch":
      return typeof input.query === "string" ? input.query : "";
    case "notebookedit":
      return pathFromInput(input);
    default:
      return "";
  }
}
