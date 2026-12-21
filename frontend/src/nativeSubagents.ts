// Folds native lifecycles and routes canonical child messages without building undisclosed transcripts.

import type { EventMessage, EventMessageSource, EventNativeSubagent } from "@sdk/types.gen";

import type { MessageGroup, MsgItem, Turn } from "./grouping";
import { childAgentID } from "./grouping";
import { modelName } from "./formatting";

export interface NativeActivity extends EventNativeSubagent {
  source?: EventMessageSource;
  messages?: EventMessage[];
  startedAt: number | null;
  endedAt: number | null;
  // anchorTs positions the card in the transcript: the observation that created
  // it or last changed its folded lifecycle status. A running card therefore
  // stays at its spawn while heartbeats arrive, and moves once when it settles.
  // 0 when no observation carried a timestamp.
  anchorTs: number;
}

// nativeModelEffort formats the model and effort a harness reported for a card.
// text is `model · effort` without the model's provider prefix; full keeps the
// prefix, and prefixed reports whether text hides one. It returns null when the
// harness reported neither.
export function nativeModelEffort(activity: {
  model?: string;
  effort?: string;
}): { text: string; full: string; prefixed: boolean } | null {
  if (!activity.model && !activity.effort) return null;
  const name = modelName(activity.model ?? "");
  const join = (model: string) => [model, activity.effort ?? ""].filter(Boolean).join(" · ");
  return { text: join(name.short), full: join(activity.model ?? ""), prefixed: name.prefixed };
}

export function nativeTerminal(status: string): boolean {
  return status === "completed" || status === "failed" || status === "interrupted";
}

// Missing terminal evidence is not success or interruption. A settled parent or
// incomplete historical window makes a running observation stale, not terminal.
export function nativeActivityStatus(activity: { status: string }, settled: boolean): string {
  if (settled && activity.status === "running") return "Last observed running · outcome unknown";
  if (activity.status === "unknown") return "Completion not reported";
  return activity.status.charAt(0).toUpperCase() + activity.status.slice(1);
}

export class NativeActivityTracker {
  private processed = 0;
  private firstEvent: EventMessage | null = null;
  private lastEvent: EventMessage | null = null;
  private byID = new Map<string, NativeActivity>();
  private snapshot: NativeActivity[] = [];
  private messagesByAgent = new Map<string, EventMessage[]>();
  private byDelegation = new Map<string, Map<string, Set<string>>>();
  private pendingNamespaces = new Map<string, Set<string>>();
  routingRevision = 0;

  ownerFor(event: EventMessage): string | null {
    const canonical = childAgentID(event);
    if (canonical) return canonical;
    const source = event.source;
    if (!source?.delegationToolUseID) return null;
    const namespace = source.rootThreadID || source.threadID || "";
    const candidates = new Set<string>();
    for (const [scope, ids] of this.byDelegation.get(source.delegationToolUseID) ?? []) {
      if (namespace && scope && namespace !== scope) continue;
      if (!scope && (this.pendingNamespaces.get(source.delegationToolUseID)?.size ?? 0) > 1) continue;
      for (const id of ids) candidates.add(id);
    }
    return candidates.size === 1 ? (candidates.values().next().value ?? null) : null;
  }

