// Groups source-scoped messages and turns for loaded transcript bodies.

import type {
  EventMessage,
  EventMessageSource,
  EventToolOutputDelta,
  EventToolUse,
  EventToolResult,
  EventAsk,
  EventResult,
} from "@sdk/types.gen";

export interface MessageContent {
  text: string;
  complete: boolean;
  range: { start: number; end: number } | null;
}

export interface EmbeddedThinking {
  text: string;
  events: EventMessage[];
  range: { start: number; end: number } | null;
}

export interface MessageGroup {
  range?: { start: number; end: number } | null;
  tool?: ScopedTool;
  // Provider identity keeps concurrent messages separate and fixes their first position.
  messageKey?: string;
  // Folded text or standalone thinking snapshot; events retains bounded provenance
  // and range retains the full span across all fragments.
  content?: MessageContent;
  // Absorbed thinking carried inside a text or legacy tool-call action group.
  thinking?: EmbeddedThinking;
  kind: "text" | "action" | "ask" | "userInput" | "widget" | "other";
  events: EventMessage[];
  // For "action" groups: paired tool_use and tool_result events (empty for thinking-only).
  toolCalls: ToolCall[];
  // For "ask" groups: the ask payload.
  ask?: EventAsk;
  // For "ask" groups: the user's submitted answer (from the following userInput).
  answerText?: string;
  // For "ask" groups: the answer arrived after the turn's result, so it opens
  // the next turn the way a prompt does.
  answerOpensTurn?: boolean;
  // For "widget" groups: accumulated HTML and metadata.
  widgetToolUseID?: string;
  widgetTitle?: string;
  widgetHTML?: string;
  widgetDone?: boolean;
  // For result groups whose payload canonically replaces duplicate text.
  resultReplacesText?: boolean;
  // Thinking event segments whose durations are summed when several thinking
  // blocks collapse into one visual group.
  timingSegments?: EventMessage[][];
}

export interface ScopedTool {
  startedAt: number;
  finishedAt: number;
  ended: boolean;
  key: string;
  source: EventMessageSource;
  use?: EventToolUse;
  result?: EventToolResult;
  output: string;
  range: { start: number; end: number } | null;
}

export function isChildEvent(event: Pick<EventMessage, "source">): boolean {
  const s = event.source;
  return !!(s?.agentID || s?.delegationToolUseID || (s?.rootThreadID && s.threadID && s.threadID !== s.rootThreadID));
}

export function toolIdentity(source: EventMessageSource | undefined, id: string): string {
  const thread = source?.threadID ?? "";
  const delegation = source?.delegationToolUseID ?? "";
  return JSON.stringify([
    thread,
    delegation,
    source?.turnID ?? "",
    thread || delegation ? "" : (source?.agentID ?? ""),
    id,
  ]);
}

// Legacy coalescing may combine source-free calls; scoped groups own exactly one invocation.
function isLegacyToolGroup(group: MessageGroup): boolean {
  return !group.tool && !group.messageKey && group.kind === "action" && group.toolCalls.length > 0;
}

// Widget and ask groups render their own tool call, so they absorb its result.
function ownsToolResult(group: MessageGroup, ev: EventMessage, id: string): boolean {
  const owned =
    (group.kind === "widget" && group.widgetToolUseID === id) || (group.kind === "ask" && group.ask?.toolUseID === id);
  return owned && toolIdentity(group.events[0]?.source, id) === toolIdentity(ev.source, id);
}

function matchesToolCall(call: ToolCall, source: EventMessageSource | undefined, id: string): boolean {
  return toolIdentity(call.source, call.use.toolUseID) === toolIdentity(source, id);
}

export function messageIdentity(event: EventMessage): string | null {
  if (
    event.kind !== "text" &&
    event.kind !== "textDelta" &&
    event.kind !== "thinking" &&
    event.kind !== "thinkingDelta"
  )
    return null;
  const source = event.source;
  if (!source?.threadID || !source.turnID || !source.itemID) return null;
  const channel = event.kind === "thinking" || event.kind === "thinkingDelta" ? "thinking" : "text";
  return JSON.stringify([source.threadID, source.turnID, source.itemID, channel]);
}

export function childAgentID(event: EventMessage): string | null {
  return event.source?.agentID || null;
}

export function toolEventID(event: EventMessage): string | null {
  if (event.kind === "toolUse") return event.toolUse?.toolUseID ?? null;
  if (event.kind === "toolResult") return event.toolResult?.toolUseID ?? null;
  if (event.kind === "toolOutputDelta") return event.toolOutputDelta?.toolUseID ?? null;
  return null;
}

function applyToolOutputDelta(current: string | undefined, delta: EventToolOutputDelta | undefined): string {
  if (!delta) return current ?? "";
  return delta.replace ? delta.delta : (current ?? "") + delta.delta;
}

function appendScopedTool(group: MessageGroup, event: EventMessage, key: string, ended: boolean): void {
  const previous = group.tool;
  const range = previous?.range;
  group.tool = {
    key,
    startedAt: previous?.startedAt || (event.toolUse ? event.ts : 0),
    finishedAt: event.toolResult ? event.ts : (previous?.finishedAt ?? 0),
    ended: ended || previous?.ended === true,
    source: { ...previous?.source, ...event.source },
    use: event.toolUse ?? previous?.use,
    result: event.toolResult ?? previous?.result,
    output: applyToolOutputDelta(previous?.output, event.toolOutputDelta),
    range:
      event.ts > 0
        ? { start: Math.min(range?.start ?? event.ts, event.ts), end: Math.max(range?.end ?? event.ts, event.ts) }
        : (range ?? null),
  };
  const first = group.events[0];
  group.events = first ? [first, event] : [event];
  const tool = group.tool;
  group.toolCalls = tool.use
    ? [
        {
          use: tool.use,
          result: tool.result,
          done: !!tool.result || (tool.ended && !tool.use.background),
          source: tool.source,
          key,
          output: tool.output,
          startedAt: tool.startedAt,
          durationMs: tool.result ? toolResultDurationMs(tool.result, tool.startedAt, tool.finishedAt) : null,
        },
      ]
    : [];
}

type TimeRange = { start: number; end: number };

function mergeRange(a: TimeRange | null | undefined, b: TimeRange | null | undefined): TimeRange | null {
  if (!a) return b ?? null;
  if (!b) return a;
  if (a.start <= b.start && a.end >= b.end) return a;
  if (b.start <= a.start && b.end >= a.end) return b;
  return { start: Math.min(a.start, b.start), end: Math.max(a.end, b.end) };
}

function eventsRange(events: readonly EventMessage[]): TimeRange | null {
  let start = Number.POSITIVE_INFINITY;
  let end = 0;
  for (const ev of events) {
    if (ev.ts <= 0) continue;
    if (ev.ts < start) start = ev.ts;
    if (ev.ts > end) end = ev.ts;
  }
  return Number.isFinite(start) ? { start, end } : null;
}

function appendAll<T>(target: T[], source: readonly T[]): void {
  for (const item of source) target.push(item);
}

function concatArrays<T>(a: readonly T[], b: readonly T[]): T[] {
  const out = a.slice();
  appendAll(out, b);
  return out;
}

function joinThinkingText(a: string, b: string): string {
  if (a === "") return b;
  if (b === "") return a;
  return `${a}\n\n${b}`;
}

function isThinkingEvent(event: EventMessage): boolean {
  return event.kind === "thinking" || event.kind === "thinkingDelta";
}

function isTextEvent(event: EventMessage): boolean {
  return event.kind === "text" || event.kind === "textDelta";
}

function isUsageEvent(event: EventMessage): boolean {
  return event.kind === "usage";
}

// Keeps bounded provenance events per channel: first, min-ts, max-ts, and latest.
// For monotonic streams this stays at most 2 events; out-of-order streams stay at most 4.
function appendCompactEvent(
  events: EventMessage[],
  isSameChannel: (event: EventMessage) => boolean,
  ev: EventMessage,
): void {
  // Fast path: 1- or 2-event single-channel monotonic run (vast majority of deltas).
  const len = events.length;
  if (len === 2) {
    const e0 = events[0];
    const e1 = events[1];
    if (
      e0 &&
      e1 &&
      isSameChannel(e0) &&
      isSameChannel(e1) &&
      ((ev.ts === 0 && e1.ts === 0) || (ev.ts >= e1.ts && e1.ts >= e0.ts))
    ) {
      events[1] = ev;
      return;
    }
  } else if (len === 1) {
    events.push(ev);
    return;
  } else if (len === 0) {
    events.push(ev);
    return;
  }
  let firstIdx = -1;
  let lastIdx = -1;
  let count = 0;
  let minIdx = -1;
  let maxIdx = -1;
  for (let i = 0; i < len; i++) {
    const cur = events[i];
    if (!cur || !isSameChannel(cur)) continue;
    if (firstIdx < 0) firstIdx = i;
    lastIdx = i;
    count++;
    if (cur.ts > 0) {
      const minTs = minIdx >= 0 ? (events[minIdx]?.ts ?? Number.POSITIVE_INFINITY) : Number.POSITIVE_INFINITY;
      const maxTs = maxIdx >= 0 ? (events[maxIdx]?.ts ?? 0) : 0;
      if (cur.ts < minTs) minIdx = i;
      if (cur.ts >= maxTs) maxIdx = i;
    }
  }
  if (count === 0) {
    events.push(ev);
    return;
  }
  if (lastIdx !== firstIdx) {
    const prevLast = events[lastIdx];
    const neededAsMin = lastIdx === minIdx && prevLast !== undefined && (ev.ts <= 0 || prevLast.ts < ev.ts);
    const neededAsMax = lastIdx === maxIdx && prevLast !== undefined && (ev.ts <= 0 || prevLast.ts > ev.ts);
    if (!neededAsMin && !neededAsMax) {
      if (lastIdx === len - 1) {
        events[lastIdx] = ev;
      } else {
        events.splice(lastIdx, 1);
        events.push(ev);
      }
      if (count <= 2) return;
    } else {
      events.push(ev);
    }
  } else {
    events.push(ev);
    return;
  }
  // Prune any middle channel event that is no longer first, last, min-ts, or max-ts.
  let newFirstIdx = -1;
  let newLastIdx = -1;
  let newMinIdx = -1;
  let newMaxIdx = -1;
  for (let i = 0; i < events.length; i++) {
    const cur = events[i];
    if (!cur || !isSameChannel(cur)) continue;
    if (newFirstIdx < 0) newFirstIdx = i;
    newLastIdx = i;
    if (cur.ts > 0) {
      const minTs = newMinIdx >= 0 ? (events[newMinIdx]?.ts ?? Number.POSITIVE_INFINITY) : Number.POSITIVE_INFINITY;
      const maxTs = newMaxIdx >= 0 ? (events[newMaxIdx]?.ts ?? 0) : 0;
      if (cur.ts < minTs) newMinIdx = i;
      if (cur.ts >= maxTs) newMaxIdx = i;
    }
  }
  for (let i = events.length - 1; i >= 0; i--) {
    const cur = events[i];
    if (!cur || !isSameChannel(cur)) continue;
    if (i !== newFirstIdx && i !== newLastIdx && i !== newMinIdx && i !== newMaxIdx) {
      events.splice(i, 1);
    }
  }
}

