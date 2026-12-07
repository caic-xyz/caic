// Compact CPU and memory levels link to task performance with container-relative readings, colored by host contribution.

import { Show } from "solid-js";
import { A } from "@solidjs/router";

import CPUIcon from "@material-symbols/svg-400/outlined/memory.svg?solid";
import MemoryIcon from "@material-symbols/svg-400/outlined/memory_alt.svg?solid";
import type { EventStats } from "@sdk/types.gen";

import { formatBytes, formatPercent } from "../formatting";
import { isSampleFresh, taskLevel, type HostPressure, type ResourceLevel } from "../resourceLevel";
import CPUThrottleBadge, { cpuThrottleDescription } from "./CPUThrottleBadge";
import styles from "./TaskResourceIndicator.module.css";
import Tooltip from "./Tooltip";

const levelClass: Record<ResourceLevel, string> = {
  high: styles.high,
  normal: styles.normal,
  unavailable: styles.unavailable,
  warning: styles.warning,
};

export default function TaskResourceIndicator(props: {
  href: string;
  sample: EventStats | null;
  cpuThrottled: boolean;
  now: number;
  hostPressure: HostPressure;
}) {
  const fresh = () => (props.sample && isSampleFresh(props.sample, props.now) ? props.sample : null);
  const cpu = () => {
    const s = props.sample;
    return s && !s.cpuError && s.cpuCeiling && s.cpuCeiling > 0 ? s.cpuPerc / s.cpuCeiling : null;
  };
  const memory = () => {
    const s = props.sample;
    return s && s.memLimit > 0 ? (s.memUsed / s.memLimit) * 100 : null;
  };
  // Stale samples are excluded from the busiest task, so they take no host share.
  const cpuShare = () => (fresh() ? props.hostPressure.cpu : null);
  const memoryShare = () => (fresh() ? props.hostPressure.memory : null);
  const cpuLevel = () => {
    const s = fresh();
    return s ? taskLevel(cpu(), s.cpuPerc, cpuShare()) : "unavailable";
  };
  const memoryLevel = () => {
    const s = fresh();
    return s ? taskLevel(memory(), s.memUsed, memoryShare()) : "unavailable";
  };
  const description = () => {
    const s = props.sample;
    if (!s) return props.cpuThrottled ? `Resources: pending\n${cpuThrottleDescription}` : "Resources: pending";
    const c = cpu();
    const m = memory();
    return [
      `CPU: ${formatPercent(s.cpuPerc)} · ${(s.cpuPerc / 100).toFixed(2)} / ${s.cpuCeiling ?? "—"} CPUs (${c === null ? "—" : formatPercent(c)})`,
      `RAM: ${formatBytes(s.memUsed)} / ${s.memLimit > 0 ? formatBytes(s.memLimit) : "—"} (${m === null ? "—" : formatPercent(m)})`,
      ...(props.cpuThrottled ? [cpuThrottleDescription] : []),
      ...(s.cpuError ? ["CPU metadata: unavailable"] : []),
      ...(fresh() ? [] : ["Sample: stale"]),
    ].join("\n");
  };
  return (
    <Tooltip
      text={description()}
      trigger={(tip) => (
        <A
          {...tip}
          class={styles.levels}
          href={props.href}
          aria-label={`Task performance: ${description()}`}
          data-testid="task-resource-levels"
          onClick={(event) => {
            tip.onClick();
            event.stopPropagation();
          }}
        >
          <span class={levelClass[cpuLevel()]} data-testid="task-cpu-level">
            <CPUIcon aria-hidden="true" />
            <Show when={props.cpuThrottled}>
              <CPUThrottleBadge />
            </Show>
          </span>
          <span class={levelClass[memoryLevel()]} data-testid="task-memory-level">
            <MemoryIcon aria-hidden="true" />
          </span>
        </A>
      )}
    />
  );
}
