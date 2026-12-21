// Tests AskQuestionCard option selection, custom answers, multi-question formatting, and read-only answered state.

import { describe, it } from "node:test";
import { expect, vi } from "@tests/expect";
import { render, screen } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";

import AskQuestionCard from "./AskQuestionCard";

describe("AskQuestionCard", () => {
  it("submits a selected single-choice option and displays the submitted answer", async () => {
    const user = userEvent.setup();
    const onSubmit = vi.fn();
    render(() => (
      <AskQuestionCard
        ask={{
          toolUseID: "ask-single",
          questions: [
            {
              question: "Which option?",
              options: [
                { label: "Alpha", description: "First choice" },
                { label: "Beta", description: "Second choice" },
              ],
            },
          ],
        }}
        interactive
        onSubmit={onSubmit}
      />
    ));

    await user.click(screen.getByTestId("ask-option-Alpha"));
    await user.click(screen.getByTestId("ask-option-Beta"));
    await user.click(screen.getByTestId("ask-submit"));

    expect(onSubmit).toHaveBeenCalledWith("Beta");
    expect(screen.getByTestId("ask-submitted-answer")).toHaveTextContent("Beta");
    expect(screen.queryByTestId("ask-submit")).not.toBeInTheDocument();
  });

  it("formats multi-select options and custom Other text across multiple questions", async () => {
    const user = userEvent.setup();
    const onSubmit = vi.fn();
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
        onSubmit={onSubmit}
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

    expect(onSubmit).toHaveBeenCalledWith("Targets: Go, TS\nNotes: Keep it terse");
  });

  it("renders confirmed answerText as read-only", () => {
    render(() => (
      <AskQuestionCard
        ask={{
          toolUseID: "ask-answered",
          questions: [{ question: "Proceed?", options: [{ label: "Yes" }, { label: "No" }] }],
        }}
        interactive
        answerText="Yes"
        onSubmit={() => {}}
      />
    ));

    expect(screen.getByTestId("ask-option-Yes")).toBeDisabled();
    expect(screen.queryByTestId("ask-submit")).not.toBeInTheDocument();
    expect(screen.getByTestId("ask-submitted-answer")).toHaveTextContent("Yes");
  });
});