function mergeEmbeddedThinking(
  a: EmbeddedThinking | undefined,
  b: EmbeddedThinking | undefined,
): EmbeddedThinking | undefined {
  if (!a) return b;
  if (!b) return a;
  return {
    text: joinThinkingText(a.text, b.text),
    events: concatArrays(a.events, b.events),
    range: mergeRange(a.range, b.range),
  };
}

function groupToEmbeddedThinking(group: MessageGroup): EmbeddedThinking {
  if (!group.content) throw new Error("Missing thinking group content");
  return {
    text: group.content.text,
    events: group.events.filter(isThinkingEvent),
    range: cloneRange(group.content.range) ?? null,
  };
}

// Identified thinking items carry messageKey + content; source-free and item-less
// harnesses produce legacy thinking-only action groups with folded content.
function isThinkingGroup(group: MessageGroup): boolean {
  return group.kind === "action" && !group.tool && group.toolCalls.length === 0 && !!group.content;
}

// Identified and legacy thinking never combine across provider identity boundaries.
function thinkingScope(group: MessageGroup): string {
  return (group.messageKey ? "item" : "legacy") + toolIdentity(group.events[0]?.source, "");
}

// Legacy grouping folds thinking that immediately precedes text into the text
// group; splitting it back lets the thinking join the run it continues.
function splitLeadingThinking(group: MessageGroup): [MessageGroup, MessageGroup] | null {
  if (group.messageKey || group.kind !== "text" || !group.thinking) return null;
  const firstTextIdx = group.events.findIndex(isTextEvent);
  if (firstTextIdx < 0) throw new Error("Missing text event in legacy text group");
  const leadingEvents: EventMessage[] = [];
  const restEvents: EventMessage[] = [];
  for (const [i, ev] of group.events.entries()) {
    if (i < firstTextIdx || isThinkingEvent(ev)) leadingEvents.push(ev);
    else restEvents.push(ev);
  }
  const restGroup: MessageGroup = {
    ...group,
    events: restEvents,
    range: mergeRange(group.content?.range, eventsRange(restEvents)),
  };
  delete restGroup.thinking;
  if (!restGroup.range || (group.content?.range && restGroup.range === group.content.range)) {
    delete restGroup.range;
  }
  const thinkingGroup: MessageGroup = {
    kind: "action",
    content: {
      text: group.thinking.text,
      complete:
        !group.thinking.events.some((event) => event.kind === "thinkingDelta") ||
        group.thinking.events.some((event) => event.kind === "thinking"),
      range: group.thinking.range,
    },
    events: leadingEvents,
    toolCalls: [],
  };
  const leadingRange = mergeRange(group.thinking.range, eventsRange(leadingEvents));
  if (leadingRange && leadingRange !== group.thinking.range) thinkingGroup.range = leadingRange;
  return [thinkingGroup, restGroup];
}

// Display aggregates combine thinking runs and tools while source items own their stream state.
export function aggregateMessageGroups(groups: MessageGroup[]): MessageGroup[] {
  const result: MessageGroup[] = [];
  const aggregates = new Map<string, MessageGroup>();
  let thinking: MessageGroup | null = null;
  let thinkingIndex = -1;
  let runScope: string | null = null;
  let parts: string[] = [];
  const finishThinking = () => {
    if (thinking?.content && parts.length > 1) thinking.content.text = parts.filter((part) => part !== "").join("\n\n");
    thinking = null;
    thinkingIndex = -1;
    runScope = null;
    parts = [];
  };
  const joinThinking = (group: MessageGroup) => {
    const scope = thinkingScope(group);
    if (!thinking || scope !== runScope) {
      finishThinking();
      thinking = group;
      thinkingIndex = result.length;
      runScope = scope;
      parts = group.content ? [group.content.text] : [];
      result.push(thinking);
      return;
    }
    if (!thinking.timingSegments) {
      thinking = {
        ...thinking,
        content: thinking.content ? { ...thinking.content } : undefined,
        timingSegments: [thinking.events],
        events: thinking.events.slice(),
      };
      result[thinkingIndex] = thinking;
    }
    thinking.timingSegments?.push(group.events);
    appendAll(thinking.events, group.events);
    if (group.range || thinking.range) {
      thinking.range = mergeRange(thinking.range ?? thinking.content?.range, group.range ?? group.content?.range);
    }
    const content = thinking.content;
    if (!content || !group.content) return;
    parts.push(group.content.text);
    content.complete &&= group.content.complete;
    const range = group.content.range;
    if (range) content.range = mergeRange(content.range, range);
  };
  for (const group of groups) {
    if (group.kind === "other" && group.events.some((event) => event.result && !isChildEvent(event)))
      aggregates.clear();
    if (isThinkingGroup(group)) {
      joinThinking(group);
      continue;
    }
    const split = thinking ? splitLeadingThinking(group) : null;
    if (split && thinkingScope(split[0]) === runScope) {
      joinThinking(split[0]);
      finishThinking();
      result.push(split[1]);
      continue;
    }
    if (!group.tool && !(group.kind === "text" && group.content?.text.trim() === "")) finishThinking();
    if (!group.tool?.use) {
      result.push(group);
      continue;
    }
    const scope = toolIdentity(group.tool.source, "");
    let aggregate = aggregates.get(scope);
    if (!aggregate) {
      aggregate = { kind: "action", messageKey: `tools:${group.tool.key}`, events: [], toolCalls: [] };
      aggregates.set(scope, aggregate);
      result.push(aggregate);
    }
    appendAll(aggregate.toolCalls, group.toolCalls);
    if (group.tool.range) aggregate.range = mergeRange(aggregate.range, group.tool.range);
    if (aggregate.events.length === 0) aggregate.events = group.events;
  }
  finishThinking();
  return result;
}

function appendIdentifiedMessage(group: MessageGroup, event: EventMessage): void {
  const text = event.text?.text ?? event.textDelta?.text ?? event.thinking?.text ?? event.thinkingDelta?.text ?? "";
  const complete = event.kind === "text" || event.kind === "thinking";
  const previous = group.content;
  const range = previous?.range ?? null;
  group.content = {
    text: complete ? text : previous?.complete ? previous.text : (previous?.text ?? "") + text,
    complete: complete || previous?.complete === true,
    range:
      event.ts > 0
        ? { start: Math.min(range?.start ?? event.ts, event.ts), end: Math.max(range?.end ?? event.ts, event.ts) }
        : range,
  };
  const first = group.events[0];
  group.events = first ? [first, event] : [event];
}

// A tool_use event paired with its optional tool_result.
// done is true when the tool has completed — either via an explicit result
// event or implicitly because a later event arrived (the agent moved on).
export interface ToolCall {
  startedAt?: number;
  source?: EventMessageSource;
  key?: string;
  output?: string;
  durationMs?: number | null;
  use: EventToolUse;
  result?: EventToolResult;
  done: boolean;
}

// A turn is a sequence of message groups between user interactions.
// Turns are separated by "result" messages (end of a Claude Code query).
export interface Turn {
  groups: MessageGroup[];
  // Duration of the turn in milliseconds (last event ts minus first event ts).
  durationMs: number;
  // The result event payload for this turn, if the turn has completed.
  result?: EventResult;
  // The answer to the previous turn's question that started this turn, or null
  // when a prompt or nothing did.
  openingAnswer: string | null;
}

// Returns true if ev starts a new session.
export function isSessionBoundary(ev: EventMessage): boolean {
  if (isChildEvent(ev)) return false;
  return (
    ev.kind === "init" ||
    (ev.kind === "system" && (ev.system?.subtype === "compact_boundary" || ev.system?.subtype === "context_cleared"))
  );
}

// rateLimitPercentage converts a utilization fraction to a percentage. A
// negative utilization means the harness reported only a status change, so
// callers that display it must check before formatting.
export function rateLimitPercentage(utilization: number): number {
  return Math.round(utilization * 100);
}

// RateLimitPeak is the highest usage reported for one period of a quota window.
export interface RateLimitPeak {
  percentage: number;
  resetsAt: Date | null;
}

// A reading this close below the peak of its period is stale, not a reset. In a
// Codex task log, 366 of 8123 readings fell below the peak, by at most 7 points.
const STALE_RATE_LIMIT_POINTS = 10;
// Reset times of one period differ by a few seconds between readings.
const SAME_RESET_MS = 60_000;

// updateRateLimitPeak records the usage that ev reports in peaks, by native
// window, and returns whether the transcript shows ev: a rejection, or a
// warning that is not a repeat or a stale reading. The section index in
// backend/internal/server/history applies the same rule to count groups.
export function updateRateLimitPeak(peaks: Map<string, RateLimitPeak>, ev: EventMessage): boolean {
  const rl = ev.rateLimit;
  if (ev.kind !== "rateLimit" || !rl) return false;
  const rejected = rl.status === "rejected";
  if (rl.utilization < 0 && rl.status !== "allowed_warning") {
    // Only the status is known.
    peaks.delete(rl.rateLimitType);
    return rejected;
  }
  const percentage = rateLimitPercentage(rl.utilization);
  const resetsAt = rl.resetsAt ?? null;
  const peak = peaks.get(rl.rateLimitType);
  if (!rejected && peak) {
    const samePeriod =
      !resetsAt || !peak.resetsAt || Math.abs(resetsAt.getTime() - peak.resetsAt.getTime()) <= SAME_RESET_MS;
    const drop = peak.percentage - percentage;
    if (samePeriod && drop >= 0 && drop < STALE_RATE_LIMIT_POINTS) return false;
  }
  if (rl.status === "allowed") {
    peaks.delete(rl.rateLimitType);
    return false;
  }
  peaks.set(rl.rateLimitType, { percentage, resetsAt });
  return true;
}

