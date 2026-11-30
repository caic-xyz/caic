// UsagePage shows cross-task analytics in Monitoring with URL-backed range and subject filters.

import { loadCode } from "../codeLoad";
import { createMemo, createSignal, For, lazy, onMount, Show, Suspense } from "solid-js";
import { useSearchParams } from "@solidjs/router";
import CachedIcon from "@material-symbols/svg-400/outlined/cached.svg?solid";
import CompressIcon from "@material-symbols/svg-400/outlined/compress.svg?solid";
import RefreshIcon from "@material-symbols/svg-400/outlined/refresh.svg?solid";

import type { UsageDashboardCost, UsageDashboardResp } from "@sdk/types.gen";

import { api } from "../api";
import ActionButton from "../components/ActionButton";
import SectionControls from "../components/SectionControls";
import Table from "../components/Table";
import { formatCostShort, formatTokens } from "../formatting";
import { harnessLabel } from "../harnessLabels";
import { formatTotalDuration } from "../timing";
import {
  formatUsageCost,
  summarizeUsageDays,
  usageCacheHitRate,
  usageCostReadout,
  usageDailySeries,
  usageDaysForRange,
  usageRangeFrom,
  type UsageDailyPoint,
  type UsageDrilldown,
} from "../usageDashboard";
import styles from "./UsagePage.module.css";

const UsageCharts = lazy(() => loadCode(import("../components/UsageCharts")));

