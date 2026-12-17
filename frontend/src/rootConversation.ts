// Groups one server-selected root context into completed turns and incrementally updated live output.
import type { EventMessage } from "@sdk/types.gen";
import {
  aggregateMessageGroups,
  groupMessagesAfter,
  groupTurns,
  IncrementalMessageGrouper,
  isChildEvent,
  isSessionBoundary,
  messageIdentity,
  toolEventID,
  toolIdentity,
  updateWarningPercentages,
  type MessageGroup,
  type Turn,
} from "./grouping";

export interface RootConversation {
  turns: Turn[];
  groups: MessageGroup[];
}

function recordGroupKeys(groups: readonly MessageGroup[], toolKeys: Set<string>, msgKeys: Set<string>): void {
  for (const group of groups) {
    if (group.tool) {
      toolKeys.add(group.tool.key);
    } else if (group.messageKey) {
      msgKeys.add(group.messageKey);
    } else if (group.kind === "action") {
      for (const call of group.toolCalls) toolKeys.add(toolIdentity(call.source, call.use.toolUseID));
    } else if (group.kind === "widget" && group.widgetToolUseID) {
      toolKeys.add(toolIdentity(group.events[0]?.source, group.widgetToolUseID));
    } else if (group.kind === "ask" && group.ask?.toolUseID) {
      toolKeys.add(toolIdentity(group.events[0]?.source, group.ask.toolUseID));
    }
  }
}

function hasTrailingUnansweredAsk(groups: readonly MessageGroup[]): boolean {
  for (let i = groups.length - 1; i >= 0; i--) {
    const group = groups[i];
    if (!group) continue;
    if (group.kind === "ask" && !group.answerText) return true;
    if (group.kind !== "other") return false;
  }
  return false;
}

function hasOpenScopedTool(groups: readonly MessageGroup[]): boolean {
  return groups.some((group) => group.tool !== undefined && !group.tool.result && !group.tool.ended);
}

export class RootConversationProjection {
  private processed = 0;
  private first: EventMessage | null = null;
  private last: EventMessage | null = null;
  private completed: EventMessage[] = [];
  private completedTurns: Turn[] = [];
  private completedToolKeys = new Set<string>();
  private completedMsgKeys = new Set<string>();
  private completedHasLegacyTool = false;
  private completedUsageSinceLastTool = false;
  private completedHasOpenScopedTool = false;
  private completedTrailingAsk = false;
  private pending: EventMessage[] = [];
  private detached = new Set<string>();
  private warnings = new Map<string, number>();
  private liveGrouper = new IncrementalMessageGrouper();
  private grouped: MessageGroup[] | null = null;
  private snapshot: RootConversation = { turns: [], groups: [] };