interface LegacyGroupMeta {
  thinkingSettled: string;
  thinkingDeltaStarted: boolean;
  thinkingSawDelta: boolean;
  textSawDelta: boolean;
  textNonBlank: boolean;
}

const PUSH_NOOP = 0;
const PUSH_UPDATED = 1;
const PUSH_CONVERTED = 2;
const PUSH_APPENDED = 3;
const PUSH_STRUCTURAL = 4;

function isBlankString(text: string): boolean {
  for (let i = 0; i < text.length; i++) {
    if (text.charCodeAt(i) > 32) return false;
  }
  return text.trim() === "";
}

function extendRangeInPlace(range: TimeRange | null, ts: number): TimeRange | null {
  if (ts <= 0) return range;
  if (!range) return { start: ts, end: ts };
  if (ts < range.start) range.start = ts;
  if (ts > range.end) range.end = ts;
  return range;
}

function cloneRange(range: TimeRange | null | undefined): TimeRange | null | undefined {
  return range ? { start: range.start, end: range.end } : range;
}

function cloneGroupForMutation(group: MessageGroup): MessageGroup {
  const copy: MessageGroup = {
    ...group,
    events: group.tool || group.messageKey ? group.events : group.events.slice(),
    toolCalls: group.toolCalls.length > 0 ? group.toolCalls.slice() : [],
  };
  if (group.range !== undefined) copy.range = cloneRange(group.range);
  if (group.content) {
    copy.content = {
      text: group.content.text,
      complete: group.content.complete,
      range: group.content.range ? { start: group.content.range.start, end: group.content.range.end } : null,
    };
  }
  if (group.thinking) {
    copy.thinking = {
      text: group.thinking.text,
      events: group.thinking.events.slice(),
      range: group.thinking.range ? { start: group.thinking.range.start, end: group.thinking.range.end } : null,
    };
  }
  return copy;
}

// Stateful Pass 1 accumulator shared by one-shot groupMessagesAfter and
// IncrementalMessageGrouper. Processes each EventMessage once and keeps
// per-group event provenance bounded while folding text/thinking content.
class RawGroupStream {
  rawGroups: MessageGroup[] = [];
  rawMeta: (LegacyGroupMeta | undefined)[] = [];
  // Last push outcome metadata (reused to avoid per-delta allocations).
  outcomeRawIdx = -1;
  outcomePrevBlankText = false;
  outcomeNextBlankText = false;
  outcomeRootEvent = false;
  private byIdentity = new Map<string, number>();
  private byTool = new Map<string, number>();
  private openTools = new Set<number>();
  private detached = new Set<string>();
  private usageSinceLastTool = false;
  private rateLimitPeaks: Map<string, RateLimitPeak>;

  constructor(priorPeaks: ReadonlyMap<string, RateLimitPeak>) {
    this.rateLimitPeaks = new Map(priorPeaks);
  }

  reset(priorPeaks: ReadonlyMap<string, RateLimitPeak>): void {
    this.rawGroups = [];
    this.rawMeta = [];
    this.byIdentity.clear();
    this.byTool.clear();
    this.openTools.clear();
    this.detached.clear();
    this.usageSinceLastTool = false;
    this.rateLimitPeaks = new Map(priorPeaks);
  }

  // textSettled reports a complete text with visible content. The next text
  // follows it: replacing it would hide what the agent said. The two become
  // neighbors when the tool call between them joins an earlier group.
  private textSettled(index: number): boolean {
    return this.rawGroups[index]?.content?.complete === true && this.rawMeta[index]?.textNonBlank === true;
  }

  private lastLegacyIndex(): number {
    const idx = this.rawGroups.length - 1;
    if (idx < 0) return -1;
    return this.rawGroups[idx]?.messageKey ? -1 : idx;
  }

  private mutableAt(index: number, publishedCount: number, dirty: Set<number> | null): MessageGroup {
    const existing = this.rawGroups[index];
    if (!existing) throw new Error("Missing raw message group");
    if (!dirty || index >= publishedCount || dirty.has(index)) return existing;
    const cloned = cloneGroupForMutation(existing);
    this.rawGroups[index] = cloned;
    dirty.add(index);
    return cloned;
  }

  private metaAt(index: number): LegacyGroupMeta {
    let meta = this.rawMeta[index];
    if (!meta) {
      meta = {
        thinkingSettled: "",
        thinkingDeltaStarted: false,
        thinkingSawDelta: false,
        textSawDelta: false,
        textNonBlank: false,
      };
      this.rawMeta[index] = meta;
    }
    return meta;
  }

  private appendRaw(group: MessageGroup, meta: LegacyGroupMeta | undefined): number {
    const index = this.rawGroups.length;
    this.rawGroups.push(group);
    this.rawMeta.push(meta);
    return index;
  }

