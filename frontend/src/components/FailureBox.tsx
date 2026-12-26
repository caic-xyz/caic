// Shows a failure recorded in a task's history, such as an agent, tool, or push error.
import styles from "./FailureBox.module.css";

export default function FailureBox(props: {
  message: string;
  // output renders the message as command output.
  output?: boolean;
  // label names the box for assistive technology.
  label?: string;
  "data-testid"?: string;
}) {
  return (
    <div
      class={styles.box}
      classList={{ [styles.output]: props.output === true }}
      role={props.label ? "region" : undefined}
      aria-label={props.label}
      data-testid={props["data-testid"]}
    >
      {props.message}
    </div>
  );
}
