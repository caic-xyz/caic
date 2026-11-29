// Graphical CPU throttling indicator shared by the task's Performance links.

import ArrowDownwardIcon from "@material-symbols/svg-400/outlined/arrow_downward.svg?solid";

import styles from "./CPUThrottleBadge.module.css";

export const cpuThrottleDescription = "CPU throttled due to host memory pressure";

export default function CPUThrottleBadge() {
  return (
    <span class={styles.badge} aria-hidden="true" data-testid="cpu-throttle-badge">
      <ArrowDownwardIcon />
    </span>
  );
}