  push(ev: EventMessage, publishedCount: number, dirty: Set<number> | null, ended: boolean): number {
    const toolID = toolEventID(ev);
    if (ev.kind === "toolResult" && toolID) {
      const ownerIdx = this.rawGroups.findIndex((group) => ownsToolResult(group, ev, toolID));
      if (ownerIdx >= 0) {
        const owner = this.mutableAt(ownerIdx, publishedCount, dirty);
        if (owner.kind === "widget") owner.widgetDone = true;
        owner.events.push(ev);
        if (owner.kind === "widget") {
          this.outcomeRawIdx = ownerIdx;
          this.outcomePrevBlankText = false;
          this.outcomeNextBlankText = false;
          return PUSH_UPDATED;
        }
        return PUSH_STRUCTURAL;
      }
    }
    if (ev.kind === "result" && ev.source) {
      const scope = toolIdentity(ev.source, "");
      for (const id of ev.result?.pendingToolUseIDs ?? []) this.detached.add(toolIdentity(ev.source, id));
      for (const idx of this.openTools) {
        const group = this.rawGroups[idx];
        if (group?.tool && toolIdentity(group.tool.source, "") === scope) {
          if (this.detached.has(group.tool.key)) continue;
          const mutable = this.mutableAt(idx, publishedCount, dirty);
          if (mutable.tool) {
            mutable.tool = { ...mutable.tool, ended: true };
            mutable.toolCalls = mutable.toolCalls.map((call) => (call.use.background ? call : { ...call, done: true }));
          }
          this.openTools.delete(idx);
        }
      }
    }
    if (toolID !== null && (ev.source || this.byTool.has(toolIdentity(ev.source, toolID)))) {
      const key = toolIdentity(ev.source, toolID);
      const existingIdx = this.byTool.get(key);
      if (existingIdx !== undefined) {
        const mutable = this.mutableAt(existingIdx, publishedCount, dirty);
        appendScopedTool(mutable, ev, key, ended);
        if (ev.kind === "toolUse" && !mutable.tool?.result) this.openTools.add(existingIdx);
        if (ev.kind === "toolResult") {
          this.openTools.delete(existingIdx);
          this.detached.delete(key);
        }
        this.outcomeRawIdx = existingIdx;
        this.outcomePrevBlankText = false;
        this.outcomeNextBlankText = false;
        return PUSH_UPDATED;
      }
      const group: MessageGroup = { kind: "action", messageKey: `tool:${key}`, events: [], toolCalls: [] };
      appendScopedTool(group, ev, key, ended);
      const idx = this.appendRaw(group, undefined);
      this.byTool.set(key, idx);
      if (ev.kind === "toolUse" && !group.tool?.result) this.openTools.add(idx);
      if (ev.kind === "toolResult") this.detached.delete(key);
      this.outcomeRawIdx = idx;
      this.outcomeNextBlankText = false;
      this.outcomeRootEvent = !isChildEvent(ev);
      return PUSH_APPENDED;
    }
    const messageKey = messageIdentity(ev);
    if (messageKey !== null) {
      const existingIdx = this.byIdentity.get(messageKey);
      if (existingIdx !== undefined) {
        const mutable = this.mutableAt(existingIdx, publishedCount, dirty);
        appendIdentifiedMessage(mutable, ev);
        this.outcomeRawIdx = existingIdx;
        this.outcomePrevBlankText = false;
        this.outcomeNextBlankText = false;
        return PUSH_UPDATED;
      }
      const group: MessageGroup = {
        kind: ev.kind === "thinking" || ev.kind === "thinkingDelta" ? "action" : "text",
        messageKey,
        events: [],
        toolCalls: [],
      };
      appendIdentifiedMessage(group, ev);
      const idx = this.appendRaw(group, undefined);
      this.byIdentity.set(messageKey, idx);
      this.outcomeRawIdx = idx;
      this.outcomeNextBlankText = false;
      this.outcomeRootEvent = !isChildEvent(ev);
      return PUSH_APPENDED;
    }

    switch (ev.kind) {
      case "text": {
        const text = ev.text?.text ?? "";
        const nonBlank = !isBlankString(text);
        const lastIdx = this.lastLegacyIndex();
        const last = lastIdx >= 0 ? this.rawGroups[lastIdx] : undefined;
        const lastMeta = lastIdx >= 0 ? this.rawMeta[lastIdx] : undefined;
        if (last && last.kind === "text" && lastMeta?.textSawDelta && !this.textSettled(lastIdx)) {
          const prevBlank = !lastMeta.textNonBlank;
          const mutable = this.mutableAt(lastIdx, publishedCount, dirty);
          const content = mutable.content;
          if (!content) throw new Error("Missing legacy text group content");
          content.text = text;
          content.complete = true;
          content.range = extendRangeInPlace(content.range, ev.ts);
          appendCompactEvent(mutable.events, isTextEvent, ev);
          if (mutable.range !== undefined || mutable.thinking !== undefined) {
            mutable.range = extendRangeInPlace(
              mutable.range ?? cloneRange(mergeRange(mutable.thinking?.range, mutable.content?.range)) ?? null,
              ev.ts,
            );
          }
          lastMeta.textNonBlank = nonBlank;
          this.outcomeRawIdx = lastIdx;
          this.outcomePrevBlankText = prevBlank;
          this.outcomeNextBlankText = !nonBlank;
          return PUSH_UPDATED;
        }
        if (last && last.kind === "action" && last.toolCalls.length === 0) {
          // Text immediately after a thinking-only group: absorb thinking into this text group
          // so it renders as a collapsed block inside the text rather than a separate top-level item.
          const thinking = groupToEmbeddedThinking(last);
          const contentRange = ev.ts > 0 ? { start: ev.ts, end: ev.ts } : null;
          const prevRange = last.range ?? last.content?.range ?? null;
          const groupRange = prevRange
            ? {
                start: ev.ts > 0 ? Math.min(prevRange.start, ev.ts) : prevRange.start,
                end: ev.ts > 0 ? Math.max(prevRange.end, ev.ts) : prevRange.end,
              }
            : contentRange;
          const events = last.events.slice();
          events.push(ev);
          const converted: MessageGroup = {
            kind: "text",
            content: { text, complete: true, range: contentRange },
            thinking,
            events,
            toolCalls: [],
          };
          if (groupRange) converted.range = groupRange;
          this.rawGroups[lastIdx] = converted;
          if (dirty && lastIdx < publishedCount) dirty.add(lastIdx);
          const meta = this.metaAt(lastIdx);
          meta.textSawDelta = false;
          meta.textNonBlank = nonBlank;
          this.outcomeRawIdx = lastIdx;
          this.outcomeNextBlankText = !nonBlank;
          return PUSH_CONVERTED;
        }
        const group: MessageGroup = {
          kind: "text",
          content: { text, complete: true, range: extendRangeInPlace(null, ev.ts) },
          events: [ev],
          toolCalls: [],
        };
        const idx = this.appendRaw(group, {
          thinkingSettled: "",
          thinkingDeltaStarted: false,
          thinkingSawDelta: false,
          textSawDelta: false,
          textNonBlank: nonBlank,
        });
        this.outcomeRawIdx = idx;
        this.outcomeNextBlankText = !nonBlank;
        this.outcomeRootEvent = !isChildEvent(ev);
        return PUSH_APPENDED;
      }
      case "textDelta": {
        const delta = ev.textDelta?.text ?? "";
        const lastIdx = this.lastLegacyIndex();
        const last = lastIdx >= 0 ? this.rawGroups[lastIdx] : undefined;
        if (last && last.kind === "text" && !this.textSettled(lastIdx)) {
          const meta = this.metaAt(lastIdx);
          const prevBlank = !meta.textNonBlank;
          const mutable = this.mutableAt(lastIdx, publishedCount, dirty);
          const content = mutable.content;
          if (!content) throw new Error("Missing legacy text group content");
          if (!content.complete) {
            content.text += delta;
            if (!meta.textNonBlank && delta !== "" && !isBlankString(delta)) meta.textNonBlank = true;
          }
          content.range = extendRangeInPlace(content.range, ev.ts);
          appendCompactEvent(mutable.events, isTextEvent, ev);
          if (mutable.range !== undefined || mutable.thinking !== undefined) {
            mutable.range = extendRangeInPlace(
              mutable.range ?? cloneRange(mergeRange(mutable.thinking?.range, mutable.content?.range)) ?? null,
              ev.ts,
            );
          }
          meta.textSawDelta = true;
          this.outcomeRawIdx = lastIdx;
          this.outcomePrevBlankText = prevBlank;
          this.outcomeNextBlankText = !meta.textNonBlank;
          return PUSH_UPDATED;
        }
        const nonBlank = delta !== "" && !isBlankString(delta);
        if (last && last.kind === "action" && last.toolCalls.length === 0) {
          // Text immediately after a thinking-only group: absorb thinking into this text group.
          const thinking = groupToEmbeddedThinking(last);
          const contentRange = ev.ts > 0 ? { start: ev.ts, end: ev.ts } : null;
          const prevRange = last.range ?? last.content?.range ?? null;
          const groupRange = prevRange
            ? {
                start: ev.ts > 0 ? Math.min(prevRange.start, ev.ts) : prevRange.start,
                end: ev.ts > 0 ? Math.max(prevRange.end, ev.ts) : prevRange.end,
              }
            : contentRange;
          const events = last.events.slice();
          events.push(ev);
          const converted: MessageGroup = {
            kind: "text",
            content: { text: delta, complete: false, range: contentRange },
            thinking,
            events,
            toolCalls: [],
          };
          if (groupRange) converted.range = groupRange;
          this.rawGroups[lastIdx] = converted;
          if (dirty && lastIdx < publishedCount) dirty.add(lastIdx);
          const meta = this.metaAt(lastIdx);
          meta.textSawDelta = true;
          meta.textNonBlank = nonBlank;
          this.outcomeRawIdx = lastIdx;
          this.outcomeNextBlankText = !nonBlank;
          return PUSH_CONVERTED;
        }
        const group: MessageGroup = {
          kind: "text",
          content: { text: delta, complete: false, range: extendRangeInPlace(null, ev.ts) },
          events: [ev],
          toolCalls: [],
        };
        const idx = this.appendRaw(group, {
          thinkingSettled: "",
          thinkingDeltaStarted: false,
          thinkingSawDelta: false,
          textSawDelta: true,
          textNonBlank: nonBlank,
        });
        this.outcomeRawIdx = idx;
        this.outcomeNextBlankText = !nonBlank;
        this.outcomeRootEvent = !isChildEvent(ev);
        return PUSH_APPENDED;
      }
      case "toolUse": {
        if (!ev.toolUse) return PUSH_NOOP;
        // All tool calls start as pending; they become done when a toolResult
        // arrives or when later events prove the agent moved on (implicit done).
        const call: ToolCall = { use: ev.toolUse, done: false, startedAt: ev.ts };
        const lastIdx = this.lastLegacyIndex();
        const last = lastIdx >= 0 ? this.rawGroups[lastIdx] : undefined;
        if (last && isLegacyToolGroup(last) && !this.usageSinceLastTool) {
          // Consecutive toolUse in the same AssistantMessage — merge.
          const group = this.mutableAt(lastIdx, publishedCount, dirty);
          group.events.push(ev);
          group.toolCalls.push(call);
          return PUSH_STRUCTURAL;
        }
        if (!this.usageSinceLastTool) {
          // Same AssistantMessage but intervening text; find the most
          // recent action group with tool calls to coalesce into.
          for (let i = this.rawGroups.length - 1; i >= 0; i--) {
            const candidate = this.rawGroups[i];
            if (candidate && isLegacyToolGroup(candidate)) {
              const group = this.mutableAt(i, publishedCount, dirty);
              group.events.push(ev);
              group.toolCalls.push(call);
              return PUSH_STRUCTURAL;
            }
          }
          this.appendRaw({ kind: "action", events: [ev], toolCalls: [call] }, undefined);
          return PUSH_STRUCTURAL;
        }
        // New AssistantMessage — start a new action group.
        this.appendRaw({ kind: "action", events: [ev], toolCalls: [call] }, undefined);
        this.usageSinceLastTool = false;
        return PUSH_STRUCTURAL;
      }
      case "toolResult": {
        if (!ev.toolResult) return PUSH_NOOP;
        const tr = ev.toolResult;
        // Search compatible legacy calls across intervening groups. Widget,
        // ask, and scoped invocations are matched through the lookups above.
        for (let i = this.rawGroups.length - 1; i >= 0; i--) {
          const g = this.rawGroups[i];
          if (!g) throw new Error("Missing message group");
          if (!isLegacyToolGroup(g)) continue;
          const tcIdx = g.toolCalls.findIndex((call) => matchesToolCall(call, ev.source, tr.toolUseID) && !call.result);
          if (tcIdx >= 0) {
            const mutable = this.mutableAt(i, publishedCount, dirty);
            const existingCall = mutable.toolCalls[tcIdx];
            if (!existingCall) throw new Error("Missing matched tool call");
            mutable.toolCalls[tcIdx] = { ...existingCall, result: tr, done: true };
            mutable.events.push(ev);
            return PUSH_STRUCTURAL;
          }
        }
        const key = toolIdentity(ev.source, tr.toolUseID);
        const orphan: MessageGroup = { kind: "action", messageKey: `tool:${key}`, events: [], toolCalls: [] };
        appendScopedTool(orphan, ev, key, ended);
        const idx = this.appendRaw(orphan, undefined);
        this.byTool.set(key, idx);
        this.outcomeRawIdx = idx;
        this.outcomeNextBlankText = false;
        this.outcomeRootEvent = !isChildEvent(ev);
        return PUSH_APPENDED;
      }
      case "ask":
        if (!ev.ask) return PUSH_NOOP;
        this.appendRaw({ kind: "ask", events: [ev], toolCalls: [], ask: ev.ask }, undefined);
        return PUSH_STRUCTURAL;
      case "userInput": {
        // Look backwards past result/other groups to find the most recent
        // unanswered ask group. The agent emits a result event after
        // AskUserQuestion, so the ask group is typically not the last group.
        let askIdx = -1;
        let crossedResult = false;
        for (let i = this.rawGroups.length - 1; i >= 0; i--) {
          const g = this.rawGroups[i];
          if (!g) throw new Error("Missing message group");
          if (g.kind === "ask" && !g.answerText) {
            askIdx = i;
            break;
          }
          if (g.kind !== "other") break; // stop at non-other boundaries
          crossedResult ||= g.events.some((e) => e.kind === "result" && !isChildEvent(e));
        }
        if (askIdx >= 0) {
          const askGroup = this.mutableAt(askIdx, publishedCount, dirty);
          askGroup.answerText = ev.userInput?.text;
          askGroup.answerOpensTurn = crossedResult;
          askGroup.events.push(ev);
        } else {
          this.usageSinceLastTool = true;
          this.appendRaw({ kind: "userInput", events: [ev], toolCalls: [] }, undefined);
        }
        return PUSH_STRUCTURAL;
      }
      case "usage": {
        // Usage renders nothing. A legacy text or action group keeps it for
        // timing; elsewhere a group of its own would only separate visible
        // neighbors, such as keyed text from the result that repeats it.
        this.usageSinceLastTool = true;
        const lastIdx = this.lastLegacyIndex();
        const last = lastIdx >= 0 ? this.rawGroups[lastIdx] : undefined;
        if (last && (last.kind === "text" || last.kind === "action")) {
          const prevBlank = last.kind === "text" && !(this.rawMeta[lastIdx]?.textNonBlank ?? false);
          const group = this.mutableAt(lastIdx, publishedCount, dirty);
          appendCompactEvent(group.events, isUsageEvent, ev);
          if (ev.ts > 0 && (group.content !== undefined || group.thinking !== undefined || group.range !== undefined)) {
            group.range = extendRangeInPlace(
              group.range ?? cloneRange(mergeRange(group.thinking?.range, group.content?.range)) ?? null,
              ev.ts,
            );
          }
          this.outcomeRawIdx = lastIdx;
          this.outcomePrevBlankText = prevBlank;
          this.outcomeNextBlankText = prevBlank;
          return PUSH_UPDATED;
        }
        return PUSH_NOOP;
      }
      case "todo":
        if (isChildEvent(ev)) {
          this.appendRaw({ kind: "other", events: [ev], toolCalls: [] }, undefined);
          return PUSH_STRUCTURAL;
        }
        // Rendered by ProgressPanel from messages() directly; skip here to avoid
        // splitting consecutive tool groups.
        return PUSH_NOOP;
      case "commitSnapshot":
        // Metadata-only; repository summaries load the current diff state separately.
        return PUSH_NOOP;
      case "skillLoad":
        // Rendered by the loaded-skill links of TaskDetail and AgentDetail.
        return PUSH_NOOP;
      case "thinking": {
        // A final thinking event replaces any preceding thinkingDelta: either
        // in its thinking-only action group, or in the text group that absorbed
        // it while the message was still streaming. The text group must not be
        // finalized yet (no final text event), so a non-streamed thinking block
        // from a later message starts its own group instead of bleeding into
        // the previous message. Pi streams thinking and text deltas, then
        // emits the consolidated thinking and text at message_end.
        const text = ev.thinking?.text ?? "";
        const lastIdx = this.lastLegacyIndex();
        const last = lastIdx >= 0 ? this.rawGroups[lastIdx] : undefined;
        const lastMeta = lastIdx >= 0 ? this.rawMeta[lastIdx] : undefined;
        if (
          last &&
          last.toolCalls.length === 0 &&
          lastMeta?.thinkingSawDelta &&
          (last.kind === "action" || (last.kind === "text" && !last.content?.complete))
        ) {
          const prevBlank = last.kind === "text" && !lastMeta.textNonBlank;
          const mutable = this.mutableAt(lastIdx, publishedCount, dirty);
          lastMeta.thinkingDeltaStarted = false;
          lastMeta.thinkingSettled = joinThinkingText(lastMeta.thinkingSettled, text);
          if (mutable.kind === "action") {
            const content = mutable.content;
            if (!content) throw new Error("Missing legacy thinking group content");
            content.text = lastMeta.thinkingSettled;
            content.complete = true;
            content.range = extendRangeInPlace(content.range, ev.ts);
            appendCompactEvent(mutable.events, isThinkingEvent, ev);
            if (mutable.range !== undefined) mutable.range = extendRangeInPlace(mutable.range, ev.ts);
          } else {
            const prevThinking = mutable.thinking;
            if (!prevThinking) throw new Error("Missing legacy embedded thinking");
            prevThinking.text = lastMeta.thinkingSettled;
            appendCompactEvent(prevThinking.events, isThinkingEvent, ev);
            prevThinking.range = extendRangeInPlace(prevThinking.range, ev.ts);
            appendCompactEvent(mutable.events, isThinkingEvent, ev);
            mutable.range = extendRangeInPlace(
              mutable.range ?? cloneRange(mergeRange(mutable.thinking?.range, mutable.content?.range)) ?? null,
              ev.ts,
            );
          }
          this.outcomeRawIdx = lastIdx;
          this.outcomePrevBlankText = prevBlank;
          this.outcomeNextBlankText = prevBlank;
          return PUSH_UPDATED;
        }
        const group: MessageGroup = {
          kind: "action",
          content: { text, complete: true, range: extendRangeInPlace(null, ev.ts) },
          events: [ev],
          toolCalls: [],
        };
        const idx = this.appendRaw(group, {
          thinkingSettled: text,
          thinkingDeltaStarted: false,
          thinkingSawDelta: false,
          textSawDelta: false,
          textNonBlank: false,
        });
        this.outcomeRawIdx = idx;
        this.outcomeNextBlankText = false;
        this.outcomeRootEvent = !isChildEvent(ev);
        return PUSH_APPENDED;
      }
      case "thinkingDelta": {
        const delta = ev.thinkingDelta?.text ?? "";
        const lastIdx = this.lastLegacyIndex();
        const last = lastIdx >= 0 ? this.rawGroups[lastIdx] : undefined;
        if (last && last.kind === "action" && last.toolCalls.length === 0) {
          const mutable = this.mutableAt(lastIdx, publishedCount, dirty);
          const meta = this.metaAt(lastIdx);
          meta.thinkingSawDelta = true;
          const content = mutable.content;
          if (!content) throw new Error("Missing legacy thinking group content");
          if (delta !== "") {
            if (meta.thinkingDeltaStarted) {
              content.text += delta;
            } else {
              meta.thinkingDeltaStarted = true;
              content.text = joinThinkingText(meta.thinkingSettled, delta);
            }
          }
          content.complete = false;
          content.range = extendRangeInPlace(content.range, ev.ts);
          appendCompactEvent(mutable.events, isThinkingEvent, ev);
          if (mutable.range !== undefined) mutable.range = extendRangeInPlace(mutable.range, ev.ts);
          this.outcomeRawIdx = lastIdx;
          this.outcomePrevBlankText = false;
          this.outcomeNextBlankText = false;
          return PUSH_UPDATED;
        }
        const group: MessageGroup = {
          kind: "action",
          content: { text: delta, complete: false, range: extendRangeInPlace(null, ev.ts) },
          events: [ev],
          toolCalls: [],
        };
        const idx = this.appendRaw(group, {
          thinkingSettled: "",
          thinkingDeltaStarted: delta !== "",
          thinkingSawDelta: true,
          textSawDelta: false,
          textNonBlank: false,
        });
        this.outcomeRawIdx = idx;
        this.outcomeNextBlankText = false;
        this.outcomeRootEvent = !isChildEvent(ev);
        return PUSH_APPENDED;
      }
      case "toolOutputDelta": {
        // Apply to the most recent action group that owns this tool call so
        // the accumulated output can be displayed inside its ToolCallCard.
        const id = ev.toolOutputDelta?.toolUseID;
        if (!id) return PUSH_NOOP;
        for (let i = this.rawGroups.length - 1; i >= 0; i--) {
          const g = this.rawGroups[i];
          if (!g) throw new Error("Missing message group");
          if (!isLegacyToolGroup(g)) continue;
          if (g.toolCalls.some((call) => matchesToolCall(call, ev.source, id))) {
            const mutable = this.mutableAt(i, publishedCount, dirty);
            mutable.toolCalls = mutable.toolCalls.map((call) =>
              matchesToolCall(call, ev.source, id)
                ? { ...call, output: applyToolOutputDelta(call.output, ev.toolOutputDelta) }
                : call,
            );
            return PUSH_STRUCTURAL;
          }
        }
        const key = toolIdentity(ev.source, id);
        const orphan: MessageGroup = { kind: "action", messageKey: `tool:${key}`, events: [], toolCalls: [] };
        appendScopedTool(orphan, ev, key, ended);
        const idx = this.appendRaw(orphan, undefined);
        this.byTool.set(key, idx);
        this.outcomeRawIdx = idx;
        this.outcomeNextBlankText = false;
        this.outcomeRootEvent = !isChildEvent(ev);
        return PUSH_APPENDED;
      }
      case "system": {
        // Root context boundaries are supplied separately by the server manifest.
        if (!isSessionBoundary(ev)) {
          this.appendRaw({ kind: "other", events: [ev], toolCalls: [] }, undefined);
          return PUSH_STRUCTURAL;
        }
        return PUSH_NOOP;
      }
      case "widgetDelta": {
        const id = ev.widgetDelta?.toolUseID;
        if (!id) return PUSH_NOOP;
        // Find or create a widget group for this toolUseID.
        for (let i = this.rawGroups.length - 1; i >= 0; i--) {
          const group = this.rawGroups[i];
          if (
            group?.kind === "widget" &&
            group.widgetToolUseID === id &&
            toolIdentity(group.events[0]?.source, id) === toolIdentity(ev.source, id)
          ) {
            const mutable = this.mutableAt(i, publishedCount, dirty);
            mutable.events.push(ev);
            mutable.widgetHTML = (mutable.widgetHTML ?? "") + (ev.widgetDelta?.delta ?? "");
            this.outcomeRawIdx = i;
            this.outcomePrevBlankText = false;
            this.outcomeNextBlankText = false;
            return PUSH_UPDATED;
          }
        }
        const idx = this.appendRaw(
          {
            kind: "widget",
            events: [ev],
            toolCalls: [],
            widgetToolUseID: id,
            widgetHTML: ev.widgetDelta?.delta ?? "",
            widgetDone: false,
          },
          undefined,
        );
        this.outcomeRawIdx = idx;
        this.outcomeNextBlankText = false;
        this.outcomeRootEvent = !isChildEvent(ev);
        return PUSH_APPENDED;
      }
      case "widget": {
        if (!ev.widget) return PUSH_NOOP;
        const id = ev.widget.toolUseID;
        // Find existing widget group or create a new one.
        for (let i = this.rawGroups.length - 1; i >= 0; i--) {
          const group = this.rawGroups[i];
          if (
            group?.kind === "widget" &&
            group.widgetToolUseID === id &&
            toolIdentity(group.events[0]?.source, id) === toolIdentity(ev.source, id)
          ) {
            const mutable = this.mutableAt(i, publishedCount, dirty);
            mutable.events.push(ev);
            mutable.widgetTitle = ev.widget.title;
            mutable.widgetHTML = ev.widget.html;
            this.outcomeRawIdx = i;
            this.outcomePrevBlankText = false;
            this.outcomeNextBlankText = false;
            return PUSH_UPDATED;
          }
        }
        const idx = this.appendRaw(
          {
            kind: "widget",
            events: [ev],
            toolCalls: [],
            widgetToolUseID: id,
            widgetTitle: ev.widget.title,
            widgetHTML: ev.widget.html,
            widgetDone: false,
          },
          undefined,
        );
        this.outcomeRawIdx = idx;
        this.outcomeNextBlankText = false;
        this.outcomeRootEvent = !isChildEvent(ev);
        return PUSH_APPENDED;
      }
      case "rateLimit": {
        if (!updateRateLimitPeak(this.rateLimitPeaks, ev)) return PUSH_NOOP;
        this.appendRaw({ kind: "other", events: [ev], toolCalls: [] }, undefined);
        return PUSH_STRUCTURAL;
      }
      case "nativeSubagent":
      case "backgroundCommand":
      case "backgroundRetired":
        // Skip: subagent lifecycle events are not rendered yet. Explicitly
        // listed to avoid creating OTHER groups that act as hard barriers.
        return PUSH_NOOP;
      case "log":
        // Setup output is rendered in TaskDetail's persistent setup-log panel,
        // rather than inside a turn that can be elided.
        return PUSH_NOOP;
      case "syncActivity":
        // Push records fold into one anchored entry in syncActivity.ts, outside
        // every turn. Listed to avoid an OTHER group acting as a hard barrier.
        return PUSH_NOOP;
      case "init":
      case "result":
        // The turn's last message ended, so its tool calls take no later one.
        if (!isChildEvent(ev)) this.usageSinceLastTool = true;
        this.appendRaw({ kind: "other", events: [ev], toolCalls: [] }, undefined);
        return PUSH_STRUCTURAL;
      case "error":
      default:
        this.appendRaw({ kind: "other", events: [ev], toolCalls: [] }, undefined);
        return PUSH_STRUCTURAL;
    }
  }
}

