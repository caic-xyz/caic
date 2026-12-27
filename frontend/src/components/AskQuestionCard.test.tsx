// Tests question card selection, custom answers, multi-question formatting, send outcomes, and the answered state.

import { createSignal } from "solid-js";
import { describe, it } from "node:test";
import { expect, vi } from "@tests/expect";
import { render, screen } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";

import { newAnswerDraft, type AnswerDraft } from "../answerDraft";
import AskQuestionCard from "./AskQuestionCard";

function taskAnswer() {
  const [draft, setDraft] = createSignal<AnswerDraft | null>(null);
  return { draft, setDraft: (next: AnswerDraft | null) => void setDraft(next), send: vi.fn() };
}

const store = {
  toolUseID: "ask-store",
  questions: [{ question: "Which store?", options: [{ label: "Redis" }, { label: "SQLite" }] }],
};

describe("AskQuestionCard", () => {
  it("submits the last chosen option of a single choice and displays the sent answer", async () => {
    const user = userEvent.setup();
    const answer = taskAnswer();
    render(() => <AskQuestionCard ask={store} interactive answer={answer} />);
    expect(screen.getByTestId("ask-submit")).toBeDisabled();

    await user.click(screen.getByTestId("ask-option-Redis"));
    await user.click(screen.getByTestId("ask-option-SQLite"));
    await user.click(screen.getByTestId("ask-submit"));

    const draft = answer.draft();
    if (!draft) throw new Error("the choice made no draft");
    expect(answer.send).toHaveBeenCalledWith(draft, "SQLite");
    answer.setDraft({ ...draft, submission: { kind: "sent", answer: "SQLite" } });
    expect(screen.getByTestId("ask-submitted-answer")).toHaveTextContent("SQLite");
    expect(screen.queryByTestId("ask-submit")).not.toBeInTheDocument();
  });

  it("formats multi-select options and custom Other text across multiple questions", async () => {
    const user = userEvent.setup();
    const answer = taskAnswer();
    render(() => (
      <AskQuestionCard
        ask={{
          toolUseID: "ask-multi",
          questions: [
            {
              header: "Targets",
              question: "Select targets",
              multiSelect: true,
              options: [{ label: "Go" }, { label: "TS" }],
            },
            {
              header: "Notes",
              question: "Anything else?",
              options: [{ label: "None" }],
            },
          ],
        }}
        interactive
        answer={answer}
      />
    ));

    await user.click(screen.getByTestId("ask-option-Go"));
    await user.click(screen.getByTestId("ask-option-TS"));
    const otherButtons = screen.getAllByRole("button", { name: "Other" });
    const secondOther = otherButtons[1];
    if (!secondOther) throw new Error("expected second Other button");
    await user.click(secondOther);

    const textbox = screen.getByRole("textbox");
    await user.click(textbox);
    await user.keyboard("Keep it terse");
    await user.click(screen.getByTestId("ask-submit"));

    expect(answer.send).toHaveBeenCalledWith(answer.draft(), "Targets: Go, TS\nNotes: Keep it terse");
  });

  it("locks the choice while it sends and offers it again after a failure", async () => {
    const user = userEvent.setup();
    const answer = taskAnswer();
    const draft = { ...newAnswerDraft(store.toolUseID), selections: new Map([[0, new Set(["Redis"])]]) };
    answer.setDraft({ ...draft, submission: { kind: "sending" } });
    render(() => <AskQuestionCard ask={store} interactive answer={answer} />);
    expect(screen.getByTestId("ask-submit")).toHaveTextContent("Sending…");
    expect(screen.getByTestId("ask-option-SQLite")).toBeDisabled();
    expect(screen.queryByTestId("ask-submitted-answer")).not.toBeInTheDocument();
    await user.click(screen.getByTestId("ask-submit"));
    expect(answer.send).not.toHaveBeenCalled();

    answer.setDraft({
      ...draft,
      submission: { kind: "draft", error: { text: "Could not send the answer. Agent is not running.", details: null } },
    });
    expect(screen.getByRole("alert")).toHaveTextContent("Could not send the answer. Agent is not running.");
    await user.click(screen.getByTestId("ask-submit"));
    expect(answer.send).toHaveBeenCalledWith(answer.draft(), "Redis");
  });

  it("renders a confirmed answer as read-only and drops its draft", () => {
    const answer = taskAnswer();
    answer.setDraft({ ...newAnswerDraft(store.toolUseID), submission: { kind: "sent", answer: "Redis" } });
    render(() => <AskQuestionCard ask={store} interactive answerText="Redis" answer={answer} />);

    expect(screen.getByTestId("ask-option-Redis")).toBeDisabled();
    expect(screen.queryByTestId("ask-submit")).not.toBeInTheDocument();
    expect(screen.getByTestId("ask-submitted-answer")).toHaveTextContent("Redis");
    expect(answer.draft()).toBeNull();
  });

  it("leaves the draft of another question alone", () => {
    const answer = taskAnswer();
    const other = { ...newAnswerDraft("ask-newer"), selections: new Map([[0, new Set(["Redis"])]]) };
    answer.setDraft(other);
    render(() => <AskQuestionCard ask={store} interactive={false} answerText="SQLite" answer={answer} />);
    expect(screen.getByTestId("ask-submitted-answer")).toHaveTextContent("SQLite");
    expect(answer.draft()).toEqual(other);
  });
});