export default function UsagePage() {
  const [dashboard, setDashboard] = createSignal<UsageDashboardResp | null>(null);
  const [search, setSearch] = useSearchParams();
  const range = () => usageRangeFrom(typeof search.range === "string" ? search.range : "30");
  const drilldown = createMemo<UsageDrilldown | null>(() => {
    const harness = typeof search.harness === "string" ? search.harness : undefined;
    const model = typeof search.model === "string" ? search.model : undefined;
    return harness || model ? { harness, model } : null;
  });
  const [error, setError] = createSignal("");
  const [loading, setLoading] = createSignal(false);

  const refresh = async () => {
    setLoading(true);
    setError("");
    try {
      setDashboard(await api.getUsageDashboard());
    } catch (e: unknown) {
      setError(e instanceof Error ? e.message : "Usage data could not be loaded. Try refreshing.");
    } finally {
      setLoading(false);
    }
  };

  onMount(() => {
    void refresh();
  });

  const days = createMemo(() => usageDaysForRange(dashboard()?.days ?? [], range()));
  const summary = createMemo(() => summarizeUsageDays(days(), drilldown()));
  const points = createMemo(() => usageDailySeries(dashboard()?.days ?? [], range(), drilldown()));
  const cacheHitRate = () => usageCacheHitRate(summary().tokens);
  const skillTaskDays = () => summary().skills.reduce((total, skill) => total + skill.count, 0);

  // Router-owned filters restore on reload and browser history navigation.
  const applyDrilldown = (next: UsageDrilldown | null) => {
    setSearch({ harness: next?.harness, model: next?.model }, { replace: false, scroll: false });
  };
  const selectModel = (name: string) => applyDrilldown({ ...(drilldown() ?? {}), model: name });
  const selectHarness = (name: string) => applyDrilldown({ ...(drilldown() ?? {}), harness: name });
  const drillLabel = () => {
    const active = drilldown();
    if (!active) return "";
    const parts = [];
    if (active.model) parts.push(`model ${active.model}`);
    if (active.harness) parts.push(`harness ${harnessLabel(active.harness)}`);
    return parts.join(" in ");
  };

  return (
    <section aria-label="Usage">
      <SectionControls>
        <div class={styles.controls}>
          <select
            aria-label="Usage date range"
            value={range()}
            onChange={(event) => setSearch({ range: event.currentTarget.value }, { replace: false, scroll: false })}
          >
            <option value="7">Last 7 days</option>
            <option value="30">Last 30 days</option>
            <option value="90">Last 90 days</option>
            <option value="all">All retained days</option>
          </select>
          <ActionButton label="Refresh usage" loading={loading()} onClick={() => void refresh()}>
            <RefreshIcon width={20} height={20} />
          </ActionButton>
        </div>
      </SectionControls>
      <Show when={error()}>
        <p class={styles.error} role="alert">
          {error()}
        </p>
      </Show>

      <Show
        when={dashboard()}
        fallback={<p class={styles.empty}>{loading() ? "Loading usage…" : "Usage data is unavailable."}</p>}
      >
        <Show when={days().length > 0} fallback={<p class={styles.empty}>No usage was recorded in this range.</p>}>
          <Show when={drilldown()}>
            <p class={styles.drilldown} role="status">
              Showing usage for <strong>{drillLabel()}</strong>
              {" · "}
              <button type="button" class={styles.clearLink} onClick={() => applyDrilldown(null)}>
                Show all usage
              </button>
            </p>
          </Show>
          <section class={styles.metrics} aria-label="Usage summary">
            <div class="surface-card">
              <span>Cache hit rate</span>
              <strong>{(cacheHitRate() * 100).toFixed(1)}%</strong>
            </div>
            <div class="surface-card">
              <span>Compactions</span>
              <strong>{summary().compactions}</strong>
            </div>
            <div class="surface-card">
              <span>API time</span>
              <strong>{formatTotalDuration(summary().apiMs)}</strong>
            </div>
            <div class="surface-card">
              <span>Turn wall time</span>
              <strong>{formatTotalDuration(summary().wallMs)}</strong>
            </div>
            <div class="surface-card">
              <span>Errored turns</span>
              <strong>{summary().erroredTurns}</strong>
            </div>
          </section>

          <Suspense fallback={<p class={styles.empty}>Loading charts…</p>}>
            <UsageCharts
              points={points()}
              subject={drillLabel()}
              totals={{
                tokens: summary().totalTokens,
                costUSD: summary().costUSD,
                cost: summary().cost,
                turns: summary().turns,
                subagentSpawns: summary().subagentSpawns,
              }}
            />
          </Suspense>

          <div class={styles.lowerGrid}>
            <section class={`surface-card ${styles.panel}`}>
              <h2>Models</h2>
              <Leaderboard entries={summary().models} showCost kind="model" onSelect={selectModel} />
            </section>
            <section class={`surface-card ${styles.panel}`}>
              <h2>Harnesses</h2>
              <Leaderboard entries={summary().harnesses} showCost showCache kind="harness" onSelect={selectHarness} />
            </section>
            <section class={`surface-card ${styles.panel}`}>
              <h2>Tools</h2>
              <ToolTable entries={summary().tools} />
            </section>
            <section class={`surface-card ${styles.panel}`}>
              <h2>Repositories</h2>
              <CountList entries={summary().repos} empty="No repository activity." />
            </section>
            <section class={`surface-card ${styles.panel}`}>
              <header class={styles.panelHeader}>
                <h2>Skills</h2>
                <strong
                  aria-label={`${skillTaskDays()} skill task-days`}
                  title="Task-days that read a skill over the selected range"
                >
                  {skillTaskDays()}
                </strong>
              </header>
              <CountList entries={summary().skills} empty="No skill use." />
            </section>
            <section class={`surface-card ${styles.panel}`}>
              <h2>Daily totals</h2>
              <DailyTotals points={points()} />
            </section>
          </div>
        </Show>
      </Show>
    </section>
  );
}

function Leaderboard(props: {
  entries: ReturnType<typeof summarizeUsageDays>["models"];
  showCost: boolean;
  showCache?: boolean;
  kind?: "model" | "harness";
  onSelect?: (name: string) => void;
}) {
  const entryLabel = (name: string) => (props.kind === "harness" ? harnessLabel(name) : name);
  return (
    <Show when={props.entries.length > 0} fallback={<p class={styles.noRows}>No usage in this range.</p>}>
      <Table class={styles.tableWrap} label="Usage leaderboard">
        <thead>
          <tr>
            <th scope="col">Name</th>
            <th scope="col">Tokens</th>
            <th scope="col">Turns</th>
            <th scope="col" aria-label="Compactions" title="Compactions">
              <CompressIcon class={styles.headerIcon} aria-hidden="true" />
            </th>
            <Show when={props.showCost}>
              <th scope="col">Cost</th>
            </Show>
            <Show when={props.showCache}>
              <th scope="col" aria-label="Cache hit" title="Cache hit">
                <CachedIcon class={styles.headerIcon} aria-hidden="true" />
              </th>
            </Show>
          </tr>
        </thead>
        <tbody>
          <For each={props.entries}>
            {(entry) => (
              <tr>
                <th scope="row">
                  <Show when={props.kind && props.onSelect} fallback={entryLabel(entry.name)}>
                    <button
                      type="button"
                      class={styles.rowButton}
                      title={`Show only ${props.kind} ${entryLabel(entry.name)}`}
                      onClick={() => props.onSelect?.(entry.name)}
                    >
                      {entryLabel(entry.name)}
                    </button>
                  </Show>
                </th>
                <td>{formatTokens(entry.tokens)}</td>
                <td>{entry.turns}</td>
                <td>{entry.compactions}</td>
                <Show when={props.showCost}>
                  <CostCell usd={entry.costUSD} cost={entry.cost} />
                </Show>
                <Show when={props.showCache}>
                  <td>{entry.cacheHitRate === undefined ? "—" : `${(entry.cacheHitRate * 100).toFixed(1)}%`}</td>
                </Show>
              </tr>
            )}
          </For>
        </tbody>
      </Table>
    </Show>
  );
}