interface FinalizedGroups {
  groups: MessageGroup[];
  rawToFinal: number[];
  tailRunOpen: boolean;
  pendingLegacyGroup: number;
}

function renderedText(g: MessageGroup): string {
  return g.content?.text ?? "";
}

function droppableEmptyGroup(g: MessageGroup, events: EventMessage[]): boolean {
  if (g.kind === "text") {
    return (
      events.length > 0 &&
      (g.content?.text ?? "").trim() === "" &&
      events.every((e) => e.kind === "usage" || isTextEvent(e))
    );
  }
  if (g.kind === "action" && g.toolCalls.length === 0) {
    return events.length > 0 && events.every((e) => e.kind === "usage");
  }
  return false;
}

function stripThinkingFromGroup(g: MessageGroup, rest: EventMessage[]): MessageGroup {
  const next: MessageGroup = { ...g, events: rest };
  delete next.thinking;
  if (g.kind === "text") {
    const textRange = mergeRange(g.content?.range, eventsRange(rest));
    if (textRange && textRange !== g.content?.range) next.range = textRange;
    else delete next.range;
  } else {
    const restRange = eventsRange(rest);
    if (restRange) next.range = restRange;
    else delete next.range;
  }
  return next;
}

// Runs Passes 2-4 (tool merging, thinking coalescing, result-text dedup, and
// implicit tool completion) without mutating any input group in rawGroups.
function finalizeGroups(rawGroups: readonly MessageGroup[]): FinalizedGroups {
  // Pass 2: Merge action groups separated only by text groups. The agent often
  // emits short commentary between tool turns ("Let me read...", "Now let me
  // edit..."). Without merging, each turn shows as a separate 1-tool block.
  // ask, userInput, and other groups act as hard boundaries that prevent
  // merging. Text groups between action groups are kept for display; tool calls
  // are consolidated into the first action group of each run. Thinking-only
  // action groups adjacent to tool-call action groups are absorbed into them.
  const merged: MessageGroup[] = [];
  const mergedOrigin: number[] = []; // original rawIdx if unmodified 1:1, else -1
  const ensureMutableMerged = (index: number): MessageGroup => {
    const existing = merged[index];
    if (!existing) throw new Error("Missing merged group");
    if (mergedOrigin[index] === -1) return existing;
    const copy = cloneGroupForMutation(existing);
    merged[index] = copy;
    mergedOrigin[index] = -1;
    return copy;
  };

  for (let rawIdx = 0; rawIdx < rawGroups.length; rawIdx++) {
    const g = rawGroups[rawIdx];
    if (!g) throw new Error("Missing raw message group");
    if (g.messageKey) {
      merged.push(g);
      mergedOrigin.push(rawIdx);
      continue;
    }
    if (g.kind === "action" && g.toolCalls.length > 0) {
      // Find the nearest non-text, non-thinking-only anchor action group.
      let anchorIdx = -1;
      for (let i = merged.length - 1; i >= 0; i--) {
        const m = merged[i];
        if (!m) throw new Error("Missing message group");
        if (m.messageKey) break;
        if (m.kind === "text" || (m.kind === "action" && m.toolCalls.length === 0)) continue;
        anchorIdx = i;
        break;
      }
      // Absorb any trailing thinking-only action groups from the merged list.
      const poppedThinking: MessageGroup[] = [];
      while (merged.length > 0) {
        const last = merged[merged.length - 1];
        if (!last || last.messageKey || last.kind !== "action" || last.toolCalls.length > 0) break;
        const popped = merged.pop();
        mergedOrigin.pop();
        if (popped) poppedThinking.push(popped);
      }
      let precedingThinking: EmbeddedThinking | undefined;
      const precedingEvents: EventMessage[] = [];
      let precedingRange: TimeRange | null = null;
      for (let i = poppedThinking.length - 1; i >= 0; i--) {
        const p = poppedThinking[i];
        if (!p) continue;
        precedingThinking = mergeEmbeddedThinking(precedingThinking, groupToEmbeddedThinking(p));
        appendAll(precedingEvents, p.events);
        precedingRange = mergeRange(precedingRange, p.range ?? p.content?.range ?? eventsRange(p.events));
      }
      const anchorGroup = anchorIdx >= 0 ? merged[anchorIdx] : undefined;
      if (anchorGroup && anchorGroup.kind === "action") {
        // Merge tool calls into the existing anchor; prepend absorbed thinking events.
        const anchor = ensureMutableMerged(anchorIdx);
        const anchorPrevRange = anchor.range ?? eventsRange(anchor.events);
        if (precedingThinking) anchor.thinking = mergeEmbeddedThinking(anchor.thinking, precedingThinking);
        if (g.thinking) anchor.thinking = mergeEmbeddedThinking(anchor.thinking, g.thinking);
        appendAll(anchor.events, precedingEvents);
        appendAll(anchor.events, g.events);
        appendAll(anchor.toolCalls, g.toolCalls);
        const nextRange = mergeRange(anchorPrevRange, mergeRange(precedingRange, g.range ?? eventsRange(g.events)));
        if (nextRange && (anchor.thinking !== undefined || anchor.range !== undefined)) anchor.range = nextRange;
        continue;
      }
      if (precedingEvents.length > 0) {
        // New action group with absorbed thinking events prepended.
        const events = concatArrays(precedingEvents, g.events);
        const next: MessageGroup = {
          kind: "action",
          events,
          toolCalls: g.toolCalls.slice(),
          thinking: mergeEmbeddedThinking(precedingThinking, g.thinking),
        };
        const nextRange = mergeRange(precedingRange, g.range ?? eventsRange(g.events));
        if (nextRange) next.range = nextRange;
        merged.push(next);
        mergedOrigin.push(-1);
        continue;
      }
    } else if (g.kind === "action" && g.toolCalls.length === 0) {
      // Thinking-only group immediately following a tool-call group: absorb into it.
      const lastIdx = merged.length - 1;
      const last = lastIdx >= 0 ? merged[lastIdx] : undefined;
      if (last && !last.messageKey && last.kind === "action" && last.toolCalls.length > 0) {
        const mutableLast = ensureMutableMerged(lastIdx);
        const prevRange = mutableLast.range ?? eventsRange(mutableLast.events);
        mutableLast.thinking = mergeEmbeddedThinking(mutableLast.thinking, groupToEmbeddedThinking(g));
        appendAll(mutableLast.events, g.events);
        const nextRange = mergeRange(prevRange, g.range ?? g.content?.range ?? eventsRange(g.events));
        if (nextRange) mutableLast.range = nextRange;
        continue;
      }
    } else if (g.kind === "text") {
      // Text group with embedded thinking (from initial-pass absorption) following
      // a tool-call group: move thinking events into the tool group so they render
      // inside the collapsed tool block, not as a standalone ThinkingCard.
      const lastIdx = merged.length - 1;
      const last = lastIdx >= 0 ? merged[lastIdx] : undefined;
      if (last && !last.messageKey && last.kind === "action" && last.toolCalls.length > 0) {
        const embedded = g.thinking;
        if (embedded && embedded.events.length > 0) {
          const mutableLast = ensureMutableMerged(lastIdx);
          const prevRange = mutableLast.range ?? eventsRange(mutableLast.events);
          mutableLast.thinking = mergeEmbeddedThinking(mutableLast.thinking, embedded);
          appendAll(mutableLast.events, embedded.events);
          const nextRange = mergeRange(prevRange, embedded.range ?? eventsRange(embedded.events));
          if (nextRange) mutableLast.range = nextRange;
          const rest = g.events.filter((e) => !isThinkingEvent(e));
          merged.push(stripThinkingFromGroup(g, rest));
          mergedOrigin.push(-1);
          continue;
        }
      }
    }
    merged.push(g);
    mergedOrigin.push(rawIdx);
  }

  // Pass 3: Coalesce thinking within a run. A run is a stretch of groups
  // containing no boundary (other, ask, userInput) and no real model text.
  // When a run holds thinking in more than one group — e.g. a long tool loop
  // where each turn emits thinking plus a blank text line — the thinking events
  // consolidate into one thinking-only group at the run's first thinking
  // position, so the UI shows one collapsed card instead of one per turn.
  // Tool calls and whitespace-only text do not break a run; a group with real
  // text ends the run after its leading thinking. Whitespace-only text groups
  // are dropped.
  const finalGroups: MessageGroup[] = [];
  const finalOrigin: number[] = [];
  let holder: MessageGroup | undefined;
  let pendingIdx = -1;
  const resetRun = () => {
    holder = undefined;
    pendingIdx = -1;
  };

  const extractGroupThinking = (
    g: MessageGroup,
  ): { text: string; complete: boolean; events: EventMessage[]; range: TimeRange | null } | null => {
    if (g.kind === "action" && g.toolCalls.length === 0) {
      if (!g.content) return null;
      return {
        text: g.content.text,
        complete: g.content.complete,
        events: g.events.filter(isThinkingEvent),
        range: g.content.range,
      };
    }
    if (!g.thinking) return null;
    return {
      text: g.thinking.text,
      complete:
        !g.thinking.events.some((e) => e.kind === "thinkingDelta") ||
        g.thinking.events.some((e) => e.kind === "thinking"),
      events: g.thinking.events,
      range: g.thinking.range,
    };
  };

  for (let mIdx = 0; mIdx < merged.length; mIdx++) {
    const g = merged[mIdx];
    if (!g) throw new Error("Missing merged message group");
    const origin = mergedOrigin[mIdx] ?? -1;
    if (g.messageKey) {
      resetRun();
      finalGroups.push(g);
      finalOrigin.push(origin);
      continue;
    }
    if (g.kind !== "text" && g.kind !== "action") {
      resetRun();
      finalGroups.push(g);
      finalOrigin.push(origin);
      continue;
    }
    const thinkInfo = extractGroupThinking(g);
    if (!thinkInfo) {
      if (droppableEmptyGroup(g, g.events)) continue;
      if (g.kind === "text" && renderedText(g).trim() !== "") resetRun();
      finalGroups.push(g);
      finalOrigin.push(origin);
      continue;
    }
    const hasRealText = g.kind === "text" && renderedText(g).trim() !== "";
    const rest = g.events.filter((e) => !isThinkingEvent(e));
    const dropRest = droppableEmptyGroup(g, rest);
    const timingSegment = dropRest ? g.events : thinkInfo.events;
    const pushRest = () => {
      if (rest.length > 0 && !dropRest) {
        finalGroups.push(stripThinkingFromGroup(g, rest));
        finalOrigin.push(-1);
      }
    };
    if (holder) {
      appendAll(holder.events, thinkInfo.events);
      holder.timingSegments?.push(timingSegment);
      if (holder.content) {
        holder.content = {
          text: joinThinkingText(holder.content.text, thinkInfo.text),
          complete: holder.content.complete && thinkInfo.complete,
          range: mergeRange(holder.content.range, thinkInfo.range),
        };
      }
      pushRest();
    } else if (pendingIdx >= 0) {
      // Second thinking group in the run: promote the first group's thinking
      // into a new holder at the first position; the first group's remainder
      // (e.g. its tool calls) stays right after the holder.
      const firstIdx = pendingIdx;
      const first = finalGroups[firstIdx];
      if (!first) throw new Error("Missing pending thinking group");
      const firstThink = extractGroupThinking(first);
      if (!firstThink) throw new Error("Missing pending thinking content");
      const fRest = first.events.filter((e) => !isThinkingEvent(e));
      const dropFirstRest = droppableEmptyGroup(first, fRest);
      const h: MessageGroup = {
        kind: "action",
        content: {
          text: joinThinkingText(firstThink.text, thinkInfo.text),
          complete: firstThink.complete && thinkInfo.complete,
          range: mergeRange(firstThink.range, thinkInfo.range),
        },
        events: concatArrays(firstThink.events, thinkInfo.events),
        toolCalls: [],
        timingSegments: [dropFirstRest ? first.events : firstThink.events, timingSegment],
      };
      finalGroups[firstIdx] = h;
      finalOrigin[firstIdx] = -1;
      holder = h;
      pendingIdx = -1;
      if (fRest.length > 0 && !dropFirstRest) {
        finalGroups.splice(firstIdx + 1, 0, stripThinkingFromGroup(first, fRest));
        finalOrigin.splice(firstIdx + 1, 0, -1);
      }
      pushRest();
    } else {
      // First thinking group of the run: keep in place until a second
      // thinking group arrives, so single-thinking runs render unchanged.
      pendingIdx = finalGroups.length;
      finalGroups.push(g);
      finalOrigin.push(origin);
    }
    if (hasRealText) resetRun();
  }
  const tailRunOpen = holder !== undefined || pendingIdx >= 0;

  // Pass 4a: The successful result payload repeats the final assistant text:
  // Claude Code sends it twice, and the server fills an empty payload, such as
  // Codex's, from the turn's text. The completion card shows the answer: drop
  // the preceding text group, keyed or not, when it matches the payload.
  for (let i = 1; i < finalGroups.length; i++) {
    const group = finalGroups[i];
    if (!group) throw new Error("Missing result group");
    const result = group.events.find((event) => event.kind === "result")?.result;
    const previous = finalGroups[i - 1];
    if (
      result &&
      !result.isError &&
      result.result.trim() !== "" &&
      previous?.kind === "text" &&
      renderedText(previous).trim() === result.result.trim()
    ) {
      finalGroups[i] = { ...group, resultReplacesText: true };
      finalOrigin[i] = -1;
      finalGroups.splice(i - 1, 1);
      finalOrigin.splice(i - 1, 1);
      i--;
    }
  }

  // Pass 4b: Mark tool calls as implicitly done when later events prove
  // completion. Within a group, every non-last non-background call is done (the
  // agent moved on to the next call). Later root-owned groups finish legacy
  // root calls; unresolved child activity does not provide completion evidence
  // for them.
  const lastRootGroupIdx = finalGroups.findLastIndex((group) => group.events.some((event) => !isChildEvent(event)));
  let pendingLegacyGroup = -1;
  for (let i = 0; i < finalGroups.length; i++) {
    const g = finalGroups[i];
    if (!g || g.tool || g.kind !== "action" || g.toolCalls.length === 0) continue;
    let needsClone = false;
    if (i < lastRootGroupIdx) {
      needsClone = g.toolCalls.some((tc) => !tc.done);
      if (needsClone) {
        finalGroups[i] = { ...g, toolCalls: g.toolCalls.map((tc) => (tc.done ? tc : { ...tc, done: true })) };
        finalOrigin[i] = -1;
      }
    } else {
      // Last action group: mark all but the final non-background call as done.
      for (let j = 0; j < g.toolCalls.length - 1; j++) {
        const call = g.toolCalls[j];
        if (call && !call.use.background && !call.done) {
          needsClone = true;
          break;
        }
      }
      if (needsClone) {
        const lastCallIdx = g.toolCalls.length - 1;
        finalGroups[i] = {
          ...g,
          toolCalls: g.toolCalls.map((call, j) =>
            j < lastCallIdx && !call.use.background && !call.done ? { ...call, done: true } : call,
          ),
        };
        finalOrigin[i] = -1;
      }
      if (finalGroups[i]?.toolCalls.some((call) => !call.done)) pendingLegacyGroup = i;
    }
  }

  const rawToFinal = new Array<number>(rawGroups.length).fill(-1);
  for (let finalIdx = 0; finalIdx < finalOrigin.length; finalIdx++) {
    const rawIdx = finalOrigin[finalIdx] ?? -1;
    if (rawIdx >= 0) rawToFinal[rawIdx] = finalIdx;
  }
  return { groups: finalGroups, rawToFinal, tailRunOpen, pendingLegacyGroup };
}

