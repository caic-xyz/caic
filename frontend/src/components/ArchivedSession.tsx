// ArchivedSession lazily discloses a closed context section, its turns, prior skills, and anchored sync attempts.

import { createMemo, For, Show, untrack, type Accessor, type JSX } from "solid-js";
import LoadingIcon from "@material-symbols/svg-400/outlined/progress_activity.svg?solid";
import type { EventMessage, HistorySection } from "@sdk/types.gen";

import type { AgentTime } from "../agentRuns";
import { sessionAnchor, turnAnchor } from "../anchorKeys";
import { contextEndCause } from "../contextEnd";
import {
  aggregateMessageGroups,
  buildTurnItems,
  groupMessages,
  groupTurns,
  isSessionBoundary,
  turnKey,
  type MessageGroup,
} from "../grouping";
import { createHistoryDisclosure } from "../historyDisclosure";
import { historyPositionKey } from "../historyPosition";
import { displayedAtRoot as historyRoot } from "../historyRouting";
import { assignNativeAnchors } from "../nativeSubagents";
import { SyncActivityTracker } from "../syncActivity";
import { useTaskTimeline } from "../TaskTimelineContext";
import AgentTimeLabel from "./AgentTimeLabel";
import AgentTimeline from "./AgentTimeline";
import ContextEndIcon from "./ContextEndIcon";
import { ContextDurationLink } from "./InvocationDurations";
import Alert from "./Alert";
import RetryButton from "./RetryButton";
import { errorMessage } from "../errors";
import SkillStrip from "./SkillStrip";
import SyncActivity from "./SyncActivity";
import TurnRow from "./TurnRow";
import styles from "./ArchivedSession.module.css";
import transcriptStyles from "./transcriptPrimitives.module.css";

export default function ArchivedSession(props: {
  section: HistorySection;
  taskId: string;
  open: boolean;
  onToggle: (event: MouseEvent) => void;
  expandedTurns: ReadonlySet<string>;
  onToggleTurn: (event: MouseEvent, key: string) => void;
  renderGroups: (groups: Accessor<MessageGroup[]>, position: (event: EventMessage) => string | null) => JSX.Element;
  renderRuns: () => JSX.Element;
  agentTime: AgentTime | null;
  /** The longest elapsed time among the collapsible contexts, which scales the timeline. */
  longestContextMs: number;
  turnAgentTime: (turn: number) => AgentTime | null;
  longestTurnMs: number;
}) {
  const cause = () => contextEndCause(props.section);
  const summary = () => {
    const section = props.section;
    const parts = [`${section.turnCount} ${section.turnCount === 1 ? "turn" : "turns"}`];
    if (cause() === null) parts.unshift("Current context");
    if (section.toolCount) parts.push(`${section.toolCount} ${section.toolCount === 1 ? "tool call" : "tool calls"}`);
    return parts.join(" · ");
  };
  return (
    <section data-testid="history-section" data-section-id={props.section.id}>
      <div
        class={`${styles.sessionElided}${props.open ? ` ${styles.sessionElidedExpanded}` : ""}`}
        data-anchor-key={sessionAnchor(props.section.id)}
      >
        <button
          type="button"
          class={styles.sessionToggle}
          onClick={(event) => props.onToggle(event)}
          aria-expanded={props.open}
        >
          <Show when={cause()}>{(c) => <ContextEndIcon cause={c()} />}</Show>{" "}
          <span class={styles.turnSummaryText}>{summary()}</span>
        </button>
        <AgentTimeLabel time={props.agentTime} />
        <ContextDurationLink section={props.section} />
      </div>
      <Show when={props.open} fallback={<AgentTimeline time={props.agentTime} longestMs={props.longestContextMs} />}>
        <div class={styles.indentSession}>
          <SkillStrip taskId={props.taskId} skills={props.section.skills ?? []} label="Previous context skills" />
          <ArchivedSessionBody
            section={props.section}
            renderGroups={props.renderGroups}
            expandedTurns={props.expandedTurns}
            onToggleTurn={props.onToggleTurn}
            turnAgentTime={props.turnAgentTime}
            longestTurnMs={props.longestTurnMs}
          />
          {props.renderRuns()}
        </div>
      </Show>
    </section>
  );
}

