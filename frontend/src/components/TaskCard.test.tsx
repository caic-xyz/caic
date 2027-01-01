// Tests for the compact task card summary.

import { afterEach, describe, it } from "node:test";
import { ok } from "node:assert/strict";
import { fireEvent, render, screen, waitFor, within } from "@solidjs/testing-library";
import { MemoryRouter, Route } from "@solidjs/router";
import userEvent from "@testing-library/user-event";
import { createSignal, type JSX } from "solid-js";
import { expect, vi } from "@tests/expect";

import { APIError } from "@sdk/api.gen";
import type { EventStats } from "@sdk/types.gen";
import type { TaskCardProps } from "./TaskCard";

import TaskCard from "./TaskCard";
import { api } from "../api";
import type { TaskActionError } from "../errors";

const now = () => Date.parse("2026-07-08T12:00:00Z");

function props(overrides: Partial<TaskCardProps> = {}): TaskCardProps {
  return {
    id: "1",
    title: "Task",
    state: "running",
    stateUpdatedAt: new Date("2026-07-08T11:59:00Z"),
    repos: [{ name: "repo", branch: "task-branch" }],
    harness: "claude",
    model: "claude-sonnet-4",
    costUSD: 0,
    costKnown: true,
    duration: 0,
    numTurns: 0,
    activeInputTokens: 0,
    activeCacheReadTokens: 0,
    cumulativeInputTokens: 0,
    cumulativeCacheCreationInputTokens: 0,
    cumulativeCacheReadInputTokens: 0,
    cumulativeOutputTokens: 0,
    contextWindowLimit: 200_000,
    autoCompactTokenLimit: 0,
    runtime: { id: "rt" },
    cpuThrottled: false,
    hostPressure: { cpu: null, memory: null },
    selected: false,
    tabIndex: 0,
    now,
    onClick: () => undefined,
    onClearContext: () => undefined,
    actionError: null,
    onActionError: () => undefined,
    onDismissError: () => undefined,
    onSyncError: () => undefined,
    purgeModifierActive: false,
    ...overrides,
  };
}

/**
 * Render a card as a matched route inside a memory router. The card's links are
 * router links: without a router the click falls through to the browser, which
 * jsdom refuses to follow across documents, and the router renders its children
 * as route definitions rather than as arbitrary content.
 */
function renderCard(card: () => JSX.Element) {
  return render(() => (
    <MemoryRouter>
      <Route path="*" component={card} />
    </MemoryRouter>
  ));
}

