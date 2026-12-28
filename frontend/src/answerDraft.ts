// A task's unconfirmed answer to an agent question, which outlives the question card that edits it.
import type { ErrorMessage } from "@gomodedev/gomode/web/Errors";

export type AnswerSubmission =
  { kind: "draft"; error: ErrorMessage | null } | { kind: "sending" } | { kind: "sent"; answer: string };

/** AnswerDraft is what the user entered for one question card, and what became of it. */
export interface AnswerDraft {
  toolUseID: string;
  /** Chosen option labels by question index; otherOption stands for the text in otherTexts. */
  selections: ReadonlyMap<number, ReadonlySet<string>>;
  otherTexts: ReadonlyMap<number, string>;
  submission: AnswerSubmission;
}

/** AnswerControls gives a question card the answer draft of its task. */
export interface AnswerControls {
  draft: () => AnswerDraft | null;
  setDraft: (draft: AnswerDraft | null) => void;
  /** send submits text for draft and records the outcome in the draft. */
  send: (draft: AnswerDraft, text: string) => void;
}

/** otherOption is the option label that selects custom text. */
export const otherOption = "__other__";

export function newAnswerDraft(toolUseID: string): AnswerDraft {
  return {
    toolUseID,
    selections: new Map(),
    otherTexts: new Map(),
    submission: { kind: "draft", error: null },
  };
}

/** isUnsentAnswer reports whether losing draft would lose the user's input. */
export function isUnsentAnswer(draft: AnswerDraft): boolean {
  if (draft.submission.kind === "sent") return false;
  return (
    [...draft.selections.values()].some((labels) => labels.size > 0) ||
    [...draft.otherTexts.values()].some((text) => text.trim() !== "")
  );
}
