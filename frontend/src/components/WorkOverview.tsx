// WorkOverview answers what a task's time and money went to: its totals, its work clock, what worked longest, and the exact figures.

import { createMemo, Show, type JSX } from "solid-js";

import type { HistoryCostTimeline, HistorySection, HistoryTurnTimeline } from "@sdk/types.gen";
import { clockLanes, clockLines } from "../clockLanes";
import { compactionsOf } from "../contextEnd";
import { formatCostShort } from "../formatting";
import type { TaskUsageSummary } from "../taskStats";
import { longestWork, taskClock, type TaskWork, type TaskWorkLinks } from "../taskWork";
import { formatWork } from "../timing";
import type { TranscriptTarget } from "../transcriptLinks";
import LongestWork from "./LongestWork";
import { PerformanceSection } from "./PerformanceSection";
import type { ToolTime } from "./TurnTools";
import WorkClock from "./WorkClock";
import WorkTables from "./WorkTables";
import styles from "./WorkOverview.module.css";

const maxLongest = 6;

export default function WorkOverview(props: {
  work: TaskWork;
  sections: readonly HistorySection[];
  // timeline is that of the task's only turn, or null while it loads and for
  // a task with more turns.
  timeline: HistoryTurnTimeline | null;
  costs: HistoryCostTimeline;
  usage: TaskUsageSummary;
  tools: readonly ToolTime[];
  // costUpdating marks the costs, and usageUpdating the subagents' figures,
  // while they refresh.
  costUpdating: boolean;
  usageUpdating: boolean;
  // startDir is the directory that path tools' names are relative to.
  startDir: string;
  links: TaskWorkLinks;
  onReveal: (target: TranscriptTarget) => void;
  // alerts holds the failures to load any of the figures.
  alerts: JSX.Element;
}) {
  const clock = createMemo(() => taskClock(props.work));
  const compactions = createMemo(() => compactionsOf(props.sections));
  const longest = createMemo(() =>
    longestWork(props.work, props.costs, props.timeline, props.links, props.startDir, maxLongest),
  );
  const cost = () => {
    const { costKnown, costComplete, costUSD } = props.usage;
    return costKnown ? `${costComplete ? "" : "≥ "}${formatCostShort(costUSD)}` : "—";
  };
  return (
    <>
      <PerformanceSection label="Work" testId="performance-work">
        <p class={styles.totals} data-testid="work-totals">
          <span>
            Work <strong>{formatWork(clock()?.total ?? 0)}</strong>
          </span>{" "}
          <span class="updating-value" aria-busy={props.costUpdating ? "true" : undefined}>
            Cost <strong>{cost()}</strong>
          </span>
        </p>
        <div class={styles.alerts}>{props.alerts}</div>
        <Show when={clock()}>
          {(on) => (
            <WorkClock
              clock={on()}
              label={`Work over ${formatWork(on().total)}`}
              lanes={clockLanes(props.work, on(), props.timeline, compactions(), props.links, props.startDir)}
              lines={clockLines(
                props.work,
                on(),
                props.timeline,
                props.sections,
                props.costs,
                props.usage.costKnown ? props.usage.costUSD : 0,
              )}
              onReveal={props.onReveal}
            />
          )}
        </Show>
      </PerformanceSection>
      {/* One item is no ranking. */}
      <Show when={longest().length > 1}>
        <PerformanceSection title="Longest" testId="performance-longest">
          <LongestWork items={longest()} costUpdating={props.costUpdating} onReveal={props.onReveal} />
        </PerformanceSection>
      </Show>
      <Show when={props.work.turns.length > 0 || props.work.running !== null}>
        <WorkTables
          work={props.work}
          costs={props.costs}
          usage={props.usage}
          tools={props.tools}
          usageUpdating={props.usageUpdating}
          costUpdating={props.costUpdating}
          links={props.links}
        />
      </Show>
    </>
  );
}
