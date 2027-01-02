// WorkTables lists the exact figures behind a task's work clock: its turns, its subagents' runs, its tokens, and its tools.

import { createMemo, For, Show } from "solid-js";
import CompressIcon from "@material-symbols/svg-400/outlined/compress.svg?solid";

import type { HistoryAgentUsage, HistoryCostTimeline } from "@sdk/types.gen";
import type { AgentRun } from "../agentRuns";
import { countLabel, formatPercent, formatTokens, formatUSD, modelName } from "../formatting";
import { historyPositionKey } from "../historyPosition";
import {
  costText,
  delegatedUSD,
  runCost,
  runName,
  runWork,
  turnCosts,
  type TaskWork,
  type TaskWorkLinks,
} from "../taskWork";
import type { TaskUsageSummary } from "../taskStats";
import { formatWork } from "../timing";
import { boundTooltipText } from "../tooltipText";
import { turnTimeMs } from "../turnTime";
import Keyed from "./Keyed";
import NamedIcon from "./NamedIcon";
import { NativeActivityStatus } from "./NativeSubagents";
import { PerformanceSection } from "./PerformanceSection";
import Table from "./Table";
import { ToolTable, type ToolTime } from "./TurnTools";
import styles from "./WorkTables.module.css";

interface Tokens {
  inputTokens: number;
  cacheCreationInputTokens: number;
  cacheReadInputTokens: number;
  outputTokens: number;
}

function totalTokens(usage: Tokens): number {
  return usage.inputTokens + usage.cacheCreationInputTokens + usage.cacheReadInputTokens + usage.outputTokens;
}

// A run can have compactions and no usage.
function tokenText(usage: HistoryAgentUsage | undefined): string {
  const total = usage ? totalTokens(usage) : 0;
  if (!usage || total === 0) return "—";
  return `${usage.tokensPartial ? "≥ " : ""}${formatTokens(total)}`;
}

function tokenTitle(usage: HistoryAgentUsage | undefined): string | undefined {
  if (!usage || totalTokens(usage) === 0) return undefined;
  return [
    countLabel(usage.calls, "API call"),
    `${formatTokens(usage.inputTokens)} new input`,
    `${formatTokens(usage.cacheCreationInputTokens)} cache write`,
    `${formatTokens(usage.cacheReadInputTokens)} cache read`,
    `${usage.tokensPartial ? "at least " : ""}${formatTokens(usage.outputTokens)} output`,
  ].join(" · ");
}

export function RunsTable(props: {
  work: TaskWork;
  // updating marks the usage while it refreshes.
  updating: boolean;
  href: (run: AgentRun) => string;
}) {
  const runs = createMemo(() =>
    props.work.runs.toSorted(
      (a, b) => (a.activity.startedAt?.getTime() ?? Infinity) - (b.activity.startedAt?.getTime() ?? Infinity),
    ),
  );
  const usageOf = (run: AgentRun) => props.work.usage.get(run.key);
  // A harness that reports no subagent compactions looks like one whose
  // subagents had none, so counts show only once a run has one.
  const showCompactions = () => runs().some((run) => (usageOf(run)?.compactedAt ?? []).length > 0);
  const busy = () => (props.updating ? "true" : undefined);
  return (
    <Table label="Subagent runs" short class={styles.table}>
      <thead>
        <tr>
          <th scope="col" data-align="text">
            Subagent
          </th>
          <th scope="col">Work</th>
          <th scope="col">Tokens</th>
          <th scope="col">Cost</th>
          <Show when={showCompactions()}>
            <th scope="col">
              <NamedIcon icon={CompressIcon} label="Compactions" class={styles.headerIcon} />
            </th>
          </Show>
        </tr>
      </thead>
      <tbody>
        <Keyed each={runs()} by={(run) => run.key}>
          {(run) => {
            const time = () => runWork(run(), props.work);
            return (
              <tr data-testid="work-run">
                <td class={styles.name} data-align="text">
                  <span class={styles.nameContent}>
                    <a
                      link
                      class={styles.link}
                      href={props.href(run())}
                      tabIndex={-1}
                      title={boundTooltipText(runName(run()))}
                    >
                      {runName(run())}
                    </a>
                    <NativeActivityStatus activity={run().activity} settled={props.work.settled} />
                  </span>
                </td>
                <td>{time() === null ? "—" : formatWork(time() ?? 0)}</td>
                <td class="updating-value" aria-busy={busy()} title={tokenTitle(usageOf(run()))}>
                  {tokenText(usageOf(run()))}
                </td>
                <td class="updating-value" aria-busy={busy()}>
                  {costText(runCost(usageOf(run())))}
                </td>
                <Show when={showCompactions()}>
                  <td class="updating-value" aria-busy={busy()}>
                    {usageOf(run()) ? (usageOf(run())?.compactedAt ?? []).length : "—"}
                  </td>
                </Show>
              </tr>
            );
          }}
        </Keyed>
      </tbody>
    </Table>
  );
}