function finishScopedTools(groups: MessageGroup[]): MessageGroup[] {
  return groups.map((group) =>
    group.tool
      ? {
          ...group,
          tool: { ...group.tool, ended: true },
          toolCalls: group.toolCalls.map((call) => (call.use.background ? call : { ...call, done: true })),
        }
      : group,
  );
}

// Groups consecutive events for cohesive rendering.
//
// IncrementalMessageGrouper shares the same Pass 1 stream and finalizer so
// incremental streaming batches match one-shot grouping across all harnesses.
export function groupMessages(msgs: EventMessage[]): MessageGroup[] {
  return groupMessagesAfter(msgs, new Map());
}

export function groupMessagesAfter(
  msgs: EventMessage[],
  priorPeaks: ReadonlyMap<string, RateLimitPeak>,
): MessageGroup[] {
  const stream = new RawGroupStream(priorPeaks);
  for (const ev of msgs) stream.push(ev, 0, null, false);
  return finalizeGroups(stream.rawGroups).groups;
}

// Incremental wrapper around groupMessages. Each instance owns one stream's
// Pass 1 state, so concurrently mounted task views cannot affect each other.
// Routine streaming deltas and metadata update the cached output in O(1) with
// copy-on-write; structural transitions feed only new events into Pass 1 and
// re-finalize the compact raw groups rather than re-scanning the full turn.
export class IncrementalMessageGrouper {
  private previousLength = 0;
  private rateLimitPeaks = new Map<string, RateLimitPeak>();
  private stream = new RawGroupStream(new Map());
  private result: MessageGroup[] | null = null;
  private rawToFinal: number[] = [];
  private tailRunOpen = false;
  private pendingLegacyGroup = -1;
  private ended = false;
  private firstEvent: EventMessage | null = null;
  private lastEvent: EventMessage | null = null;

