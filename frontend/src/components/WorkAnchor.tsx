// WorkAnchor leads to what worked: a link to its own view, or a button that shows its item in the conversation.

import { Show, splitProps, type JSX } from "solid-js";

import type { WorkLink } from "../taskWork";
import type { TranscriptTarget } from "../transcriptLinks";

type Shared = Pick<
  JSX.HTMLAttributes<HTMLElement>,
  "aria-label" | "children" | "class" | "classList" | "style" | "tabIndex" | "title"
> & { "data-testid"?: string };

export default function WorkAnchor(
  props: Shared & {
    to: WorkLink;
    onReveal: (target: TranscriptTarget) => void;
  },
) {
  const [own, shared] = splitProps(props, ["to", "onReveal"]);
  const href = () => ("href" in own.to ? own.to.href : null);
  const reveal = () => {
    if ("target" in own.to) own.onReveal(own.to.target);
  };
  // Show without a key keeps the element, and its focus, while values change.
  return (
    <Show when={href()} fallback={<button type="button" {...shared} onClick={reveal} />}>
      {(to) => <a link {...shared} href={to()} />}
    </Show>
  );
}