function ArchivedSessionBody(props: {
  section: HistorySection;
  expandedTurns: ReadonlySet<string>;
  onToggleTurn: (event: MouseEvent, key: string) => void;
  renderGroups: (groups: Accessor<MessageGroup[]>, position: (event: EventMessage) => string | null) => JSX.Element;
  turnAgentTime: (turn: number) => AgentTime | null;
  longestTurnMs: number;
}) {
  const timeline = useTaskTimeline();
  const body = createHistoryDisclosure(
    () =>
      `${timeline.manifest()?.bootstrap.resourceBase}:${props.section.id}:${props.section.body ? historyPositionKey(props.section.body.first) + ":" + historyPositionKey(props.section.body.last) : "empty"}`,
    (signal) => timeline.readSection(props.section, signal),
  );
  const positions = createMemo(() => new Map(body.events().map((event) => [event.message, historyPositionKey(event)])));
  const routingRevision = createMemo(() => timeline.manifest()?.metadata.routingRevision);
  const turns = createMemo(() => {
    routingRevision();
    return groupTurns(
      aggregateMessageGroups(
        groupMessages(
          body
            .events()
            .map((event) => event.message)
            .filter(
              (event) =>
                historyRoot(
                  event,
                  untrack(() => timeline.manifest()?.metadata.routing ?? []),
                ) && !isSessionBoundary(event),
            ),
        ),
      ),
    );
  });
  // Push attempts sit beside the turn they followed, never inside a collapsed one.
  const syncs = createMemo(() => {
    const entries = new SyncActivityTracker().derive(body.events().map((event) => event.message));
    const byTurn = assignNativeAnchors(
      buildTurnItems(turns(), new Set<string>(), `session:${props.section.id}`),
      entries,
    );
    const anchored = new Set([...byTurn.values()].flat());
    return { byTurn, unanchored: entries.filter((entry) => !anchored.has(entry)) };
  });
  return (
    <>
      <Show when={body.loading()}>
        <span class={transcriptStyles.historyLoading} role="status" aria-label="Loading session history">
          <LoadingIcon aria-hidden="true" />
        </span>
      </Show>
      <Show when={body.error()}>
        {(error) => (
          <Alert
            actions={<RetryButton label="Retry session history" onRetry={body.retry} />}
            error={errorMessage(error().cause, "load the session history")}
          />
        )}
      </Show>
      <For each={turns()}>
        {(turn, index) => {
          const key = () => turnKey(`session:${props.section.id}`, index(), turn);
          const expanded = () => props.expandedTurns.has(key());
          const fact = () => {
            const event = turn.groups
              .flatMap((group) => group.events)
              .find((message) => message.result === turn.result);
            const position = event ? positions().get(event) : null;
            return position
              ? timeline.manifest()?.metadata.turns?.find((item) => historyPositionKey(item) === position)
              : null;
          };
          return (
            <>
              <TurnRow
                turn={turn}
                turnKey={key()}
                expanded={expanded()}
                timing={fact()}
                turnAgentTime={props.turnAgentTime}
                longestTurnMs={props.longestTurnMs}
                onToggle={(event) => props.onToggleTurn(event, key())}
              />
              <Show when={expanded()}>
                <div class={transcriptStyles.indentTurn}>
                  {props.renderGroups(
                    () => turn.groups,
                    (event) => positions().get(event) ?? null,
                  )}
                </div>
              </Show>
              <For each={syncs().byTurn.get(key()) ?? []}>
                {(entry) => <SyncActivity entry={entry} onCancel={null} />}
              </For>
            </>
          );
        }}
      </For>
      <For each={syncs().unanchored}>{(entry) => <SyncActivity entry={entry} onCancel={null} />}</For>
    </>
  );
}

// archivedTurnRow is the collapsed turn row of an archived context whose first
// event is the latest at or before startedAt, or the first row when the start
// is unknown. It is null until the context body renders its rows.
export function archivedTurnRow(root: HTMLElement, sectionID: string, startedAt: number | null): HTMLElement | null {
  const prefix = turnAnchor(`session:${sectionID}:turn:`);
  const rows = [
    ...root.querySelectorAll<HTMLElement>(`[data-section-id="${CSS.escape(sectionID)}"] [data-anchor-key]`),
  ].filter((row) => row.dataset.anchorKey?.startsWith(prefix));
  if (startedAt === null) return rows[0] ?? null;
  const first = (row: HTMLElement) => Number((row.dataset.anchorKey ?? "").split(":").at(-1));
  return rows.findLast((row) => first(row) <= startedAt) ?? rows[0] ?? null;
}
