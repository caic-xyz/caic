// ThinkingCard renders a collapsible thinking block with its latest sentence excerpt.

import { createMemo, Show } from "solid-js";
import ThinkingIcon from "@material-symbols/svg-400/outlined/psychology.svg?solid";
import type { EventMessage } from "@sdk/types.gen";

import { messageIdentity } from "../grouping";
import { detailsOpenState } from "./detailsOpenState";
import NamedIcon from "./NamedIcon";
import styles from "./ThinkingCard.module.css";

const thinkingSentences = new Intl.Segmenter(navigator.language, { granularity: "sentence" });

// Renders a thinking group, collapsed by default like a ToolCallCard.
export default function ThinkingCard(props: { events: EventMessage[]; text: string }) {
  const excerpt = createMemo(() => {
    const line = props.text.replaceAll("**", "").trim().split("\n").at(-1)?.trim() ?? "";
    let latest = "";
    for (const sentence of thinkingSentences.segment(line)) {
      if (sentence.segment.trim()) latest = sentence.segment.trim();
    }
    return latest;
  });
  const key = () => "thinking:" + (props.events[0] ? (messageIdentity(props.events[0]) ?? props.events[0].ts) : 0);
  const isOpen = () => detailsOpenState.get(key()) ?? false;
  return (
    <Show when={props.text}>
      <details
        class={styles.thinkingBlock}
        open={isOpen()}
        onToggle={(e) => detailsOpenState.set(key(), e.currentTarget.open)}
      >
        <summary>
          <NamedIcon icon={ThinkingIcon} label="Thinking" />
          <Show when={excerpt()}>
            <span class={styles.thinkingExcerpt}>{excerpt()}</span>
          </Show>
        </summary>
        <pre class={styles.thinkingText}>{props.text}</pre>
      </details>
    </Show>
  );
}
