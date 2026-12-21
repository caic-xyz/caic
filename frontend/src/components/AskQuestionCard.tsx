// AskQuestionCard renders interactive or answered agent questions with option chips and custom text input.

import { createEffect, createSignal, For, Show, type Accessor } from "solid-js";
import type { AskQuestion, EventAsk } from "@sdk/types.gen";

import AutoResizeTextarea from "./AutoResizeTextarea";
import styles from "./AskQuestionCard.module.css";

// Answers submitted locally but not yet confirmed via SSE userInput event.
// Keyed by toolUseID so the state survives component remounts caused by
// keyed Match re-creation when group object identities change.
const pendingAskAnswers = new Map<string, string>();

export default function AskQuestionCard(props: {
  ask: EventAsk;
  interactive: boolean;
  answerText?: string;
  onSubmit: (text: string) => void;
}) {
  const questions = () => props.ask.questions;
  const [selections, setSelections] = createSignal<Map<number, Set<string>>>(new Map());
  const [otherTexts, setOtherTexts] = createSignal<Map<number, string>>(new Map());
  // eslint-disable-next-line solid/reactivity -- toolUseID is immutable per ask instance
  const toolUseID = props.ask.toolUseID;
  const [submitted, setSubmitted] = createSignal(pendingAskAnswers.has(toolUseID));
  const answered = () => props.answerText !== undefined || submitted();

  // Clean up pending entry once the server confirms the answer via SSE.
  createEffect(() => {
    if (props.answerText !== undefined) pendingAskAnswers.delete(toolUseID);
  });

  function toggleOption(qIdx: number, label: string, multiSelect: boolean) {
    setSelections((prev) => {
      const next = new Map(prev);
      const set = new Set(next.get(qIdx) ?? []);
      if (label === "__other__") {
        if (set.has(label)) {
          set.delete(label);
        } else {
          if (!multiSelect) set.clear();
          set.add(label);
        }
      } else if (set.has(label)) {
        set.delete(label);
      } else {
        if (!multiSelect) set.clear();
        set.add(label);
      }
      next.set(qIdx, set);
      return next;
    });
  }

  function setOtherText(qIdx: number, text: string) {
    setOtherTexts((prev) => {
      const next = new Map(prev);
      next.set(qIdx, text);
      return next;
    });
  }

  function formatAnswer(): string {
    const qs = questions() ?? [];
    const parts: string[] = [];
    for (let i = 0; i < qs.length; i++) {
      const q = qs[i];
      const sel = selections().get(i) ?? new Set();
      const labels: string[] = [];
      for (const s of sel) {
        if (s === "__other__") {
          labels.push(otherTexts().get(i) ?? "");
        } else {
          labels.push(s);
        }
      }
      const answer = labels.filter((l) => l.length > 0).join(", ");
      if (qs.length === 1) {
        parts.push(answer);
      } else {
        parts.push(`${q?.header ?? `Q${i + 1}`}: ${answer}`);
      }
    }
    return parts.join("\n");
  }

  function handleSubmit() {
    const answer = formatAnswer();
    if (!answer.trim()) return;
    pendingAskAnswers.set(toolUseID, answer);
    setSubmitted(true);
    props.onSubmit(answer);
  }

  const canInteract = (): boolean => props.interactive && !answered();

  return (
    <div class={canInteract() ? `${styles.askGroup} ${styles.askGroupActive}` : styles.askGroup}>
      <For each={questions()}>
        {(q: AskQuestion, qIdx: Accessor<number>) => (
          <div class={styles.askQuestion}>
            <Show when={q.header}>
              <div class={styles.askHeader}>{q.header}</div>
            </Show>
            <div class={styles.askText}>{q.question}</div>
            <div class={styles.askOptions}>
              <For each={q.options}>
                {(opt) => {
                  const selected = (): boolean => selections().get(qIdx())?.has(opt.label) ?? false;
                  return (
                    <button
                      class={selected() ? `${styles.askChip} ${styles.askChipSelected}` : styles.askChip}
                      disabled={!canInteract()}
                      onClick={() => toggleOption(qIdx(), opt.label, q.multiSelect ?? false)}
                      data-testid={`ask-option-${opt.label}`}
                    >
                      <span class={styles.askChipLabel}>{opt.label}</span>
                      <Show when={opt.description}>
                        <span class={styles.askChipDesc}>{opt.description}</span>
                      </Show>
                    </button>
                  );
                }}
              </For>
              {/* "Other" option */}
              <button
                class={
                  selections().get(qIdx())?.has("__other__")
                    ? `${styles.askChip} ${styles.askChipSelected}`
                    : styles.askChip
                }
                disabled={!canInteract()}
                onClick={() => toggleOption(qIdx(), "__other__", q.multiSelect ?? false)}
              >
                <span class={styles.askChipLabel}>Other</span>
              </button>
            </div>
            <Show when={selections().get(qIdx())?.has("__other__")}>
              <AutoResizeTextarea
                class={styles.askOtherInput}
                placeholder="Type your answer..."
                value={otherTexts().get(qIdx()) ?? ""}
                onInput={(v) => setOtherText(qIdx(), v)}
                disabled={!canInteract()}
              />
            </Show>
          </div>
        )}
      </For>
      <Show when={canInteract()}>
        <button class={styles.askSubmit} onClick={() => handleSubmit()} data-testid="ask-submit">
          Submit
        </button>
      </Show>
      <Show when={answered()}>
        <div class={styles.askSubmitted} data-testid="ask-submitted-answer">
          {props.answerText ?? pendingAskAnswers.get(toolUseID) ?? formatAnswer()}
        </div>
      </Show>
    </div>
  );
}
