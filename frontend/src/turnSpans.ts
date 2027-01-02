// Names a turn timeline's spans, identifies them across refreshes, and finds the transcript items they stand for.

import type { HistoryTurnSpan } from "@sdk/types.gen";
import { isPathTool, trimPathPrefix } from "./formatting";
import { toolIdentity } from "./grouping";
import type { TranscriptTarget } from "./transcriptLinks";

// spanDetail is what a span worked on, such as a command, or "". A path tool's
// path is relative to the task's start directory.
export function spanDetail(span: HistoryTurnSpan, startDir: string): string {
  const detail = span.detail ?? "";
  return span.kind === "tool" && isPathTool(span.label ?? "") ? trimPathPrefix(detail, startDir) : detail;
}

// spanName labels a span like its tool row.
export function spanName(span: HistoryTurnSpan, startDir: string): string {
  if (span.kind === "model") return "Model time";
  if (span.kind === "ask") return "Question";
  const label = span.label || (span.kind === "background" ? span.commandID : span.activityID) || span.kind;
  const detail = spanDetail(span, startDir);
  return detail ? `${label} ${detail}` : label;
}

// spanTarget is the transcript item that a span stands for.
export function spanTarget(span: HistoryTurnSpan, turnStart: number): TranscriptTarget {
  const at = turnStart + span.startMs;
  switch (span.kind) {
    case "model":
      // Model output during the gap finishes by its end, so the row that holds
      // the gap's last moment shows what the model produced.
      return { toolKey: null, nativeID: null, ownerAgentID: null, at: turnStart + (span.endMs ?? span.startMs) - 1 };
    case "subagent":
      return { toolKey: null, nativeID: span.activityID ?? null, ownerAgentID: null, at };
    case "ask":
    case "tool":
    case "background":
      return {
        toolKey: span.toolUseID ? toolIdentity(span.source, span.toolUseID) : null,
        nativeID: null,
        ownerAgentID: span.activityID ?? null,
        at,
      };
  }
}

// spanKey identifies a span across refreshes: a model gap by its start, which
// a later tool call does not move, and the others by their transcript item.
export function spanKey(span: HistoryTurnSpan): string {
  switch (span.kind) {
    case "model":
      return `model:${span.startMs}`;
    case "subagent":
      // A resumed subagent can run twice in one turn.
      return `subagent:${span.activityID ?? ""}:${span.startMs}`;
    case "background":
      return `background:${span.commandID ?? span.startMs}`;
    case "ask":
      return `ask:${span.toolUseID ? toolIdentity(span.source, span.toolUseID) : span.startMs}`;
    case "tool":
      return `tool:${span.toolUseID ? toolIdentity(span.source, span.toolUseID) : span.startMs}`;
  }
}
