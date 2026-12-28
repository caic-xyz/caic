// Lists a task's running commands, background agents by kind, and watches above the prompt input, each behind its kind's icon.

import { createMemo, For, Show, type JSX } from "solid-js";

import { runKey } from "../agentRuns";
import { backgroundItemTitle, genericKindNames, type BackgroundItem } from "../backgroundActivity";
import { createLiveDuration } from "../liveDuration";
import { formatTimingDuration } from "../timing";
import BackgroundKindIcon from "./BackgroundKindIcon";
import styles from "./BackgroundStrip.module.css";
import Tooltip from "./Tooltip";

interface ChipActions {
  // agentHref is the URL of an agent item's view.
  agentHref: (item: BackgroundItem) => string;
  // openKey is the key of the run whose view is open beside the conversation.
  openKey: string | null;
  // onReveal shows the transcript element that started a command or a watch,
  // which have no view of their own.
  onReveal: (item: BackgroundItem) => void;
}

// BackgroundStrip renders nothing when no item runs. An agent's chip links to
// its view; any other chip reveals the item in the transcript.
export default function BackgroundStrip(props: { items: BackgroundItem[] } & ChipActions) {
  const byID = createMemo(() => new Map(props.items.map((item) => [`${item.kind}:${item.id}`, item])));
  const keys = createMemo(() => [...byID().keys()]);
  return (
    <Show when={keys().length > 0}>
      <section class={styles.strip} aria-label="Background work" data-testid="background-strip">
        <div class={styles.scroller}>
          <ul class={styles.list}>
            <For each={keys()}>
              {(key) => (
                <Show when={byID().get(key)}>
                  {(item) => (
                    <Chip item={item()} agentHref={props.agentHref} openKey={props.openKey} onReveal={props.onReveal} />
                  )}
                </Show>
              )}
            </For>
          </ul>
        </div>
      </section>
    </Show>
  );
}

function Chip(props: { item: BackgroundItem } & ChipActions) {
  // A harness can name an agent only by its kind; the chip then says it once.
  const label = () => (props.item.label === props.item.kindName ? "" : props.item.label);
  // The icon shows a generic kind; its name remains for assistive technology.
  const generic = () => props.item.kindName === genericKindNames[props.item.kind];
  const elapsed = createLiveDuration(
    () => props.item.startedAt,
    () => null,
    () => true,
  );
  const content = (): JSX.Element => (
    <>
      <BackgroundKindIcon kind={props.item.kind} class={styles.icon} />
      <span class={generic() ? styles.visuallyHidden : styles.kind}>{props.item.kindName}</span>
      <Show when={label()}>
        {" "}
        <span class={styles.label}>{label()}</span>
      </Show>
      <Show when={elapsed() !== null}>
        {" "}
        <span class={styles.duration}>{formatTimingDuration(elapsed() ?? 0)}</span>
      </Show>
    </>
  );
  return (
    <li>
      <Tooltip
        text={backgroundItemTitle(props.item.kindName, props.item.label)}
        trigger={(tip) => {
          // A focused chip can be clipped by the narrow scrolling row.
          const onFocus = (event: FocusEvent & { currentTarget: HTMLElement }) => {
            event.currentTarget.scrollIntoView({ block: "nearest", inline: "nearest" });
            tip.onFocus();
          };
          return (
            <Show
              when={props.item.kind === "agent"}
              fallback={
                <button
                  {...tip}
                  type="button"
                  class={styles.chip}
                  data-testid="background-chip"
                  data-kind={props.item.kind}
                  onClick={() => {
                    tip.onClick();
                    props.onReveal(props.item);
                  }}
                  onFocus={onFocus}
                >
                  {content()}
                </button>
              }
            >
              <a
                {...tip}
                link
                class={styles.chip}
                href={props.agentHref(props.item)}
                aria-current={
                  props.openKey === runKey(props.item.id, props.item.runID ?? undefined) ? "page" : undefined
                }
                data-testid="background-chip"
                data-kind={props.item.kind}
                onFocus={onFocus}
              >
                {content()}
              </a>
            </Show>
          );
        }}
      />
    </li>
  );
}
