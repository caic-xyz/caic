// StatsIcon links from a task header to its full usage and performance view.

import { Index, Show } from "solid-js";
import { A } from "@solidjs/router";

import type { EventStats } from "@sdk/types.gen";

import { formatBytes, formatPercent, formatTokens } from "../formatting";
import CPUThrottleBadge, { cpuThrottleDescription } from "./CPUThrottleBadge";
import type { TaskUsageSummary } from "./PerformanceDetail";
import styles from "./StatsIcon.module.css";

function formatUSD(usd: number): string {
  return `$${usd.toFixed(usd < 0.01 ? 4 : 2)}`;
}

function totalTokens(usage: TaskUsageSummary): number {
  return usage.inputTokens + usage.cacheWriteInputTokens + usage.cacheReadInputTokens + usage.outputTokens;
}

// A bar fills toward its metric's ceiling, and the same fraction decides its
// color, so height and color always agree. Fixed ceilings keep the glyph
// comparable between tasks and keep its shape stable as a task's history grows.
const netCeilingBytes = 1e9;
const diskCeilingBytes = 10e9;

function clampRatio(value: number): number {
  return Math.min(1, Math.max(0, value));
}

// A bar turns amber at half its ceiling and red at 85% of it.
function barClass(ratio: number): string {
  if (ratio >= 0.85) return styles.barDanger;
  if (ratio >= 0.5) return styles.barWarning;
  return styles.barSuccess;
}

// The glyph is decorative art, so its state travels to assistive technology as text.
function resourceAnnouncement(stat: EventStats | undefined): string {
  if (!stat) return "No resource samples yet.";
  const disk = stat.diskUsed >= 0 ? formatBytes(stat.diskUsed) : "unavailable";
  return `${formatPercent(stat.cpuPerc)} CPU, ${formatPercent(stat.memPerc)} memory, ${formatBytes(
    stat.netRx + stat.netTx,
  )} transferred, ${disk} disk used.`;
}

export default function StatsIcon(props: {
  href: string;
  stats: EventStats[];
  usage: TaskUsageSummary;
  cpuThrottled: boolean;
  // elideUsage moves the token and cost figures into the tooltip.
  elideUsage: boolean;
}) {
  const latest = () => props.stats.at(-1);
  const label = () => (props.cpuThrottled ? `Task performance: ${cpuThrottleDescription}` : "Task performance");
  const ratios = () => {
    const s = latest();
    return s
      ? [
          clampRatio(s.cpuPerc / 100),
          clampRatio(s.memPerc / 100),
          clampRatio((s.netRx + s.netTx) / netCeilingBytes),
          clampRatio(s.diskUsed / diskCeilingBytes),
        ]
      : [0, 0, 0, 0];
  };
  const tokens = () => totalTokens(props.usage);
  const cost = () =>
    props.usage.costUSD > 0 ? `${props.usage.costComplete ? "" : "≥ "}${formatUSD(props.usage.costUSD)}` : "";
  const title = () =>
    props.elideUsage && tokens() > 0 ? [label(), formatTokens(tokens()), cost()].filter(Boolean).join(" · ") : label();

  return (
    <A class={styles.iconLink} href={props.href} title={title()} aria-label={label()}>
      <svg width="16" height="16" viewBox="0 0 16 16" aria-hidden="true" data-generated-svg="">
        <Index each={ratios()}>
          {(ratio, index) => {
            const height = () => Math.round(ratio() * 8);
            return (
              <rect
                x={index % 2 === 0 ? 0 : 10}
                y={(index < 2 ? 8 : 17) - height()}
                width="6"
                height={height()}
                rx="1"
                class={latest() ? barClass(ratio()) : styles.barIdle}
              />
            );
          }}
        </Index>
      </svg>
      <Show when={props.cpuThrottled}>
        <CPUThrottleBadge />
      </Show>
      <span class={styles.visuallyHidden}>{resourceAnnouncement(latest())}</span>
      <Show when={tokens() > 0}>
        <span
          class={styles.iconSummary}
          classList={{ [styles.elided]: props.elideUsage }}
          data-testid="task-stats-summary"
        >
          {formatTokens(tokens())}
          <Show when={cost()}>
            <span class={styles.iconSummarySeparator}> · </span>
            {cost()}
          </Show>
        </span>
      </Show>
    </A>
  );
}