  finish(): MessageGroup[] {
    if (this.ended) return this.result ?? [];
    this.ended = true;
    this.result = finishScopedTools(this.result ?? []);
    return this.result;
  }

  reset(peaks: ReadonlyMap<string, RateLimitPeak>): void {
    this.previousLength = 0;
    this.rateLimitPeaks = new Map(peaks);
    this.stream.reset(this.rateLimitPeaks);
    this.result = null;
    this.rawToFinal = [];
    this.tailRunOpen = false;
    this.pendingLegacyGroup = -1;
    this.ended = false;
    this.firstEvent = null;
    this.lastEvent = null;
  }

  group(msgs: EventMessage[]): MessageGroup[] {
    const previous = this.result;
    const isPrefixContinuation =
      previous !== null &&
      this.previousLength <= msgs.length &&
      (this.previousLength === 0 || (msgs[0] === this.firstEvent && msgs[this.previousLength - 1] === this.lastEvent));

    if (!isPrefixContinuation) {
      this.stream.reset(this.rateLimitPeaks);
      for (const ev of msgs) this.stream.push(ev, 0, null, this.ended);
      return this.publishFinalized(msgs);
    }

    if (msgs.length === this.previousLength) return previous;

    const publishedCount = this.stream.rawGroups.length;
    const dirtyRaw = new Set<number>();
    let nextResult: MessageGroup[] | null = null;
    let changed = false;
    let needFinalize = false;

    const ensureResult = (): MessageGroup[] => {
      if (!nextResult) nextResult = previous.slice();
      return nextResult;
    };

    const completePendingLegacy = (res: MessageGroup[], rootEvent: boolean): void => {
      if (!rootEvent || this.pendingLegacyGroup < 0) return;
      const pending = res[this.pendingLegacyGroup];
      if (!pending) {
        this.pendingLegacyGroup = -1;
        return;
      }
      res[this.pendingLegacyGroup] = {
        ...pending,
        toolCalls: pending.toolCalls.map((call) => (call.done ? call : { ...call, done: true })),
      };
      // That finalized tool group now diverges from its raw group's done flags.
      for (let i = 0; i < this.rawToFinal.length; i++) {
        if (this.rawToFinal[i] === this.pendingLegacyGroup) {
          this.rawToFinal[i] = -1;
          break;
        }
      }
      this.pendingLegacyGroup = -1;
    };

    for (let i = this.previousLength; i < msgs.length; i++) {
      const ev = msgs[i];
      if (!ev) throw new Error("Missing message event");
      const kind = this.stream.push(ev, publishedCount, dirtyRaw, this.ended);
      if (kind === PUSH_NOOP) continue;
      changed = true;
      if (needFinalize) continue;

      if (kind === PUSH_STRUCTURAL) {
        needFinalize = true;
        continue;
      }

      const rawIdx = this.stream.outcomeRawIdx;
      const rawGroups = this.stream.rawGroups;
      const updated = rawGroups[rawIdx];
      if (!updated) throw new Error("Missing updated raw message group");

      if (kind === PUSH_UPDATED) {
        const finalIdx = this.rawToFinal[rawIdx] ?? -1;
        if (finalIdx < 0) {
          needFinalize = true;
          continue;
        }
        const target = ensureResult();
        if (updated.tool || updated.kind === "widget") {
          target[finalIdx] = updated;
          continue;
        }
        if (updated.messageKey) {
          const nextGroup = target[finalIdx + 1];
          if (nextGroup?.events.some((e) => e.kind === "result")) {
            needFinalize = true;
            continue;
          }
          target[finalIdx] = updated;
          continue;
        }
        if (rawIdx === rawGroups.length - 1 && finalIdx === target.length - 1) {
          if (updated.kind === "action" && updated.toolCalls.length === 0) {
            target[finalIdx] = updated;
            continue;
          }
          if (updated.kind === "text" && !this.stream.outcomePrevBlankText && !this.stream.outcomeNextBlankText) {
            target[finalIdx] = updated;
            continue;
          }
        }
        needFinalize = true;
        continue;
      }

      if (kind === PUSH_CONVERTED) {
        const finalIdx = this.rawToFinal[rawIdx] ?? -1;
        const target = ensureResult();
        const before = finalIdx > 0 ? target[finalIdx - 1] : undefined;
        const beforeIsLegacyTool = before !== undefined && isLegacyToolGroup(before);
        if (
          rawIdx === rawGroups.length - 1 &&
          finalIdx === target.length - 1 &&
          !this.stream.outcomeNextBlankText &&
          !beforeIsLegacyTool
        ) {
          completePendingLegacy(target, !isChildEvent(ev));
          target[finalIdx] = updated;
          this.tailRunOpen = false;
          continue;
        }
        needFinalize = true;
        continue;
      }

      // kind === PUSH_APPENDED
      const res = ensureResult();
      const prevFinal = res.length > 0 ? res[res.length - 1] : undefined;
      if (updated.messageKey || updated.tool || updated.kind === "widget") {
        completePendingLegacy(res, this.stream.outcomeRootEvent);
        this.rawToFinal[rawIdx] = res.length;
        res.push(updated);
        this.tailRunOpen = false;
        continue;
      }
      if (updated.kind === "action" && updated.toolCalls.length === 0) {
        const prevIsLegacyTool = prevFinal !== undefined && isLegacyToolGroup(prevFinal);
        if (!this.tailRunOpen && !prevIsLegacyTool) {
          completePendingLegacy(res, this.stream.outcomeRootEvent);
          this.rawToFinal[rawIdx] = res.length;
          res.push(updated);
          this.tailRunOpen = true;
          continue;
        }
        needFinalize = true;
        continue;
      }
      if (updated.kind === "text" && !this.stream.outcomeNextBlankText) {
        completePendingLegacy(res, this.stream.outcomeRootEvent);
        this.rawToFinal[rawIdx] = res.length;
        res.push(updated);
        this.tailRunOpen = false;
        continue;
      }
      needFinalize = true;
    }

    this.previousLength = msgs.length;
    this.firstEvent = msgs[0] ?? null;
    this.lastEvent = msgs.at(-1) ?? null;

    if (!changed) return previous;
    if (needFinalize) return this.publishFinalized(msgs);
    this.result = nextResult ?? previous;
    return this.result;
  }