describe("TaskCard", () => {
  afterEach(() => vi.restoreAllMocks());

  describe("title editing", () => {
    it("opens the task when the card is not selected", async () => {
      const onClick = vi.fn();
      renderCard(() => <TaskCard {...props({ onClick })} />);
      await userEvent.setup().click(screen.getByText("Task"));
      expect(onClick).toHaveBeenCalledOnce();
      expect(screen.queryByRole("textbox", { name: "Task title" })).not.toBeInTheDocument();
    });

    it("saves a trimmed title on Enter and shows it until the stream delivers it", async () => {
      const setTaskTitle = vi.spyOn(api, "setTaskTitle").mockResolvedValue({ status: "ok" });
      const onClick = vi.fn();
      renderCard(() => <TaskCard {...props({ selected: true, onClick })} />);
      const user = userEvent.setup();
      await user.click(screen.getByText("Task"));
      const input = screen.getByRole("textbox", { name: "Task title" });
      await user.clear(input);
      await user.type(input, "  Renamed task  {Enter}");
      expect(setTaskTitle).toHaveBeenCalledWith("1", { title: "Renamed task" });
      expect(onClick).not.toHaveBeenCalled();
      expect(screen.queryByRole("textbox", { name: "Task title" })).not.toBeInTheDocument();
      expect(screen.getByText("Renamed task")).toBeInTheDocument();
    });

    it("cancels on Escape and skips an unchanged manual title", async () => {
      const setTaskTitle = vi.spyOn(api, "setTaskTitle").mockResolvedValue({ status: "ok" });
      renderCard(() => <TaskCard {...props({ selected: true, titleManual: true })} />);
      const user = userEvent.setup();
      await user.click(screen.getByText("Task"));
      await user.type(screen.getByRole("textbox", { name: "Task title" }), " more{Escape}");
      await user.click(screen.getByText("Task"));
      await user.keyboard("{Enter}");
      expect(setTaskTitle).not.toHaveBeenCalled();
      expect(screen.getByText("Task")).toBeInTheDocument();
    });

    it("keeps or regenerates an automatic title on Enter", async () => {
      const setTaskTitle = vi.spyOn(api, "setTaskTitle").mockResolvedValue({ status: "ok" });
      renderCard(() => <TaskCard {...props({ selected: true })} />);
      const user = userEvent.setup();
      await user.click(screen.getByText("Task"));
      await user.keyboard("{Enter}");
      expect(setTaskTitle).toHaveBeenLastCalledWith("1", { title: "Task" });
      await user.click(screen.getByText("Task"));
      await user.clear(screen.getByRole("textbox", { name: "Task title" }));
      await user.keyboard("{Enter}");
      expect(setTaskTitle).toHaveBeenLastCalledWith("1", { title: "" });
      expect(setTaskTitle).toHaveBeenCalledTimes(2);
    });

    it("saves on blur only what the user edited when the title was regenerated meanwhile", async () => {
      const setTaskTitle = vi.spyOn(api, "setTaskTitle").mockResolvedValue({ status: "ok" });
      const [title, setTitle] = createSignal("Task");
      renderCard(() => <TaskCard {...props({ selected: true, title: title() })} />);
      const user = userEvent.setup();
      await user.click(screen.getByText("Task"));
      setTitle("Generated");
      await user.tab();
      expect(setTaskTitle).not.toHaveBeenCalled();
      await user.click(screen.getByText("Generated"));
      await user.type(screen.getByRole("textbox", { name: "Task title" }), " and edited");
      setTitle("Generated again");
      await user.tab();
      expect(setTaskTitle).toHaveBeenCalledExactlyOnceWith("1", { title: "Generated and edited" });
    });

    it("keeps typed text when the task updates during editing", async () => {
      // Minimized from a phone where task updates reset a cleared field.
      const [cost, setCost] = createSignal(0);
      const [title, setTitle] = createSignal("Task");
      renderCard(() => <TaskCard {...props({ selected: true, costUSD: cost(), title: title() })} />);
      const user = userEvent.setup();
      await user.click(screen.getByText("Task"));
      const input = screen.getByRole("textbox", { name: "Task title" });
      await user.clear(input);
      setCost(1);
      setTitle("Generated elsewhere");
      expect(input).toHaveValue("");
    });

    it("clears a manual title to return to automatic titling", async () => {
      const setTaskTitle = vi.spyOn(api, "setTaskTitle").mockResolvedValue({ status: "ok" });
      renderCard(() => <TaskCard {...props({ selected: true, titleManual: true })} />);
      const user = userEvent.setup();
      await user.click(screen.getByText("Task"));
      const input = screen.getByRole("textbox", { name: "Task title" });
      expect(input).toHaveAttribute("placeholder", "Automatic title");
      await user.clear(input);
      await user.keyboard("{Enter}");
      expect(setTaskTitle).toHaveBeenCalledWith("1", { title: "" });
      expect(screen.getByText("Task")).toBeInTheDocument();
    });

    it("restores the title and reports a failed save", async () => {
      vi.spyOn(api, "setTaskTitle").mockRejectedValue(new APIError(403, "FORBIDDEN"));
      const onActionError = vi.fn();
      renderCard(() => <TaskCard {...props({ selected: true, onActionError })} />);
      const user = userEvent.setup();
      await user.click(screen.getByText("Task"));
      await user.type(screen.getByRole("textbox", { name: "Task title" }), " renamed{Enter}");
      await vi.waitFor(() =>
        expect(onActionError).toHaveBeenCalledWith({
          text: "Could not rename the task. Your account is not allowed to do this.",
          details: "FORBIDDEN",
        }),
      );
      expect(screen.getByText("Task")).toBeInTheDocument();
    });
  });

  it("shows container-relative resource levels, unknown capacity, stale samples, and terminal state", () => {
    const [sample, setSample] = createSignal<EventStats | undefined>();
    const [state, setState] = createSignal<TaskCardProps["state"]>("running");
    const [cpuThrottled, setCPUThrottled] = createSignal(false);
    renderCard(() => (
      <TaskCard {...props({ resourceUsage: sample(), state: state(), cpuThrottled: cpuThrottled() })} />
    ));
    const levels = screen.getByTestId("task-resource-levels");
    const cpu = screen.getByTestId("task-cpu-level");
    const memory = screen.getByTestId("task-memory-level");
    expect(levels).toHaveAccessibleName(/Resources: pending/);
    const unavailable = cpu.getAttribute("class");
    const initial: EventStats = {
      ts: now(),
      cpuPerc: 100,
      cpuCeiling: 2,
      cpuQuota: 2,
      runtimeCPUs: 16,
      memUsed: 750,
      memLimit: 1000,
      memPerc: 75,
      netRx: 0,
      netTx: 0,
      blockRead: 0,
      blockWrite: 0,
      diskUsed: -1,
    };
    setSample(initial);
    expect(levels).toHaveAccessibleName(/CPU: .*\(50\.0%\)\sRAM: .*\(75\.0%\)/);
    expect(screen.queryByTestId("cpu-throttle-badge")).not.toBeInTheDocument();
    setCPUThrottled(true);
    expect(within(cpu).getByTestId("cpu-throttle-badge")).toBeInTheDocument();
    expect(levels).toHaveAccessibleName(/CPU throttled due to host memory pressure/);
    setCPUThrottled(false);
    expect(screen.queryByTestId("cpu-throttle-badge")).not.toBeInTheDocument();
    const warning = cpu.getAttribute("class");
    const high = memory.getAttribute("class");
    expect(warning).not.toBe(unavailable);
    expect(high).not.toBe(warning);
    setSample({ ...initial, cpuPerc: 0, memUsed: 0 });
    expect(levels).toHaveAccessibleName(/CPU: .*\(0\.0%\)/);
    expect(cpu.getAttribute("class")).not.toBe(warning);
    expect(cpu.getAttribute("class")).not.toBe(high);
    const normal = cpu.getAttribute("class");
    setSample({ ...initial, cpuPerc: 99.8, memUsed: 499 });
    expect(cpu).toHaveAttribute("class", normal);
    expect(memory).toHaveAttribute("class", normal);
    setSample({ ...initial, cpuPerc: 149.8, memUsed: 500 });
    expect(cpu).toHaveAttribute("class", warning);
    expect(memory).toHaveAttribute("class", warning);
    setSample({ ...initial, cpuPerc: 150, memUsed: 749 });
    expect(cpu).toHaveAttribute("class", high);
    expect(memory).toHaveAttribute("class", warning);
    setSample({ ...initial, cpuCeiling: null, memLimit: 0 });
    expect(cpu).toHaveAttribute("class", unavailable);
    expect(memory).toHaveAttribute("class", unavailable);
    expect(levels).toHaveAccessibleName(/CPU: .*\/ — \(—\)\sRAM: .*\/ — \(—\)/);
    setSample({ ...initial, cpuError: "inspect failed" });
    expect(cpu).toHaveAttribute("class", unavailable);
    expect(memory).toHaveAttribute("class", high);
    expect(levels).toHaveAccessibleName(/CPU metadata: unavailable/);
    setSample({ ...initial, ts: now() - 16_000 });
    setCPUThrottled(true);
    expect(within(cpu).getByTestId("cpu-throttle-badge")).toBeInTheDocument();
    expect(cpu).toHaveAttribute("class", unavailable);
    expect(memory).toHaveAttribute("class", unavailable);
    expect(levels).toHaveAccessibleName(/Sample: stale/);
    setState("stopped");
    expect(screen.queryByTestId("task-resource-levels")).not.toBeInTheDocument();
  });

  it("uses native context occupancy instead of billed input and shows an explicit zero", () => {
    const [used, setUsed] = createSignal<number | null>(45_000);
    renderCard(() => (
      <TaskCard {...props({ contextUsed: used(), activeInputTokens: 123, activeCacheReadTokens: 456 })} />
    ));
    const meter = screen.getByTestId("task-card-tokens");
    expect(meter).toHaveTextContent("45kt/200kt");
    const trigger = meter.parentElement;
    if (!trigger) throw new Error("Missing token tooltip trigger");
    fireEvent.mouseEnter(trigger);
    expect(screen.getByText(/^45kt context\n/, { normalizer: (text) => text })).toBeInTheDocument();
    fireEvent.mouseLeave(trigger);
    setUsed(0);
    expect(screen.getByTestId("task-card-tokens")).toHaveTextContent("0t/200kt");
    setUsed(null);
    expect(screen.getByTestId("task-card-tokens")).toHaveTextContent("579t/200kt");
  });

  it("shortens provider-qualified models and exposes the full name on hover", () => {
    renderCard(() => <TaskCard {...props({ harness: "pi", model: "openai-codex/gpt-6.1-sol", effort: "medium" })} />);

    const model = screen.getByText("6.1-sol");
    expect(model.closest("div")).toHaveTextContent("pi · 6.1-sol · medium");
    expect(screen.queryByText("openai-codex/gpt-6.1-sol")).not.toBeInTheDocument();
    const trigger = model.parentElement;
    if (!trigger) throw new Error("Missing model tooltip trigger");
    fireEvent.mouseEnter(trigger);
    expect(screen.getByText("openai-codex/gpt-6.1-sol")).toBeInTheDocument();
  });

  it("shows the harness logo with the harness name as accessible name and tooltip", () => {
    renderCard(() => (
      <TaskCard {...props({ harness: "codex", harnessLogoUrl: "/logos/codex.svg", model: "gpt-5", effort: "low" })} />
    ));

    const logo = screen.getByRole("img", { name: "codex" });
    expect(logo).toHaveAttribute("src", "/logos/codex.svg");
    expect(logo.closest("div")).toHaveTextContent(/^gpt-5 · low$/);
    const trigger = logo.parentElement;
    if (!trigger) throw new Error("Missing harness tooltip trigger");
    fireEvent.mouseEnter(trigger);
    expect(screen.getByText("codex")).toBeInTheDocument();
  });

  it("shows the product name for harnesses with one", () => {
    renderCard(() => (
      <TaskCard
        {...props({ harness: "dsh", harnessLogoUrl: "/logos/deepseek.svg", model: "deepseek-flash", effort: "low" })}
      />
    ));

    const logo = screen.getByRole("img", { name: "DeepSeek Harness" });
    const trigger = logo.parentElement;
    if (!trigger) throw new Error("Missing harness tooltip trigger");
    fireEvent.mouseEnter(trigger);
    expect(screen.getByText("DeepSeek Harness")).toBeInTheDocument();
  });

  it("uses the final model-name segment without a harness", () => {
    renderCard(() => <TaskCard {...props({ harness: undefined, model: "provider/family/model", effort: "high" })} />);
    expect(screen.getByText("model").closest("div")).toHaveTextContent(/^model · high$/);
  });

  it("opens the model tooltip on tap and keyboard activation without selecting the task", () => {
    const onClick = vi.fn();
    renderCard(() => <TaskCard {...props({ model: "provider/model", onClick })} />);
    const trigger = screen.getByRole("button", { name: "model" });

    fireEvent.click(trigger);
    expect(screen.getByText("provider/model")).toBeInTheDocument();
    fireEvent.keyDown(trigger, { key: "Escape" });
    expect(screen.queryByText("provider/model")).not.toBeInTheDocument();
    fireEvent.keyDown(trigger, { key: "Enter" });
    expect(screen.getByText("provider/model")).toBeInTheDocument();
    fireEvent.keyDown(trigger, { key: " " });
    expect(screen.queryByText("provider/model")).not.toBeInTheDocument();
    expect(onClick).not.toHaveBeenCalled();
  });

  it("keeps the full model name visible after the first touch tap", () => {
    const onClick = vi.fn();
    renderCard(() => <TaskCard {...props({ model: "provider/model", onClick })} />);
    const trigger = screen.getByRole("button", { name: "model" });

    fireEvent(trigger, Object.assign(new Event("pointerover", { bubbles: true }), { pointerType: "touch" }));
    fireEvent.mouseEnter(trigger);
    fireEvent(trigger, Object.assign(new Event("pointerdown", { bubbles: true }), { pointerType: "touch" }));
    fireEvent.focus(trigger);
    fireEvent.click(trigger);
    expect(screen.getByText("provider/model")).toBeInTheDocument();
    fireEvent.click(trigger);
    expect(screen.queryByText("provider/model")).not.toBeInTheDocument();
    expect(onClick).not.toHaveBeenCalled();
  });

  it("keeps unqualified model names unchanged", () => {
    renderCard(() => <TaskCard {...props({ model: "deepseek-flash" })} />);
    expect(screen.getByText("deepseek-flash")).toBeInTheDocument();
  });

  for (const harness of ["claude", "codex", "antigravity", "pi", undefined]) {
    it(`shows cost beside timing without depending on model metadata (${harness})`, () => {
      renderCard(() => (
        <TaskCard
          {...props({
            harness,
            model: undefined,
            costUSD: 1.25,
            duration: 10,
            turnStartedAt: new Date("2026-07-08T11:59:00Z"),
          })}
        />
      ));

      const cost = screen.getByTestId("task-card-cost");
      const timing = cost.parentElement;
      expect(cost).toHaveTextContent("$1.25");
      expect(timing).toHaveTextContent(/1m\s*\/\s*1m 10s/);
      expect(timing?.parentElement).toContainElement(screen.getByTestId("state-badge"));
    });
  }

  it("stops counting while only background commands keep the task running", () => {
    renderCard(() => <TaskCard {...props({ costUSD: 1.25, duration: 10 })} />);
    expect(screen.getByTestId("task-card-cost").parentElement).toHaveTextContent(/1m\s*\/\s*10s/);
  });

  it("shows cost without a timer or leading separator for an untimed stopped task", () => {
    renderCard(() => <TaskCard {...props({ state: "stopped", duration: 0, costUSD: 0.01 })} />);
    expect(screen.getByTestId("task-card-cost").parentElement).toHaveTextContent(/^\$0\.01$/);
  });

  it("shows reported zero cost", () => {
    renderCard(() => <TaskCard {...props({ costUSD: 0, costKnown: true })} />);
    expect(screen.getByTestId("task-card-cost")).toHaveTextContent("$0.00");
  });

  it("omits unknown cost", () => {
    renderCard(() => <TaskCard {...props({ costUSD: 0, costKnown: false })} />);
    expect(screen.queryByTestId("task-card-cost")).not.toBeInTheDocument();
  });

  it("counts running background work, names it in the card's accessible name, and omits it without any", () => {
    const [background, setBackground] = createSignal<TaskCardProps["background"]>({
      commands: 0,
      watches: 1,
      agents: 2,
    });
    const { container } = renderCard(() => <TaskCard {...props({ background: background() })} />);
    expect(screen.getByRole("img", { name: "Background: 2 agents · 1 watch" })).toHaveTextContent(/^21$/);
    expect(container.querySelector("[data-task-id]")).toHaveAccessibleName(/Background: 2 agents · 1 watch/);
    setBackground(undefined);
    expect(screen.queryByTestId("task-card-background")).not.toBeInTheDocument();
  });

  it("samples elapsed time when the background tooltip opens and holds it until reopening", (t) => {
    let clock = now();
    const [label, setLabel] = createSignal("Review the changes");
    t.mock.method(Date, "now", () => clock);
    renderCard(() => (
      <TaskCard
        {...props({
          background: { commands: 0, watches: 0, agents: 1 },
          backgroundItems: [{ kind: "agent", label: label(), startedAt: new Date("2026-07-08T11:59:30Z") }],
          now: () => Date.now(),
        })}
      />
    ));
    const trigger = screen.getByRole("button", { name: "Background: 1 agent" });
    fireEvent.focus(trigger);
    expect(screen.getByRole("tooltip")).toHaveTextContent("• Agent: Review the changes (0:30)");
    clock += 15_000;
    setLabel("Review API changes");
    expect(screen.getByRole("tooltip")).toHaveTextContent("• Agent: Review API changes (0:30)");
    fireEvent.keyDown(trigger, { key: "Escape" });
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
    fireEvent.keyDown(trigger, { key: "Enter" });
    expect(screen.getByRole("tooltip")).toHaveTextContent("• Agent: Review API changes (0:45)");
  });

  it("renders every repository and branch before Git status is available", () => {
    renderCard(() => (
      <TaskCard
        {...props({
          runtime: undefined,
          repos: [
            { name: "repo/primary", branch: "caic-1" },
            { name: "repo/extra", branch: "caic-2" },
          ],
        })}
      />
    ));

    const rows = screen.getAllByTestId("task-card-repo-state");
    expect(rows).toHaveLength(2);
    expect(rows[0]).toHaveTextContent("repo/primary · caic-1");
    expect(rows[1]).toHaveTextContent("repo/extra · caic-2");
    expect(screen.queryByRole("img")).not.toBeInTheDocument();
  });

  it("shows the complete repository-state component in the bottom row", async () => {
    renderCard(() => (
      <TaskCard
        {...props({
          repoStates: [
            {
              repository: 0,
              submodule: "",
              name: "repo",
              branch: "task-branch",
              ahead: 1,
              behind: 0,
              changedFiles: 2,
              linesAdded: 12,
              linesDeleted: 3,
              uncommittedFiles: 1,
              conflicts: 0,
            },
          ],
        })}
      />
    ));

    expect(await screen.findByRole("img")).toHaveAccessibleName(
      "2 changed files, 12 additions, 3 deletions, 1 uncommitted file, 1 commit ahead of upstream",
    );
    const repoStateRow = await screen.findByTestId("task-card-repo-state");
    expect(repoStateRow).toHaveTextContent("task-branch");
    expect(screen.getAllByText("task-branch")).toHaveLength(1);
    expect(screen.getByText("2f")).toBeInTheDocument();
    expect(screen.getByText("+12")).toBeInTheDocument();
    expect(screen.getByText("−3")).toBeInTheDocument();
  });

  it("adds a row per unmapped repository, warning only for work at risk", async () => {
    const [state, setState] = createSignal<TaskCardProps["state"]>("waiting");
    renderCard(() => (
      <TaskCard
        {...props({
          state: state(),
          unmappedRepos: [
            {
              containerPath: "/home/user/src/parser",
              url: "https://example.com/parser.git",
              branch: "fix",
              changed: 2,
              untracked: 1,
              unpushed: 3,
              stashes: 1,
              atRisk: true,
            },
            {
              containerPath: "/home/user/src/reference",
              branch: "main",
              changed: 0,
              untracked: 0,
              unpushed: 0,
              stashes: 0,
              atRisk: false,
            },
          ],
        })}
      />
    ));

    expect(screen.getByTestId("task-card-repo-state")).toHaveTextContent("repo · task-branch");
    const [work, reference] = screen.getAllByTestId("task-card-unmapped-repo");
    ok(work);
    ok(reference);
    expect(work).toHaveTextContent("parser · fix");
    expect(work).toHaveAttribute("data-at-risk");
    expect(within(work).getByRole("img")).toHaveAccessibleName(
      "2 changed files, 1 untracked file, 3 unpushed commits, 1 stash",
    );
    const badge = within(work).getByRole("button", { name: "Not synchronized to the host" });
    await userEvent.hover(badge);
    expect(await screen.findByRole("tooltip")).toHaveTextContent("/home/user/src/parser");
    expect(reference).toHaveTextContent("reference · main");
    expect(reference).not.toHaveAttribute("data-at-risk");
    expect(within(reference).queryByRole("img")).not.toBeInTheDocument();

    setState("purged");
    expect(screen.queryAllByTestId("task-card-unmapped-repo")).toHaveLength(0);
  });

  it("lists the starting repository first and the others by name", () => {
    renderCard(() => (
      <TaskCard
        {...props({
          repos: [
            { name: "main", branch: "caic-1" },
            { name: "zlib", branch: "caic-1" },
            { name: "agent", branch: "caic-1" },
          ],
        })}
      />
    ));

    expect(screen.getAllByTestId("task-card-repo-state").map((row) => row.textContent)).toEqual([
      "main · caic-1",
      "agent · caic-1",
      "zlib · caic-1",
    ]);
  });

  it("matches partial compact states to their repository names", () => {
    renderCard(() => (
      <TaskCard
        {...props({
          repos: [
            { name: "primary", branch: "caic-1" },
            { name: "secondary", branch: "caic-2" },
          ],
          diffStat: [{ path: "secondary/main.go", linesAdded: 5, linesDeleted: 1, oldSize: -1, newSize: -1 }],
          repoStates: [
            {
              repository: 0,
              submodule: "",
              name: "secondary",
              branch: "caic-2",
              ahead: 3,
              behind: 2,
              changedFiles: 1,
              changedSubmodules: 1,
              submoduleStats: [{ path: "vendor/cad_tools", files: 1, added: 3, deleted: 2 }],
              linesAdded: 5,
              linesDeleted: 1,
              uncommittedFiles: 0,
              conflicts: 0,
            },
          ],
        })}
      />
    ));

    const [primary, secondary] = screen.getAllByTestId("task-card-repo-state");
    ok(primary);
    ok(secondary);
    expect(primary).toHaveTextContent("primary · caic-1");
    expect(secondary).toHaveTextContent("secondary · caic-2");
    const name = "1 submodule changed";
    expect(within(primary).queryByRole("button", { name })).not.toBeInTheDocument();
    const warning = within(secondary).getByRole("button", { name });
    expect(warning.textContent).toBe("1");
    fireEvent.mouseEnter(warning);
    expect(screen.getByRole("tooltip")).toHaveTextContent("vendor/cad_tools · 1 file +3 −2");
    expect(screen.getByRole("img")).toHaveAccessibleName(
      "1 changed file, 5 additions, 1 deletion, 3 commits ahead of upstream, 2 commits behind upstream",
    );
  });

  it("updates the repository state when the task stream pushes new values", async () => {
    const [repoStates, setRepoStates] = createSignal<TaskCardProps["repoStates"]>([
      {
        repository: 0,
        submodule: "",
        name: "repo",
        branch: "task-branch",
        ahead: 1,
        behind: 0,
        changedFiles: 2,
        changedSubmodules: 2,
        linesAdded: 12,
        linesDeleted: 3,
        uncommittedFiles: 1,
        conflicts: 0,
      },
    ]);
    renderCard(() => <TaskCard {...props()} repoStates={repoStates()} />);

    expect(await screen.findByRole("img")).toHaveAccessibleName(
      "2 changed files, 12 additions, 3 deletions, 1 uncommitted file, 1 commit ahead of upstream",
    );
    const warning = screen.getByRole("button", { name: "2 submodules changed" });
    expect(warning.textContent).toBe("2");
    fireEvent.mouseEnter(warning);
    expect(screen.getByRole("tooltip")).toHaveTextContent("2 submodules changed · details unavailable");

    // The backend probe pushed a newer state; the card re-renders reactively
    // without any client-side fetch.
    setRepoStates([
      {
        repository: 0,
        submodule: "",
        name: "repo",
        branch: "task-branch",
        ahead: 3,
        behind: 0,
        changedFiles: 5,
        linesAdded: 20,
        linesDeleted: 4,
        uncommittedFiles: 0,
        conflicts: 0,
      },
    ]);
    expect(await screen.findByRole("img")).toHaveAccessibleName(
      "5 changed files, 20 additions, 4 deletions, 3 commits ahead of upstream",
    );
    expect(screen.queryByRole("button", { name: "2 submodules changed" })).not.toBeInTheDocument();
  });

  it("keeps the repository row elements and open tooltip when a snapshot pushes equal states", () => {
    const state = () => ({
      repository: 0,
      submodule: "",
      name: "repo",
      branch: "task-branch",
      ahead: 0,
      behind: 0,
      changedFiles: 2,
      changedSubmodules: 2,
      linesAdded: 9,
      linesDeleted: 3,
      uncommittedFiles: 0,
      conflicts: 0,
    });
    const [repoStates, setRepoStates] = createSignal<TaskCardProps["repoStates"]>([state()]);
    renderCard(() => <TaskCard {...props()} repoStates={repoStates()} />);
    const warning = screen.getByRole("button", { name: "2 submodules changed" });
    fireEvent.mouseEnter(warning);
    expect(screen.getByRole("tooltip")).toBeInTheDocument();

    setRepoStates([state()]);

    expect(warning.isConnected).toBe(true);
    expect(screen.getByRole("button", { name: "2 submodules changed" })).toBe(warning);
    expect(screen.getByRole("tooltip")).toBeInTheDocument();
  });

  it("falls back to the task diff stat while repository states are not pushed yet", () => {
    renderCard(() => (
      <TaskCard
        {...props({
          diffStat: [{ path: "main.go", linesAdded: 5, linesDeleted: 1, oldSize: -1, newSize: -1 }],
        })}
      />
    ));

    // The compact probe has not produced a DiffStatMessage with repository
    // states yet; the card must still summarize the pushed diff stat instead
    // of going blank.
    expect(screen.getByTestId("task-card-repo-state")).toHaveTextContent("task-branch");
    expect(screen.getByRole("img")).toHaveAccessibleName("1 changed file, 5 additions, 1 deletion");
    expect(screen.getByText("1f")).toBeInTheDocument();
    expect(screen.getByText("+5")).toBeInTheDocument();
    expect(screen.getByText("−1")).toBeInTheDocument();
  });

  it("replaces the diff-stat fallback once repository states are pushed", async () => {
    const [repoStates, setRepoStates] = createSignal<TaskCardProps["repoStates"]>(undefined);
    renderCard(() => (
      <TaskCard
        {...props({
          diffStat: [{ path: "main.go", linesAdded: 5, linesDeleted: 1, oldSize: -1, newSize: -1 }],
        })}
        repoStates={repoStates()}
      />
    ));

    expect(await screen.findByText("1f")).toBeInTheDocument();
    setRepoStates([
      {
        repository: 0,
        submodule: "",
        name: "repo",
        branch: "task-branch",
        ahead: 0,
        behind: 0,
        changedFiles: 3,
        linesAdded: 7,
        linesDeleted: 2,
        uncommittedFiles: 0,
        conflicts: 0,
      },
    ]);
    expect(await screen.findByText("3f")).toBeInTheDocument();
    expect(screen.queryByText("1f")).not.toBeInTheDocument();
  });

  it("shows the repository row without stats when no Git data arrived", () => {
    renderCard(() => <TaskCard {...props()} />);

    expect(screen.getByTestId("task-card-repo-state")).toHaveTextContent("task-branch");
    expect(screen.queryByRole("img")).not.toBeInTheDocument();
    expect(screen.queryByText(/changed file/)).not.toBeInTheDocument();
  });

  it("shows out of quota with the reset countdown until the server reports waiting", () => {
    const blocked = { blocked: true, window: "five_hour", resetsAt: new Date("2026-07-08T12:42:00Z") };
    const [task, setTask] = createSignal<Partial<TaskCardProps>>({ state: "out_of_quota", rateLimit: blocked });
    renderCard(() => <TaskCard {...props(task())} />);

    expect(screen.getByTestId("state-badge")).toHaveTextContent("out of quota");
    expect(screen.getByTestId("quota-countdown")).toHaveTextContent(/^resets in 42m$/);

    setTask({ state: "waiting", rateLimit: undefined });
    expect(screen.getByTestId("state-badge")).toHaveTextContent("waiting");
    expect(screen.queryByTestId("quota-countdown")).not.toBeInTheDocument();
  });

  it("opens quota recovery without selecting the task card", () => {
    const onClick = vi.fn();
    const onQuotaRecovery = vi.fn();
    renderCard(() => (
      <TaskCard
        {...props({
          state: "out_of_quota",
          rateLimit: {
            blocked: true,
            window: "5h",
            resetsAt: new Date("2026-07-08T12:42:00Z"),
          },
          onClick,
          onQuotaRecovery,
        })}
      />
    ));

    fireEvent.click(screen.getByRole("button", { name: "Continue in new agent" }));

    expect(onQuotaRecovery).toHaveBeenCalledOnce();
    expect(onClick).not.toHaveBeenCalled();
  });

  it("omits the token denominator until the context window is known", () => {
    const { unmount } = renderCard(() => (
      <TaskCard {...props({ activeInputTokens: 12_000, contextWindowLimit: 200_000 })} />
    ));
    expect(screen.getByTestId("task-card-tokens")).toHaveTextContent("12kt/200kt");
    unmount();

    renderCard(() => <TaskCard {...props({ activeInputTokens: 12_000, contextWindowLimit: 0 })} />);
    expect(screen.getByTestId("task-card-tokens")).toHaveTextContent("12kt");
    expect(screen.getByTestId("task-card-tokens")).not.toHaveTextContent("/");
  });

  it("uses the auto-compact threshold and lists both limits", () => {
    renderCard(() => (
      <TaskCard
        {...props({ activeInputTokens: 180_000, autoCompactTokenLimit: 244_800, contextWindowLimit: 400_000 })}
      />
    ));
    const tokens = screen.getByTestId("task-card-tokens");
    expect(tokens).toHaveTextContent("180kt/245kt");
    const trigger = tokens.parentElement;
    if (!trigger) throw new Error("Missing token tooltip trigger");
    fireEvent.mouseEnter(trigger);
    expect(
      screen.getByText(/^~180kt context\n245kt auto-compact\n400kt window\nTotal: .+ cached · .+ in · .+ out$/, {
        normalizer: (text) => text,
      }),
    ).toBeInTheDocument();
  });

  it("hides quota recovery when the task has no repository", () => {
    renderCard(() => (
      <TaskCard
        {...props({
          repos: undefined,
          state: "out_of_quota",
          rateLimit: {
            blocked: true,
            window: "5h",
            resetsAt: new Date("2026-07-08T12:42:00Z"),
          },
          onQuotaRecovery: vi.fn(),
        })}
      />
    ));

    expect(screen.queryByTestId("quota-recovery-card")).not.toBeInTheDocument();
  });

  it("renders errors as a clamped summary", () => {
    const error = "Error: failed to load extension from a very long runtime path";
    const { getByText } = renderCard(() => <TaskCard {...props({ error })} />);

    expect(getByText(error).className).toContain("errorSummary");
  });

  it("shows a failed turn while waiting and prefers the task error", () => {
    const turnError = "INVALID_ARGUMENT (code 400): Request contains an invalid argument.";
    const [error, setError] = createSignal<string>();
    const { getByText, queryByText } = renderCard(() => (
      <TaskCard {...props({ state: "waiting", turnError })} error={error()} />
    ));

    expect(getByText(turnError).className).toContain("errorSummary");
    setError("agent exited: exit status 3");
    expect(getByText("agent exited: exit status 3")).toBeInTheDocument();
    expect(queryByText(turnError)).not.toBeInTheDocument();
  });

  it("renders a clickable origin task without selecting the child", () => {
    const onClick = vi.fn();
    const { getByRole } = renderCard(() => <TaskCard {...props({ forkedFromTaskID: "3BL0EKDTO000", onClick })} />);

    const link = getByRole("link", { name: "3BL0EKDTO000" });
    expect(link).toHaveAttribute("href", "/task/@3BL0EKDTO000");
    fireEvent.click(link);
    expect(onClick).not.toHaveBeenCalled();
  });

  it("renders a clickable parent task without selecting the child", () => {
    const onClick = vi.fn();
    const { getByRole } = renderCard(() => <TaskCard {...props({ parentTaskID: "3BL0EKDTO001", onClick })} />);

    const link = getByRole("link", { name: "3BL0EKDTO001" });
    expect(link).toHaveAttribute("href", "/task/@3BL0EKDTO001");
    fireEvent.click(link);
    expect(onClick).not.toHaveBeenCalled();
  });

  it("shows a child origin once when it matches the fork source", () => {
    renderCard(() => <TaskCard {...props({ forkedFromTaskID: "parent", parentTaskID: "parent" })} />);

    expect(screen.getByText("child of")).toBeInTheDocument();
    expect(screen.queryByText("forked from")).not.toBeInTheDocument();
  });

  it("requires selection before exposing purge for a stopped task", () => {
    const onClick = vi.fn();
    const onPurge = vi.fn();
    const { container, unmount } = renderCard(() => (
      <TaskCard {...props({ state: "stopped", onClick, onPurge, onRevive: vi.fn() })} />
    ));
    const card = container.querySelector("[data-task-id='1']");
    if (!card) throw new Error("task card not rendered");

    expect(screen.queryByTestId("purge-task")).not.toBeInTheDocument();
    expect(screen.getByTestId("revive-task")).toBeInTheDocument();

    fireEvent.click(card);

    expect(onClick).toHaveBeenCalledOnce();
    expect(onPurge).not.toHaveBeenCalled();

    unmount();
    renderCard(() => <TaskCard {...props({ state: "stopped", selected: true, onPurge, onRevive: vi.fn() })} />);

    expect(screen.getByTestId("purge-task")).toBeInTheDocument();
    expect(screen.getByTestId("revive-task")).toBeInTheDocument();
  });

  for (const state of ["crashed", "stopped"] as const) {
    it(`revives an unselected ${state} task without selecting the card`, () => {
      const onClick = vi.fn();
      const onRevive = vi.fn();
      renderCard(() => <TaskCard {...props({ state, onClick, onRevive })} />);

      fireEvent.click(screen.getByRole("button", { name: "Revive" }));

      expect(onRevive).toHaveBeenCalledOnce();
      expect(onClick).not.toHaveBeenCalled();
    });
  }

  for (const key of ["{Enter}", " "]) {
    it(`revives with ${key} without selecting the card`, async () => {
      const user = userEvent.setup();
      const onClick = vi.fn();
      const onRevive = vi.fn();
      renderCard(() => <TaskCard {...props({ state: "stopped", onClick, onRevive })} />);
      screen.getByRole("button", { name: "Revive" }).focus();

      await user.keyboard(key);

      expect(onRevive).toHaveBeenCalledOnce();
      expect(onClick).not.toHaveBeenCalled();
    });
  }

  it("opens the task actions menu on right click", () => {
    const onClick = vi.fn();
    const onStop = vi.fn();
    const { container } = renderCard(() => (
      <TaskCard
        {...props({
          repos: [
            {
              name: "repo",
              branch: "task-branch",
              baseBranch: "main",
              forge: "github",
            },
          ],
          forgePR: 42,
          supportsCompact: true,
          onClick,
          onStop,
          onPurge: vi.fn(),
          onFork: vi.fn(),
        })}
      />
    ));
    const card = container.querySelector("[data-task-id='1']");
    if (!card) throw new Error("task card not rendered");

    fireEvent.contextMenu(card, { clientX: 20, clientY: 30 });

    expect(screen.getByRole("menu")).toBeInTheDocument();
    expect(screen.getByRole("menuitem", { name: "Push" })).toBeInTheDocument();
    expect(screen.getByRole("menuitem", { name: "Push to main" })).toBeInTheDocument();
    expect(screen.getByRole("menuitem", { name: "Stop" })).toBeInTheDocument();
    expect(screen.getByRole("menuitem", { name: "Purge" })).toBeInTheDocument();
    expect(screen.getByRole("menuitem", { name: "Clear context" })).toBeDisabled();
    expect(screen.getByRole("menuitem", { name: "Compact context" })).toBeDisabled();
    expect(screen.getByRole("menuitem", { name: "Fork" })).toBeInTheDocument();

    const stopButton = screen.getByRole("menuitem", { name: "Stop" });
    fireEvent.pointerDown(stopButton);
    expect(screen.getByRole("menu")).toBeInTheDocument();
    fireEvent.click(stopButton);

    expect(onStop).toHaveBeenCalledOnce();
    expect(onClick).not.toHaveBeenCalled();
  });

  it("moves through the context menu with the arrow keys and returns focus to the card", async () => {
    const user = userEvent.setup();
    const { container } = renderCard(() => <TaskCard {...props({ onStop: vi.fn(), onPurge: vi.fn() })} />);
    const card = container.querySelector<HTMLElement>("[data-task-id='1']");
    if (!card) throw new Error("task card not rendered");
    fireEvent.contextMenu(card, { clientX: 20, clientY: 30 });

    await user.keyboard("{ArrowDown}");
    expect(screen.getByRole("menuitem", { name: "Push" })).toHaveFocus();
    // The disabled items at the end are skipped.
    await user.keyboard("{ArrowUp}");
    expect(screen.getByRole("menuitem", { name: "Purge" })).toHaveFocus();

    await user.keyboard("{Escape}");
    expect(screen.queryByRole("menu")).not.toBeInTheDocument();
    expect(card).toHaveFocus();
  });

  for (const type of ["blur", "resize"]) {
    it(`returns focus to the card when a window ${type} closes its context menu`, () => {
      const { container } = renderCard(() => <TaskCard {...props()} />);
      const card = container.querySelector<HTMLElement>("[data-task-id='1']");
      if (!card) throw new Error("task card not rendered");
      fireEvent.contextMenu(card, { clientX: 20, clientY: 30 });
      expect(screen.getByRole("menu")).toHaveFocus();
      fireEvent(window, new Event(type));
      expect(screen.queryByRole("menu")).not.toBeInTheDocument();
      expect(card).toHaveFocus();
    });
  }

  it("clears the context of a waiting task from its menu", async () => {
    const user = userEvent.setup();
    const onClearContext = vi.fn();
    const { container } = renderCard(() => <TaskCard {...props({ state: "waiting", onClearContext })} />);
    const card = container.querySelector<HTMLElement>("[data-task-id='1']");
    if (!card) throw new Error("task card not rendered");
    fireEvent.contextMenu(card, { clientX: 20, clientY: 30 });
    await user.click(screen.getByRole("menuitem", { name: "Clear context" }));
    expect(onClearContext).toHaveBeenCalledOnce();
    expect(card).toHaveFocus();
  });

  it("offers purge while a task is stopping", () => {
    const onPurge = vi.fn();
    const { container } = renderCard(() => <TaskCard {...props({ state: "stopping", selected: true, onPurge })} />);
    fireEvent.click(screen.getByRole("button", { name: "Purge" }));
    expect(onPurge).toHaveBeenCalledOnce();

    const card = container.querySelector("[data-task-id='1']");
    if (!card) throw new Error("task card not rendered");
    fireEvent.contextMenu(card, { clientX: 20, clientY: 30 });
    fireEvent.click(screen.getByRole("menuitem", { name: "Purge" }));
    expect(onPurge).toHaveBeenCalledTimes(2);
  });

  it("offers stop again once a stop failed", () => {
    const onStop = vi.fn();
    const { unmount } = renderCard(() => (
      <TaskCard {...props({ state: "stopping", error: "failed to stop the task", onStop })} />
    ));
    expect(screen.getByText(/failed to stop the task/i)).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Stop" }));
    expect(onStop).toHaveBeenCalledOnce();
    unmount();

    renderCard(() => <TaskCard {...props({ state: "stopping", onStop })} />);
    expect(screen.queryByRole("button", { name: "Stop" })).not.toBeInTheDocument();
  });

  it("stops a failed task with a retained runtime", () => {
    const onStop = vi.fn();
    const { getByRole, unmount } = renderCard(() => <TaskCard {...props({ state: "failed", onStop })} />);
    fireEvent.click(getByRole("button", { name: "Stop" }));
    expect(onStop).toHaveBeenCalledOnce();
    unmount();

    renderCard(() => <TaskCard {...props({ state: "failed", runtime: undefined, onStop })} />);
    expect(screen.queryByRole("button", { name: "Stop" })).not.toBeInTheDocument();
  });

  it("stops once and never purges on a double-click", async () => {
    const user = userEvent.setup();
    const onStop = vi.fn();
    const onPurge = vi.fn();
    const { getByTestId } = renderCard(() => <TaskCard {...props({ state: "waiting", onStop, onPurge })} />);

    await user.dblClick(getByTestId("stop-task"));

    expect(onStop).toHaveBeenCalledOnce();
    expect(onPurge).not.toHaveBeenCalled();
  });

  it("shows the stop icon normally and the purge icon for the Shift modifier", () => {
    const { getByRole, getByTestId, queryByTestId, unmount } = renderCard(() => (
      <TaskCard {...props({ state: "waiting", onStop: vi.fn(), onPurge: vi.fn() })} />
    ));

    expect(getByRole("button", { name: "Stop" })).toBeInTheDocument();
    expect(getByTestId("stop-task-icon")).toBeInTheDocument();
    expect(queryByTestId("purge-task-icon")).not.toBeInTheDocument();
    unmount();

    renderCard(() => (
      <TaskCard
        {...props({
          state: "waiting",
          onStop: vi.fn(),
          onPurge: vi.fn(),
          purgeModifierActive: true,
        })}
      />
    ));

    expect(screen.getByRole("button", { name: "Purge" })).toBeInTheDocument();
    expect(screen.getByTestId("purge-task-icon")).toBeInTheDocument();
    expect(screen.queryByTestId("stop-task-icon")).not.toBeInTheDocument();
  });

  it("names the timeline entry of a push that the safety checks refused", async () => {
    vi.spyOn(api, "syncTask").mockResolvedValue({
      syncID: "s1",
      status: "blocked",
      safetyIssues: [
        { file: "key.env", kind: "secret", detail: "possible API key detected" },
        { file: "large.bin", kind: "large_binary", detail: "binary file is 600.0 KB" },
      ],
    });
    const onSyncError = vi.fn();
    const { container } = renderCard(() => <TaskCard {...props({ onSyncError })} />);
    const card = container.querySelector("[data-task-id='1']");
    if (!card) throw new Error("task card not rendered");
    fireEvent.contextMenu(card, { clientX: 20, clientY: 30 });
    await userEvent.setup().click(screen.getByRole("menuitem", { name: "Push" }));
    await waitFor(() =>
      expect(onSyncError).toHaveBeenCalledWith({
        text: "Could not sync. The safety checks flagged key.env: possible API key detected; large.bin: binary file is 600.0 KB.",
        details: null,
        syncID: "s1",
        refusal: {
          target: "branch",
          issues: [
            { file: "key.env", kind: "secret", detail: "possible API key detected" },
            { file: "large.bin", kind: "large_binary", detail: "binary file is 600.0 KB" },
          ],
        },
      }),
    );
  });

  it("says why a successful push did not get its pull request", async () => {
    vi.spyOn(api, "syncTask").mockResolvedValue({
      syncID: "s1",
      status: "synced",
      prError: {
        error: { code: "PULL_REQUEST_REJECTED", message: "the forge refused" },
        details: { reason: "No commits between main and caic-3" },
      },
    });
    const onSyncError = vi.fn();
    const { container } = renderCard(() => <TaskCard {...props({ onSyncError })} />);
    const card = container.querySelector("[data-task-id='1']");
    if (!card) throw new Error("task card not rendered");
    fireEvent.contextMenu(card, { clientX: 20, clientY: 30 });
    await userEvent.setup().click(screen.getByRole("menuitem", { name: "Push" }));
    await waitFor(() => expect(onSyncError).toHaveBeenCalledTimes(1));
    expect(onSyncError.mock.calls[0]?.[0]).toMatchObject({
      text: "Could not create the pull request. The Git host refused it: No commits between main and caic-3.",
      syncID: null,
    });
  });

  it("shows a failed menu sync on the card until dismissed, unless the open task shows it", async () => {
    vi.spyOn(api, "syncTask").mockRejectedValue(new APIError(502, "REMOTE_FAILED", undefined, null, "r1"));
    const onClick = vi.fn();
    const [actionError, setActionError] = createSignal<TaskActionError | null>(null);
    const [selected, setSelected] = createSignal(false);
    const { container } = renderCard(() => (
      <TaskCard
        {...props({ selected: selected() })}
        onClick={onClick}
        actionError={actionError()}
        onDismissError={() => setActionError(null)}
        onSyncError={setActionError}
      />
    ));
    const card = container.querySelector("[data-task-id='1']");
    if (!card) throw new Error("task card not rendered");
    fireEvent.contextMenu(card, { clientX: 20, clientY: 30 });
    await userEvent.setup().click(screen.getByRole("menuitem", { name: "Push" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Could not sync. The Git remote refused the request or could not be reached.",
    );
    setSelected(true);
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    setSelected(false);
    fireEvent.click(screen.getByText("Details"));
    expect(onClick).not.toHaveBeenCalled();
    fireEvent.click(screen.getByText(/^Could not sync/));
    expect(onClick).toHaveBeenCalledTimes(1);
    fireEvent.click(screen.getByRole("button", { name: "Dismiss error" }));
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(onClick).toHaveBeenCalledTimes(1);
  });
});
