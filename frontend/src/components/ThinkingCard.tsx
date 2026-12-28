// ThinkingCard renders a collapsible thinking block with its latest sentence excerpt.

import { createMemo, Show } from "solid-js";
import ThinkingIcon from "@material-symbols/svg-400/outlined/psychology.svg?solid";
import type { EventMessage } from "@sdk/types.gen";

import { messageIdentity } from "../grouping";
import { detailsOpenState } from "./detailsOpenState";
import NamedIcon from "./NamedIcon";
import styles from "./ThinkingCard.module.css";

const thinkingSentences = new Intl.Segmenter(navigator.language, { granularity: "sentence" });

// Returns the last sentence of the last line. Punctuation inside a code span, closed or still streaming, does not end a
// sentence: it is masked at the same length, so that segment offsets apply to the original line.
function latestSentence(text: string): string {
  const line = text.replaceAll("**", "").trim().split("\n").at(-1)?.trim() ?? "";
  const masked = line.replace(/`[^`]*(?:`|$)/g, (span) => span.replace(/[^\w\s`]/g, "_"));
  let latest = "";
  for (const { index, segment } of thinkingSentences.segment(masked)) {
    const sentence = line.slice(index, index + segment.length).trim();
    if (sentence) latest = sentence;
  }
  return latest;
}

// Renders a thinking group, collapsed by default like a ToolCallCard.
export default function ThinkingCard(props: { events: EventMessage[]; text: string }) {
  const excerpt = createMemo(() => latestSentence(props.text));
  // Joined thinking blocks often carry their own trailing blank lines.
  const body = () => props.text.trim().replace(/\n{3,}/g, "\n\n");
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
        <pre class={styles.thinkingText}>{body()}</pre>
      </details>
    </Show>
  );
}