  private publishFinalized(msgs: EventMessage[]): MessageGroup[] {
    const finalized = finalizeGroups(this.stream.rawGroups);
    this.result = this.ended ? finishScopedTools(finalized.groups) : finalized.groups;
    this.rawToFinal = finalized.rawToFinal;
    this.tailRunOpen = finalized.tailRunOpen;
    this.pendingLegacyGroup = finalized.pendingLegacyGroup;
    this.previousLength = msgs.length;
    this.firstEvent = msgs[0] ?? null;
    this.lastEvent = msgs.at(-1) ?? null;
    return this.result;
  }
}

// Splits message groups into turns separated by "result" events.
export function groupTurns(groups: MessageGroup[]): Turn[] {
  const turns: Turn[] = [];
  let current: MessageGroup[] = [];
  let firstTs = 0;
  let lastTs = 0;
  let hasTs = false;
  // Authoritative duration from the result event (seconds → ms). Undefined for
  // live incomplete turns, which fall back to ts-based computation.
  // ResultMessage.DurationMs is per-invocation (not cumulative), use directly.
  let resultDurationMs: number | undefined;
  let resultPayload: EventResult | undefined;
  let openingAnswer: string | null = null;

  function flush() {
    if (current.length > 0) {
      const durationMs = resultDurationMs ?? Math.max(0, lastTs - firstTs);
      turns.push({ groups: current, durationMs, result: resultPayload, openingAnswer });
      const answered = current.findLast((group) => group.kind === "ask" && group.answerOpensTurn);
      openingAnswer = answered?.answerText ?? null;
      current = [];
      firstTs = 0;
      lastTs = 0;
      hasTs = false;
      resultDurationMs = undefined;
      resultPayload = undefined;
    }
  }

  for (const g of groups) {
    current.push(g);
    const range = g.range ?? g.content?.range ?? g.tool?.range;
    if (range) {
      firstTs = hasTs ? Math.min(firstTs, range.start) : range.start;
      lastTs = Math.max(lastTs, range.end);
      hasTs = true;
    }
    for (const ev of g.events) {
      if (ev.ts > 0) {
        if (!hasTs) {
          firstTs = ev.ts;
          lastTs = ev.ts;
          hasTs = true;
        } else {
          firstTs = Math.min(firstTs, ev.ts);
          lastTs = Math.max(lastTs, ev.ts);
        }
      }
      if (ev.kind === "result" && ev.result !== undefined && !isChildEvent(ev)) {
        resultPayload = ev.result;
        const durationMs = Math.round((ev.result.duration ?? 0) * 1000);
        if (durationMs > 0) {
          resultDurationMs = durationMs;
        }
      }
    }
    if (g.kind === "other" && g.events.some((ev) => ev.kind === "result" && !isChildEvent(ev))) {
      flush();
    }
  }
  flush();
  return turns;
}

// Flat display item for the message list. A "turn" item is a past turn's
// toggle row; an expanded turn's groups follow it as indented "group" items.
export type MsgItem =
  | { kind: "sessionBoundary"; event: EventMessage; key: string }
  | { kind: "turn"; turn: Turn; expanded: boolean; key: string }
  | { kind: "group"; group: MessageGroup; isLive: boolean; key: string; indent?: "turn" };

// turnKey identifies the index-th turn of a session for expansion state and
// row anchors: "<sessionKey>:turn:<index>:<firstEventTs>". Callers that read
// the start time back take the last ":"-separated field.
export function turnKey(sessionKey: string, index: number, turn: Turn): string {
  return `${sessionKey}:turn:${index}:${turn.groups[0]?.events[0]?.ts ?? ""}`;
}

// Builds flat items for a list of turns within a session.
// All turns in this list are collapsible (caller handles the live turn separately).
export function buildTurnItems(turns: Turn[], expandedTurnKeys: ReadonlySet<string>, sessionKey: string): MsgItem[] {
  const items: MsgItem[] = [];
  for (const [i, turn] of turns.entries()) {
    const key = turnKey(sessionKey, i, turn);
    const expanded = expandedTurnKeys.has(key);
    items.push({ kind: "turn", turn, expanded, key });
    if (expanded) {
      for (const [j, group] of turn.groups.entries()) {
        items.push({
          kind: "group",
          group,
          isLive: false,
          key: group.messageKey ? `message:${group.messageKey}` : `${key}-g${j}`,
          indent: "turn",
        });
      }
    }
  }
  return items;
}

export function toolCountSummary(calls: ToolCall[]): string {
  const counts = new Map<string, number>();
  for (const tc of calls) {
    const n = tc.use.name;
    counts.set(n, (counts.get(n) ?? 0) + 1);
  }
  return Array.from(counts.entries())
    .map(([name, c]) => (c > 1 ? `${name} \u00d7${c}` : name))
    .join(", ");
}

export function toolCallDurations(events: readonly EventMessage[]): ReadonlyMap<string, number> {
  const starts = new Map<string, number>();
  const durations = new Map<string, number>();
  for (const event of events) {
    const use = event.toolUse;
    if (event.kind === "toolUse" && use && event.ts > 0) {
      starts.set(use.toolUseID, event.ts);
      continue;
    }
    const result = event.toolResult;
    if (event.kind !== "toolResult" || !result) continue;
    const start = starts.get(result.toolUseID) ?? 0;
    const duration = toolResultDurationMs(result, start, event.ts);
    if (duration !== null) durations.set(result.toolUseID, duration);
  }
  return durations;
}

export function toolResultDurationMs(result: EventToolResult, startTs: number, resultTs: number): number | null {
  if (result.duration > 0) return result.duration * 1000;
  return startTs > 0 && resultTs > startTs ? resultTs - startTs : null;
}

export function toolCallDurationMs(call: ToolCall, durations: ReadonlyMap<string, number>): number | null {
  if (call.durationMs !== undefined) return call.durationMs;
  if (call.result) {
    const explicit = toolResultDurationMs(call.result, 0, 0);
    if (explicit !== null) return explicit;
  }
  return durations.get(call.use.toolUseID) ?? null;
}

// turnPrompt is the input that started the turn on one line: the first user
// prompt, an image count for an image-only prompt, or the answer to the
// previous turn's question. It is null when no input started the turn.
export function turnPrompt(turn: Turn): string | null {
  const input = turn.groups.find((group) => group.kind === "userInput")?.events[0]?.userInput;
  if (input) {
    const text = oneLine(input.text);
    if (text) return text;
    const images = input.images?.length ?? 0;
    if (images > 0) return images === 1 ? "1 image" : `${images} images`;
  }
  const answer = oneLine(turn.openingAnswer ?? "");
  return answer ? `Answer: ${answer}` : null;
}

function oneLine(text: string): string {
  return text.replace(/\s+/g, " ").trim();
}

export function turnSummary(turn: Turn): string {
  const calls = turn.groups.flatMap((group) => (group.kind === "action" ? group.toolCalls : []));
  return calls.length ? toolCountSummary(calls) : "no tool calls";
}