// TurnName links a turn by its number and its prompt.
function TurnName(props: { turn: { number: number; prompt?: string }; href: string }) {
  return (
    <td class={styles.name} data-align="text">
      <span class={styles.nameContent}>
        <a
          link
          class={styles.link}
          href={props.href}
          tabIndex={-1}
          aria-label={`Turn ${props.turn.number} ${props.turn.prompt ?? ""}`.trim()}
          title={boundTooltipText(props.turn.prompt ?? "")}
        >
          {props.turn.number}
          <Show when={props.turn.prompt}>
            {" "}
            <span class={styles.prompt}>{props.turn.prompt}</span>
          </Show>
        </a>
      </span>
    </td>
  );
}

function TurnsTable(props: {
  work: TaskWork;
  costs: HistoryCostTimeline;
  updating: boolean;
  href: (turn: number) => string;
}) {
  const own = createMemo(() => turnCosts(props.work, props.costs));
  const split = () => props.work.runs.length > 0;
  const busy = () => (props.updating ? "true" : undefined);
  return (
    <Table label="Turns" short class={`${styles.table} ${styles.turns}`}>
      <thead>
        <tr>
          <th scope="col" data-align="text">
            Turn
          </th>
          <th scope="col">Work</th>
          <th scope="col">Cost</th>
          <Show when={split()}>
            <th scope="col">Subagents</th>
          </Show>
          <th scope="col">Context</th>
          <th scope="col">New input</th>
          <th scope="col">Cache write</th>
          <th scope="col">Cache read</th>
          <th scope="col">Output</th>
          <th scope="col" data-align="text">
            Model
          </th>
        </tr>
      </thead>
      <tbody>
        <Keyed each={props.work.turns} by={(turn) => String(turn.number)}>
          {(turn) => {
            const cost = () => own().get(historyPositionKey(turn())) ?? null;
            const context = () => turn().contextTokens ?? 0;
            const delegated = () => {
              const usd = delegatedUSD(turn(), cost());
              return usd > 0 ? formatUSD(usd) : "—";
            };
            return (
              <tr data-testid="work-turn">
                <TurnName turn={turn()} href={props.href(turn().number)} />
                <td>{formatWork(turnTimeMs(turn()))}</td>
                <td class="updating-value" aria-busy={busy()}>
                  {costText(cost())}
                </td>
                <Show when={split()}>
                  <td class="updating-value" aria-busy={busy()}>
                    {delegated()}
                  </td>
                </Show>
                <td>{context() > 0 ? formatTokens(context()) : "—"}</td>
                <td>{formatTokens(turn().usage.inputTokens)}</td>
                <td>{formatTokens(turn().usage.cacheCreationInputTokens)}</td>
                <td>{formatTokens(turn().usage.cacheReadInputTokens)}</td>
                <td>{formatTokens(turn().usage.outputTokens)}</td>
                <td data-align="text">{modelName(turn().model).short || "—"}</td>
              </tr>
            );
          }}
        </Keyed>
        <Show when={!props.work.settled && props.work.running}>
          {(running) => (
            <tr data-testid="work-turn">
              <TurnName turn={running()} href={props.href(running().number)} />
              <td colspan={split() ? 9 : 8} data-align="text">
                {running().askingSince ? "Asking" : "Running"}
              </td>
            </tr>
          )}
        </Show>
      </tbody>
    </Table>
  );
}