  derive(messages: readonly EventMessage[]): NativeActivity[] {
    const reset =
      messages.length < this.processed ||
      (this.processed > 0 && (messages[0] !== this.firstEvent || messages[this.processed - 1] !== this.lastEvent));
    let changed = reset;
    if (reset) {
      this.byID.clear();
      this.messagesByAgent.clear();
      this.byDelegation.clear();
      this.pendingNamespaces.clear();
      this.routingRevision++;
      this.processed = 0;
    }
    // Discover reported relationships before routing actor events. New or
    // ambiguous correlation is a structural change; ordinary deltas never replay history.
    let routingChanged = false;
    for (let i = this.processed; i < messages.length; i++) {
      const event = messages[i];
      if (!event) throw new Error("Missing timeline event");
      const namespace = event.source?.rootThreadID || event.source?.threadID || "";
      const delegation = event.source?.delegationToolUseID;
      if (delegation && !event.source?.agentID) {
        const pendingScopes = this.pendingNamespaces.get(delegation) ?? new Set<string>();
        if (!pendingScopes.has(namespace)) routingChanged = true;
        pendingScopes.add(namespace);
        this.pendingNamespaces.set(delegation, pendingScopes);
      }
      const native = event.nativeSubagent;
      if (event.kind !== "nativeSubagent" || !native?.toolUseID || !native.id) continue;
      const scopes = this.byDelegation.get(native.toolUseID) ?? new Map<string, Set<string>>();
      const ids = scopes.get(namespace) ?? new Set<string>();
      if (!ids.has(native.id)) routingChanged = true;
      ids.add(native.id);
      scopes.set(namespace, ids);
      this.byDelegation.set(native.toolUseID, scopes);
    }
    if (routingChanged) {
      this.routingRevision++;
      if (this.processed > 0) {
        this.byID.clear();
        this.messagesByAgent.clear();
        this.processed = 0;
      }
      changed = true;
    }
    const changedChildren = new Set<string>();
    const appendChildMessage = (id: string, event: EventMessage): void => {
      let transcript = this.messagesByAgent.get(id);
      if (!transcript) {
        transcript = [];
        this.messagesByAgent.set(id, transcript);
        const existing = this.byID.get(id);
        if (existing) this.byID.set(id, { ...existing, anchorTs: existing.startedAt ?? event.ts });
        else this.byID.set(id, { id, status: "unknown", startedAt: null, endedAt: null, anchorTs: event.ts });
      }
      transcript.push(event);
      changedChildren.add(id);
      changed = true;
    };
    for (let i = this.processed; i < messages.length; i++) {
      const ev = messages[i];
      if (!ev) throw new Error("Missing timeline event");
      // Lifecycle subjects must fold globally even when their actor is another child.
      const lifecycle =
        ev.kind === "nativeSubagent" || ev.kind === "backgroundCommand" || ev.kind === "backgroundRetired";
      const childID = lifecycle ? null : this.ownerFor(ev);
      if (childID !== null) {
        if (ev.kind !== "rateLimit" || ev.rateLimit?.rateLimitType === "thread_goal") appendChildMessage(childID, ev);
        continue;
      }
      // A card the harness stopped listing ends as unknown, unlike a lifecycle
      // update with an unknown status, which keeps the folded status.
      const retired = ev.kind === "backgroundRetired" ? this.byID.get(ev.backgroundRetired?.id ?? "") : undefined;
      if (retired?.status === "running") {
        this.byID.set(retired.id, {
          ...retired,
          status: "unknown",
          anchorTs: this.messagesByAgent.has(retired.id) || ev.ts <= 0 ? retired.anchorTs : ev.ts,
        });
        changed = true;
        continue;
      }
      const s = ev.nativeSubagent;
      if (ev.kind !== "nativeSubagent" || !s?.id) continue;
      const old = this.byID.get(s.id);
      if (s.runID && old?.runID && s.runID < old.runID) continue;
      const resumed = !!s.runID && s.runID !== old?.runID;
      const status = old && !resumed && (nativeTerminal(old.status) || s.status === "unknown") ? old.status : s.status;
      const next: NativeActivity = {
        ...s,
        runID: s.runID || old?.runID,
        source: old?.source ?? ev.source,
        messages: old?.messages,
        toolUseID: old?.toolUseID || s.toolUseID,
        scope: old?.scope || s.scope,
        groupID: old?.groupID || s.groupID,
        label: old?.label || s.label,
        // A later report replaces the model and effort; an omission keeps them.
        model: s.model || old?.model,
        effort: s.effort || old?.effort,
        // A resumed run carries its own prompt.
        prompt: resumed ? s.prompt : old?.prompt || s.prompt,
        // A terminal observation upgrades an interim result, but terminal
        // results do not overwrite each other.
        result: resumed
          ? s.result
          : s.result && (!old?.result || (!nativeTerminal(old.status) && nativeTerminal(s.status)))
            ? s.result
            : old?.result || s.result,
        status,
        // Detachment is monotonic: a background launch stays background.
        background: old?.background || s.background,
        // Reposition only on creation or a folded status change, so running
        // heartbeats do not drag an active card toward the newest content.
        anchorTs:
          old && this.messagesByAgent.has(s.id)
            ? old.anchorTs
            : !old || status !== old.status
              ? ev.ts > 0
                ? ev.ts
                : (old?.anchorTs ?? 0)
              : old.anchorTs,
        startedAt: (!resumed ? old?.startedAt : null) ?? (s.status === "running" && ev.ts > 0 ? ev.ts : null),
        endedAt: (!resumed ? old?.endedAt : null) ?? (nativeTerminal(s.status) && ev.ts > 0 ? ev.ts : null),
      };
      if (
        old &&
        Object.keys(next).every((key) => next[key as keyof NativeActivity] === old[key as keyof NativeActivity])
      )
        continue;
      this.byID.set(s.id, next);
      if (this.messagesByAgent.has(s.id)) changedChildren.add(s.id);
      changed = true;
    }
    for (const id of changedChildren) {
      const transcript = this.messagesByAgent.get(id);
      const activity = this.byID.get(id);
      if (transcript && activity) {
        this.byID.set(id, { ...activity, messages: transcript });
      }
    }
    this.processed = messages.length;
    this.firstEvent = messages[0] ?? null;
    this.lastEvent = messages.at(-1) ?? null;
    if (changed) this.snapshot = [...this.byID.values()];
    return this.snapshot;
  }
}

function groupEndTs(group: MessageGroup): number {
  if (group.messageKey) return group.events[0]?.ts ?? 0;
  let max = 0;
  for (const ev of group.events) if (ev.ts > max) max = ev.ts;
  return max;
}

function turnEndTs(turn: Turn): number {
  let max = 0;
  for (const group of turn.groups) max = Math.max(max, groupEndTs(group));
  return max;
}

