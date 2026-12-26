// Agent question card with option chips, custom text input, send failures, and the answered state.

import { createEffect, For, Show, type Accessor } from "solid-js";
import type { AskQuestion, EventAsk } from "@sdk/types.gen";

import { newAnswerDraft, otherOption, type AnswerControls } from "../answerDraft";
import AutoResizeTextarea from "./AutoResizeTextarea";
import InlineError from "./InlineError";
import styles from "./AskQuestionCard.module.css";

export default function AskQuestionCard(props: {
  ask: EventAsk;
  interactive: boolean;
  answerText?: string;
  answer: AnswerControls;
}) {
  const questions = () => props.ask.questions;
  // The task's draft can belong to another question.
  const ownDraft = () => {
    const current = props.answer.draft();
    return current?.toolUseID === props.ask.toolUseID ? current : null;
  };
  const draft = () => ownDraft() ?? newAnswerDraft(props.ask.toolUseID);
  const selections = () => draft().selections;
  const otherTexts = () => draft().otherTexts;
  const submission = () => draft().submission;
  const sentAnswer = () => {
    const current = submission();
    return props.answerText ?? (current.kind === "sent" ? current.answer : null);
  };
  const sendError = () => {
    const current = submission();
    return current.kind === "draft" ? current.error : null;
  };

  // The server confirms the answer via SSE and owns it from then on.
  createEffect(() => {
    if (props.answerText !== undefined && ownDraft()) props.answer.setDraft(null);
  });

  function toggleOption(qIdx: number, label: string, multiSelect: boolean) {
    const labels = new Set(selections().get(qIdx) ?? []);
    if (!labels.delete(label)) {
      if (!multiSelect) labels.clear();
      labels.add(label);
    }
    props.answer.setDraft({ ...draft(), selections: new Map(selections()).set(qIdx, labels) });
  }

  function setOtherText(qIdx: number, text: string) {
    props.answer.setDraft({ ...draft(), otherTexts: new Map(otherTexts()).set(qIdx, text) });
  }

  function questionAnswer(qIdx: number): string {
    return [...(selections().get(qIdx) ?? [])]
      .map((label) => (label === otherOption ? (otherTexts().get(qIdx) ?? "") : label))
      .filter((label) => label.length > 0)
      .join(", ");
  }

  const hasAnswer = () => questions().some((_, i) => questionAnswer(i).trim() !== "");

  function formatAnswer(): string {
    const qs = questions();
    if (qs.length === 1) return questionAnswer(0);
    return qs.map((q, i) => `${q.header ?? `Q${i + 1}`}: ${questionAnswer(i)}`).join("\n");
  }

  function handleSubmit() {
    if (submission().kind !== "sending") props.answer.send(draft(), formatAnswer());
  }

  const awaitsAnswer = (): boolean => props.interactive && sentAnswer() === null;
  const canInteract = (): boolean => awaitsAnswer() && submission().kind !== "sending";

  return (
    <div class={awaitsAnswer() ? `${styles.askGroup} ${styles.askGroupActive}` : styles.askGroup}>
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
                  selections().get(qIdx())?.has(otherOption)
                    ? `${styles.askChip} ${styles.askChipSelected}`
                    : styles.askChip
                }
                disabled={!canInteract()}
                onClick={() => toggleOption(qIdx(), otherOption, q.multiSelect ?? false)}
              >
                <span class={styles.askChipLabel}>Other</span>
              </button>
            </div>
            <Show when={selections().get(qIdx())?.has(otherOption)}>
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
      <Show when={awaitsAnswer()}>
        {/* The button stays focusable while sending, so a failure returns the user to it. */}
        <button
          class={styles.askSubmit}
          disabled={!hasAnswer()}
          aria-disabled={submission().kind === "sending"}
          onClick={handleSubmit}
          data-testid="ask-submit"
        >
          {submission().kind === "sending" ? "Sending…" : "Submit"}
        </button>
        <Show when={sendError()}>{(message) => <InlineError message={message()} />}</Show>
      </Show>
      <Show when={sentAnswer() !== null}>
        <div class={styles.askSubmitted} data-testid="ask-submitted-answer">
          {sentAnswer()}
        </div>
      </Show>
    </div>
  );
}