  derive(
    messages: readonly EventMessage[],
    displayedAtRoot: (event: EventMessage) => boolean,
    reset: boolean,
  ): RootConversation {
    if (
      reset ||
      messages.length < this.processed ||
      (this.processed > 0 && (messages[0] !== this.first || messages[this.processed - 1] !== this.last))
    )
      this.reset();
    let committed = false;
    let needsRebuild = false;
    let addedTurns: Turn[] | null = null;
    for (let i = this.processed; i < messages.length; i++) {
      const event = messages[i];
      if (!event) throw new Error("Missing context event");
      if (displayedAtRoot(event) && (isChildEvent(event) || !isSessionBoundary(event))) {
        const id = this.detached.size > 0 && event.kind !== "toolUse" ? toolEventID(event) : null;
        const key = id && toolIdentity(event.source, id);
        if (key && this.detached.has(key)) {
          this.completed.push(event);
          if (event.kind === "toolResult") this.detached.delete(key);
          needsRebuild = true;
        } else {
          this.pending.push(event);
        }
      }
      if (event.kind === "result" && !isChildEvent(event)) {
        for (const id of event.result?.pendingToolUseIDs ?? []) this.detached.add(toolIdentity(event.source, id));
        const turnEvents = this.pending;
        this.pending = [];
        const hasPrior = this.completed.length > 0;
        if (!needsRebuild && (!hasPrior || !this.crossesPreviousTurn(turnEvents))) {
          const rawGroups = groupMessagesAfter(turnEvents, this.warnings);
          const turnGroups = aggregateMessageGroups(rawGroups);
          const nextTurns = groupTurns(turnGroups);
          if (nextTurns.length > 0) {
            addedTurns ??= [];
            for (const turn of nextTurns) addedTurns.push(turn);
          }
          this.recordCompletedTurn(turnEvents, rawGroups, turnGroups);
        } else {
          needsRebuild = true;
        }
        for (const root of turnEvents) {
          this.completed.push(root);
          updateWarningPercentages(this.warnings, root);
        }
        committed = true;
      }
    }
    this.processed = messages.length;
    this.first = messages[0] ?? null;
    this.last = messages.at(-1) ?? null;
    let turns = this.snapshot.turns;
    if (needsRebuild) {
      this.rebuildCompleted();
      turns = this.completedTurns;
    } else if (addedTurns !== null) {
      this.completedTurns = [...this.completedTurns, ...addedTurns];
      turns = this.completedTurns;
    }
    if (committed) {
      this.liveGrouper.reset(this.warnings);
      this.grouped = null;
    }
    const grouped = this.liveGrouper.group(this.pending);
    const groups = grouped === this.grouped ? this.snapshot.groups : aggregateMessageGroups(grouped);
    this.grouped = grouped;
    if (turns !== this.snapshot.turns || groups !== this.snapshot.groups) this.snapshot = { turns, groups };
    return this.snapshot;
  }
  clear(): void {
    this.snapshot.turns.length = 0;
    this.snapshot.groups.length = 0;
    this.reset();
  }
  private crossesPreviousTurn(turnEvents: readonly EventMessage[]): boolean {
    const checkTools = this.completedToolKeys.size > 0;
    const checkMsgs = this.completedMsgKeys.size > 0;
    let sawUsage = this.completedUsageSinceLastTool;
    let prevThread = "";
    let prevTurn = "";
    let prevItem = "";
    let prevChannel = "";
    for (const ev of turnEvents) {
      const kind = ev.kind;
      if (this.completedTrailingAsk && kind === "userInput") return true;
      if (this.completedHasOpenScopedTool && kind === "result" && ev.source !== undefined) return true;
      if (kind === "usage") {
        sawUsage = true;
        continue;
      }
      if (kind === "toolUse" && !ev.source && ev.toolUse) {
        if (!sawUsage && this.completedHasLegacyTool) return true;
        sawUsage = false;
      }
      if (checkTools) {
        const toolID = toolEventID(ev);
        if (toolID !== null && this.completedToolKeys.has(toolIdentity(ev.source, toolID))) return true;
        if (
          kind === "widget" &&
          ev.widget?.toolUseID &&
          this.completedToolKeys.has(toolIdentity(ev.source, ev.widget.toolUseID))
        )
          return true;
        if (
          kind === "widgetDelta" &&
          ev.widgetDelta?.toolUseID &&
          this.completedToolKeys.has(toolIdentity(ev.source, ev.widgetDelta.toolUseID))
        )
          return true;
        if (
          kind === "ask" &&
          ev.ask?.toolUseID &&
          this.completedToolKeys.has(toolIdentity(ev.source, ev.ask.toolUseID))
        )
          return true;
      }
      if (checkMsgs && (kind === "textDelta" || kind === "text" || kind === "thinkingDelta" || kind === "thinking")) {
        const source = ev.source;
        if (source?.threadID && source.turnID && source.itemID) {
          const channel = kind === "thinking" || kind === "thinkingDelta" ? "thinking" : "text";
          if (
            source.threadID !== prevThread ||
            source.turnID !== prevTurn ||
            source.itemID !== prevItem ||
            channel !== prevChannel
          ) {
            prevThread = source.threadID;
            prevTurn = source.turnID;
            prevItem = source.itemID;
            prevChannel = channel;
            const msgKey = messageIdentity(ev);
            if (msgKey !== null && this.completedMsgKeys.has(msgKey)) return true;
          }
        }
      }
    }
    return false;
  }
  private recordCompletedTurn(
    turnEvents: readonly EventMessage[],
    rawGroups: readonly MessageGroup[],
    turnGroups: readonly MessageGroup[],
  ): void {
    recordGroupKeys(rawGroups, this.completedToolKeys, this.completedMsgKeys);
    for (const ev of turnEvents) {
      if (ev.kind === "usage") this.completedUsageSinceLastTool = true;
      else if (ev.kind === "toolUse" && !ev.source && ev.toolUse) {
        this.completedHasLegacyTool = true;
        this.completedUsageSinceLastTool = false;
      }
    }
    if (hasOpenScopedTool(turnGroups)) this.completedHasOpenScopedTool = true;
    this.completedTrailingAsk = hasTrailingUnansweredAsk(turnGroups);
  }
  private rebuildCompleted(): void {
    const rawGroups = groupMessagesAfter(this.completed, new Map());
    const groups = aggregateMessageGroups(rawGroups);
    this.completedTurns = groupTurns(groups);
    this.completedToolKeys.clear();
    this.completedMsgKeys.clear();
    recordGroupKeys(rawGroups, this.completedToolKeys, this.completedMsgKeys);
    this.completedHasLegacyTool = false;
    this.completedUsageSinceLastTool = false;
    for (const ev of this.completed) {
      if (ev.kind === "usage") this.completedUsageSinceLastTool = true;
      else if (ev.kind === "toolUse" && !ev.source && ev.toolUse) {
        this.completedHasLegacyTool = true;
        this.completedUsageSinceLastTool = false;
      }
    }
    this.completedHasOpenScopedTool = hasOpenScopedTool(groups);
    this.completedTrailingAsk = hasTrailingUnansweredAsk(groups);
  }
  private reset(): void {
    this.processed = 0;
    this.first = this.last = null;
    this.completed = [];
    this.completedTurns = [];
    this.completedToolKeys.clear();
    this.completedMsgKeys.clear();
    this.completedHasLegacyTool = false;
    this.completedUsageSinceLastTool = false;
    this.completedHasOpenScopedTool = false;
    this.completedTrailingAsk = false;
    this.pending = [];
    this.detached.clear();
    this.warnings = new Map();
    this.liveGrouper = new IncrementalMessageGrouper();
    this.grouped = null;
    this.snapshot = { turns: [], groups: [] };
  }
}