// itemAnchor returns when an item can first anchor a card, and the timestamp
// through which it represents transcript content. A collapsed turn stands for
// all its content, so it anchors a card from its start. An expanded turn's row
// only introduces the groups that follow it, so it never anchors a card.
function itemAnchor(item: MsgItem): { fromTs: number; endTs: number } | null {
  switch (item.kind) {
    case "group": {
      const endTs = groupEndTs(item.group);
      return { fromTs: endTs, endTs };
    }
    case "turn":
      return item.expanded ? null : { fromTs: item.turn.groups[0]?.events[0]?.ts ?? 0, endTs: turnEndTs(item.turn) };
    case "sessionBoundary":
      return null;
  }
}

interface AnchorEntry {
  key: string;
  fromTs: number;
}

export interface AnchorIndex {
  readonly prefix: readonly AnchorEntry[];
  readonly suffix: readonly AnchorEntry[];
  readonly lastEndTs: number;
}

const emptyAnchorIndex: AnchorIndex = { prefix: [], suffix: [], lastEndTs: 0 };

function collectAnchors(items: readonly MsgItem[], startEndTs: number): { entries: AnchorEntry[]; lastEndTs: number } {
  const entries: AnchorEntry[] = [];
  let lastEndTs = startEndTs;
  for (const item of items) {
    const anchor = itemAnchor(item);
    if (anchor === null) continue;
    // Items are chronological, but clamp so a missing timestamp cannot make a
    // later item a worse anchor than an earlier one.
    entries.push({ key: item.key, fromTs: Math.max(lastEndTs, anchor.fromTs) });
    lastEndTs = Math.max(lastEndTs, anchor.fromTs, anchor.endTs);
  }
  return { entries, lastEndTs };
}

function lastAnchorKeyAtOrBefore(entries: readonly AnchorEntry[], targetTs: number, fallback: string): string {
  let lo = 0;
  let hi = entries.length;
  while (lo < hi) {
    const mid = (lo + hi) >>> 1;
    const entry = entries[mid];
    if (entry && entry.fromTs <= targetTs) lo = mid + 1;
    else hi = mid;
  }
  const match = lo > 0 ? entries[lo - 1] : undefined;
  return match ? match.key : fallback;
}

// buildAnchorIndex indexes anchorable transcript items in chronological order.
// Passing a completed-item prefix extends it with live tail items without
// rescanning or copying the prefix on every streaming delta.
export function buildAnchorIndex(items: readonly MsgItem[], base: AnchorIndex | null): AnchorIndex {
  if (base === null) {
    if (items.length === 0) return emptyAnchorIndex;
    const initial = collectAnchors(items, 0);
    return { prefix: initial.entries, suffix: [], lastEndTs: initial.lastEndTs };
  }
  if (items.length === 0) return base;
  const prefix = base.suffix.length === 0 ? base.prefix : [...base.prefix, ...base.suffix];
  const { entries, lastEndTs } = collectAnchors(items, base.lastEndTs);
  if (entries.length === 0) return base;
  return { prefix, suffix: entries, lastEndTs };
}

// assignAnchorsFromIndex maps each activity to the key of the transcript item
// it renders below using binary search over a prebuilt AnchorIndex.
export function assignAnchorsFromIndex<T extends { anchorTs: number }>(
  index: AnchorIndex,
  activities: readonly T[],
): Map<string, T[]> {
  const byAnchor = new Map<string, T[]>();
  if (activities.length === 0) return byAnchor;
  const first = index.prefix[0] ?? index.suffix[0];
  if (!first) return byAnchor;
  const fallback = first.key;
  const suffixFirst = index.suffix[0];
  for (const activity of activities) {
    const key =
      suffixFirst && activity.anchorTs >= suffixFirst.fromTs
        ? lastAnchorKeyAtOrBefore(index.suffix, activity.anchorTs, fallback)
        : index.prefix.length > 0
          ? lastAnchorKeyAtOrBefore(index.prefix, activity.anchorTs, fallback)
          : fallback;
    const list = byAnchor.get(key);
    if (list) list.push(activity);
    else byAnchor.set(key, [activity]);
  }
  return byAnchor;
}

// assignNativeAnchors maps each activity to the key of the transcript item it
// renders below: the last content item at or before its anchor timestamp, or
// the collapsed turn that contains it. A settled card therefore appears where it settled, and a running card stays
// where it spawned. An activity before any content, or without a timestamp,
// falls back to the first anchorable item. The anchor rules are shared by every
// anchored card kind, so the entry type is the common timing shape rather than
// one activity type.
export function assignNativeAnchors<T extends { anchorTs: number }>(
  items: readonly MsgItem[],
  activities: readonly T[],
): Map<string, T[]> {
  if (activities.length === 0) return new Map();
  return assignAnchorsFromIndex(buildAnchorIndex(items, null), activities);
}

// Missing terminal evidence is not success or interruption. A settled parent or
// incomplete historical window makes a running observation stale, not terminal.
export function backgroundCommandStatus(activity: { status: string }, settled: boolean): string {
  if (settled && activity.status === "running") return "Last observed running · outcome unknown";
  return activity.status.charAt(0).toUpperCase() + activity.status.slice(1);
}
