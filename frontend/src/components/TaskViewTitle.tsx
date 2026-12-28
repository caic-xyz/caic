// Names a task view in its header, with the task's repository and branch when nothing beside the view shows them.

import { useTaskView } from "../taskView";
import styles from "./TaskViewTitle.module.css";

export default function TaskViewTitle(props: { name: string; repo: string; branch: string }) {
  const view = useTaskView();
  return (
    <>
      <span>{props.name}</span>
      <span class={styles.task} classList={{ [styles.docked]: view.mode() === "docked" }}>
        <span class={styles.repo}>{props.repo}</span>
        <span class={styles.branch}>{props.branch}</span>
      </span>
    </>
  );
}