// CostCell keeps the column to a three-digit amount; the exact amount and its
// provenance move to the tooltip and the accessible text, and an incomplete
// amount is muted.
function CostCell(props: { usd: number; cost: UsageDashboardCost }) {
  const readout = () => usageCostReadout(props.usd, props.cost);
  const exact = () => formatUsageCost(props.usd, props.cost);
  return (
    <td class={readout().incomplete ? styles.incomplete : undefined} title={exact()}>
      <span aria-hidden="true">{readout().amount === null ? "—" : formatCostShort(props.usd)}</span>
      <span class={styles.visuallyHidden}>{exact()}</span>
    </td>
  );
}

function DailyTotals(props: { points: readonly UsageDailyPoint[] }) {
  return (
    <Table class={styles.tableWrap} label="Daily usage totals">
      <thead>
        <tr>
          <th scope="col">Day</th>
          <th scope="col">Tokens</th>
          <th scope="col">Cost</th>
        </tr>
      </thead>
      <tbody>
        <For each={[...props.points].reverse()}>
          {(point) => (
            <tr>
              <th scope="row">{point.inProgress ? `${point.day} (in progress)` : point.day}</th>
              <td>{formatTokens(point.tokens)}</td>
              <CostCell usd={point.costUSD} cost={point.cost} />
            </tr>
          )}
        </For>
      </tbody>
    </Table>
  );
}

function ToolTable(props: { entries: ReturnType<typeof summarizeUsageDays>["tools"] }) {
  const longest = () => Math.max(1, ...props.entries.map((entry) => entry.durationMs));
  return (
    <Show when={props.entries.length > 0} fallback={<p class={styles.noRows}>No tool calls in this range.</p>}>
      <Table class={styles.tableWrap} label="Tool durations">
        <thead>
          <tr>
            <th scope="col">Tool</th>
            <th scope="col">Calls</th>
            <th scope="col">Timed</th>
            <th scope="col">Total</th>
            <th scope="col">Median</th>
          </tr>
        </thead>
        <tbody>
          <For each={props.entries}>
            {(entry) => (
              <tr>
                <th scope="row" class={styles.toolName} title={entry.name}>
                  {entry.name}
                  <Show when={entry.timedCalls > 0}>
                    <span class={styles.toolBar} style={{ "--share": entry.durationMs / longest() }} />
                  </Show>
                </th>
                <td>{entry.calls}</td>
                <td>{entry.timedCalls}</td>
                <td>{entry.timedCalls ? formatTotalDuration(entry.durationMs) : "—"}</td>
                <td>{entry.medianMs === null ? "—" : formatTotalDuration(entry.medianMs)}</td>
              </tr>
            )}
          </For>
        </tbody>
      </Table>
    </Show>
  );
}

function CountList(props: { entries: { name: string; count: number }[]; empty: string }) {
  return (
    <Show when={props.entries.length > 0} fallback={<p class={styles.noRows}>{props.empty}</p>}>
      <ol class={styles.countList}>
        <For each={props.entries}>
          {(entry) => (
            <li>
              <span>{entry.name}</span>
              <strong>{entry.count}</strong>
            </li>
          )}
        </For>
      </ol>
    </Show>
  );
}
