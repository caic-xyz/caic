// Names how a context section ended, in the same words for its transcript icon and its Performance view.

import type { HistorySection } from "@sdk/types.gen";

// ContextEndCause is the event that closed a section. The server closes one
// only on compaction, a context clear, or an init with a new session ID.
export type ContextEndCause = "compaction" | "clear" | "session";

export const contextEndLabels: Record<ContextEndCause, string> = {
  compaction: "Compacted session",
  clear: "Cleared session",
  session: "Previous session",
};

// contextEndCause classifies the event that ended section; null for the
// current section, which has not ended.
export function contextEndCause(section: HistorySection): ContextEndCause | null {
  const end = section.endBoundary?.message;
  if (!end) return null;
  const subtype = end.system?.subtype;
  if (subtype === "compact_boundary") return "compaction";
  if (subtype === "context_cleared") return "clear";
  return "session";
}

// compactedTokens is the context's size before and after the compaction that
// ended section. Each is zero when unknown, or when no compaction ended it.
export function compactedTokens(section: HistorySection): { before: number; after: number } {
  const system = section.endBoundary?.message.system;
  if (system?.subtype !== "compact_boundary") return { before: 0, after: 0 };
  return { before: system.contextTokensBefore ?? 0, after: system.contextTokensAfter ?? 0 };
}

// contextEndDetail names the ending and adds the context sizes compaction reported.
export function contextEndDetail(section: HistorySection): string {
  const cause = contextEndCause(section);
  if (cause === null) return "Current context";
  const label = contextEndLabels[cause];
  const { before, after } = compactedTokens(section);
  if (before > 0 && after > 0)
    return `${label} · ${before.toLocaleString(navigator.language)} → ${after.toLocaleString(navigator.language)} tokens`;
  return before > 0 ? `${label} · from ${before.toLocaleString(navigator.language)} tokens` : label;
}

// Compaction is one compaction of the root context, at a time in epoch milliseconds.
export interface Compaction {
  at: number;
  detail: string;
}

// compactionsOf lists the task's compactions in time order.
export function compactionsOf(sections: readonly HistorySection[]): Compaction[] {
  return sections.flatMap((section) => {
    const at = section.endBoundary?.message.ts ?? 0;
    return at > 0 && contextEndCause(section) === "compaction" ? [{ at, detail: contextEndDetail(section) }] : [];
  });
}
