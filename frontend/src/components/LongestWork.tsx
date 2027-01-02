// LongestWork ranks what worked longest, with its time and its cost as bars, each measure on one scale.

import { For, Show } from "solid-js";

import { axisTicks, decimalStep, roundScale, type Scale } from "../chartScale";
import { formatUSD } from "../formatting";
import { costText, type WorkItem, type WorkKind } from "../taskWork";
import { durationTickStep, formatWork, formatWorkTick } from "../timing";
import { boundTooltipText } from "../tooltipText";
import type { TranscriptTarget } from "../transcriptLinks";
import Keyed from "./Keyed";
import WorkAnchor from "./WorkAnchor";
import styles from "./LongestWork.module.css";

const maxParts = 3;

function costTitle(item: WorkItem): string {
  const own = costText(item.cost);
  return item.delegatedUSD > 0 ? `${own} + ${formatUSD(item.delegatedUSD)} by subagents` : own;
}

// Bar draws a value on the scale of its column; its text is for assistive
// technology. A partial value is a lower bound.
function Bar(props: { kind: WorkKind; value: number; partial: boolean; scale: Scale; text: string; title: string }) {
  return (
    <div class={styles.track} style={{ "--step": props.scale.step / props.scale.top }}>
      <Show when={props.value > 0}>
        <span
          class={styles.bar}
          classList={{ [styles.partial]: props.partial }}
          style={{ "--length": props.value / props.scale.top }}
          data-kind={props.kind}
          title={props.title}
        />
      </Show>
      <span class={styles.text}>{props.text}</span>
    </div>
  );
}

function Axis(props: { scale: Scale; format: (value: number) => string }) {
  return (
    <div class={styles.axis}>
      <For each={axisTicks(props.scale.top, props.scale.step)}>
        {(value) => (
          <span class={styles.tick} style={{ "--at": value / props.scale.top }}>
            {props.format(value)}
          </span>
        )}
      </For>
    </div>
  );
}

export default function LongestWork(props: {
  items: readonly WorkItem[];
  // costUpdating marks the costs while they refresh.
  costUpdating: boolean;
  onReveal: (target: TranscriptTarget) => void;
}) {
  const work = () => {
    const max = Math.max(...props.items.map((item) => item.workMs));
    return roundScale(max, durationTickStep(max, maxParts));
  };
  const cost = () => {
    const max = Math.max(0, ...props.items.map((item) => item.cost?.usd ?? 0));
    return max > 0 ? roundScale(max, decimalStep(max, maxParts)) : null;
  };

  return (
    <table class={styles.table} data-testid="longest-work">
      <thead>
        <tr>
          <th scope="col">
            <span class={styles.text}>Name</span>
          </th>
          <th scope="col">Work</th>
          <Show when={cost()}>
            <th scope="col">Cost</th>
          </Show>
        </tr>
      </thead>
      <tbody>
        <Keyed each={props.items} by={(item) => item.key}>
          {(item) => (
            <tr>
              <th scope="row" class={styles.name}>
                <WorkAnchor
                  to={item().link}
                  onReveal={props.onReveal}
                  class={styles.link}
                  title={boundTooltipText(item().title)}
                >
                  {item().name}
                </WorkAnchor>
              </th>
              <td>
                <Bar
                  kind={item().kind}
                  value={item().workMs}
                  partial={false}
                  scale={work()}
                  text={formatWork(item().workMs)}
                  title={formatWork(item().workMs)}
                />
              </td>
              <Show when={cost()}>
                {(scale) => (
                  <td class="updating-value" aria-busy={props.costUpdating ? "true" : undefined}>
                    <Bar
                      kind={item().kind}
                      value={item().cost?.usd ?? 0}
                      partial={item().cost?.partial ?? false}
                      scale={scale()}
                      text={costText(item().cost)}
                      title={costTitle(item())}
                    />
                  </td>
                )}
              </Show>
            </tr>
          )}
        </Keyed>
      </tbody>
      <tfoot aria-hidden="true">
        <tr>
          <td />
          <td>
            <Axis scale={work()} format={(value) => formatWorkTick(value, work().step)} />
          </td>
          <Show when={cost()}>
            {(scale) => (
              <td>
                <Axis scale={scale()} format={(value) => (value === 0 ? "$0" : formatUSD(value))} />
              </td>
            )}
          </Show>
        </tr>
      </tfoot>
    </table>
  );
}