function TokensTable(props: { work: TaskWork; usage: TaskUsageSummary; updating: boolean }) {
  const agents = createMemo(() => [...props.work.usage.values()]);
  const sum = (key: keyof Tokens | "reasoningOutputTokens") => agents().reduce((total, usage) => total + usage[key], 0);
  const atLeast = () => (agents().some((usage) => usage.tokensPartial) ? "≥ " : "");
  const thinking = () => props.work.turns.reduce((total, turn) => total + (turn.usage.reasoningOutputTokens ?? 0), 0);
  const hit = (read: number, input: number, write: number) =>
    read > 0 ? formatPercent((read / (read + input + write)) * 100) : "—";
  const count = (tokens: number) => (tokens > 0 ? formatTokens(tokens) : "—");
  const rows = (): [string, string, string][] => [
    ["New input", count(props.usage.inputTokens), count(sum("inputTokens"))],
    ["Cache write", count(props.usage.cacheWriteInputTokens), count(sum("cacheCreationInputTokens"))],
    ["Cache read", count(props.usage.cacheReadInputTokens), count(sum("cacheReadInputTokens"))],
    [
      "Cache hit",
      hit(props.usage.cacheReadInputTokens, props.usage.inputTokens, props.usage.cacheWriteInputTokens),
      hit(sum("cacheReadInputTokens"), sum("inputTokens"), sum("cacheCreationInputTokens")),
    ],
    ["Output", count(props.usage.outputTokens), `${atLeast()}${count(sum("outputTokens"))}`],
    ["Thinking", count(thinking()), count(sum("reasoningOutputTokens"))],
  ];
  return (
    <Table label="Tokens" fit>
      <thead>
        <tr>
          <td />
          <th scope="col">Turns</th>
          <Show when={agents().length > 0}>
            <th scope="col">Subagents</th>
          </Show>
        </tr>
      </thead>
      <tbody>
        <For each={rows()}>
          {([label, turns, subagents]) => (
            <tr>
              <th scope="row">{label}</th>
              <td>{turns}</td>
              <Show when={agents().length > 0}>
                <td class="updating-value" aria-busy={props.updating ? "true" : undefined}>
                  {subagents}
                </td>
              </Show>
            </tr>
          )}
        </For>
      </tbody>
    </Table>
  );
}

export default function WorkTables(props: {
  work: TaskWork;
  costs: HistoryCostTimeline;
  usage: TaskUsageSummary;
  tools: readonly ToolTime[];
  // usageUpdating marks the subagents' figures, and costUpdating the turns'
  // costs, while they refresh.
  usageUpdating: boolean;
  costUpdating: boolean;
  links: TaskWorkLinks;
}) {
  const turns = () => props.work.turns.length + (props.work.running && !props.work.settled ? 1 : 0);
  const tokens = () =>
    props.usage.inputTokens +
    props.usage.cacheWriteInputTokens +
    props.usage.cacheReadInputTokens +
    props.usage.outputTokens;
  return (
    <>
      <PerformanceSection title={`Turns (${turns()})`} testId="performance-turns">
        <TurnsTable work={props.work} costs={props.costs} updating={props.costUpdating} href={props.links.turn} />
      </PerformanceSection>
      <Show when={props.work.runs.length > 0}>
        <PerformanceSection title={`Subagent runs (${props.work.runs.length})`} testId="performance-runs">
          <RunsTable work={props.work} updating={props.usageUpdating} href={props.links.run} />
        </PerformanceSection>
      </Show>
      <div class={styles.totals}>
        <Show when={tokens() > 0}>
          <PerformanceSection title="Tokens" testId="performance-tokens">
            <TokensTable work={props.work} usage={props.usage} updating={props.usageUpdating} />
          </PerformanceSection>
        </Show>
        <Show when={props.tools.length > 0}>
          <PerformanceSection title="Tools" testId="performance-tools">
            <ToolTable tools={props.tools} format={formatWork} dense={false} />
          </PerformanceSection>
        </Show>
      </div>
    </>
  );
}
