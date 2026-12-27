// Tests task-list repository ordering, compact purged disclosures, selection visibility, and navigation.

import { afterEach, beforeEach, describe, it } from "node:test";
import { fireEvent, render, waitFor } from "@solidjs/testing-library";
import { createSignal, type JSX } from "solid-js";
import { MemoryRouter, Route } from "@solidjs/router";
import { expect, vi } from "@tests/expect";

import type { EventStats, Task } from "@sdk/types.gen";

import { deferFocus } from "../deferFocus";

import TaskList, { type TaskListProps } from "./TaskList";
import styles from "./TaskList.module.css";
import levelStyles from "./TaskResourceIndicator.module.css";

function task(id: string): Task {
  return {
    id,
    pendingInput: null,
    initialPrompt: "Do work",
    title: "Do work",
    state: "running",
    stateUpdatedAt: new Date("2026-09-03T00:00:00Z"),
    costUSD: 0,
    costKnown: false,
    costComplete: false,
    duration: 0,
    numTurns: 0,
    cumulativeInputTokens: 0,
    cumulativeOutputTokens: 0,
    cumulativeCacheCreationInputTokens: 0,
    cumulativeCacheReadInputTokens: 0,
    activeInputTokens: 0,
    activeCacheReadTokens: 0,
    stoppedDiskUsedBytes: -1,
    contextWindowLimit: 0,
    autoCompactTokenLimit: 0,
    harness: "claude",
    runtime: { id: "runtime" },
  };
}

function taskListProps(tasks: Task[]): Omit<TaskListProps, "selectedId"> {
  return {
    tasks: () => tasks,
    tasksLoading: () => false,
    settledLoading: () => false,
    repos: () => [],
    usage: () => null,
    serverHealth: () => null,
    connected: () => true,
    sidebarOpen: () => true,
    setSidebarOpen: () => undefined,
    now: () => Date.now(),
    onSelect: () => undefined,
    onLeave: () => undefined,
    onStop: () => undefined,
    onPurge: () => undefined,
    onRevive: () => undefined,
    onFork: () => undefined,
    onQuotaRecovery: () => undefined,
    actionError: () => null,
    onActionError: () => undefined,
    onDismissError: () => undefined,
    onSyncError: () => undefined,
    fixCIError: () => "",
    supportsCompact: () => false,
    harnessLogoUrl: () => undefined,
    actionPending: () => false,
    autoFixCI: () => false,
    autoFixPR: () => false,
    voiceConnected: () => false,
    getTaskNumber: () => undefined,
  };
}

function renderList(component: () => JSX.Element) {
  return render(() => (
    <MemoryRouter>
      <Route path="*" component={component} />
    </MemoryRouter>
  ));
}

describe("TaskList", () => {
  const scrollIntoView = vi.fn();
  const originalScrollIntoView = HTMLElement.prototype.scrollIntoView;
  // TaskList and the real TaskCard each create a ResizeObserver; capture every callback.
  const resizeCallbacks: ResizeObserverCallback[] = [];

  beforeEach(() => {
    vi.stubGlobal(
      "ResizeObserver",
      class ResizeObserverMock {
        constructor(callback: ResizeObserverCallback) {
          resizeCallbacks.push(callback);
        }

        observe() {}
        unobserve() {}
        disconnect() {}
      },
    );
    vi.stubGlobal("requestAnimationFrame", (callback: FrameRequestCallback) => {
      callback(0);
      return 0;
    });
    vi.stubGlobal("cancelAnimationFrame", () => undefined);
    Object.defineProperty(HTMLElement.prototype, "scrollIntoView", {
      configurable: true,
      value: scrollIntoView,
    });
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    if (originalScrollIntoView) {
      Object.defineProperty(HTMLElement.prototype, "scrollIntoView", {
        configurable: true,
        value: originalScrollIntoView,
      });
    } else {
      Reflect.deleteProperty(HTMLElement.prototype, "scrollIntoView");
    }
    scrollIntoView.mockReset();
  });

  it("colors the tasks that drive host CPU or memory pressure", () => {
    const now = Date.parse("2026-09-03T00:00:00Z");
    const usage = (cpuPerc: number, memUsed: number): EventStats => ({
      ts: now,
      cpuPerc,
      cpuCeiling: 16,
      cpuQuota: 0,
      runtimeCPUs: 16,
      memUsed,
      memLimit: 10_000,
      memPerc: 0,
      netRx: 0,
      netTx: 0,
      blockRead: 0,
      blockWrite: 0,
      diskUsed: -1,
    });
    const tasks = [
      { ...task("busy"), resourceUsage: usage(200, 100) },
      { ...task("idle"), resourceUsage: usage(20, 1000) },
    ];
    const [cpuLevel, setCPULevel] = createSignal<"high" | "normal">("high");
    const { container } = renderList(() => (
      <TaskList
        {...taskListProps(tasks)}
        now={() => now}
        serverHealth={() => ({
          cpuPerc: 760,
          cpuCount: 8,
          memUsed: 85,
          memTotal: 100,
          cpuLevel: cpuLevel(),
          memLevel: "warning",
          cpuHigh: true,
          memHigh: true,
        })}
        selectedId={null}
      />
    ));
    const level = (id: string, resource: "cpu" | "memory") =>
      container.querySelector(`[data-task-id="${id}"] [data-testid="task-${resource}-level"]`);
    // Each task uses at most 12.5% of its container. The idle runner-up uses
    // under 5% of host CPU; the busy runner-up uses over 5% of host memory.
    expect(level("busy", "cpu")).toHaveClass(levelStyles.high);
    expect(level("idle", "cpu")).toHaveClass(levelStyles.normal);
    expect(level("busy", "memory")).toHaveClass(levelStyles.warning);
    expect(level("idle", "memory")).toHaveClass(levelStyles.warning);
    setCPULevel("normal");
    expect(level("busy", "cpu")).toHaveClass(levelStyles.normal);
  });

  it("keeps the focused collapse control as tasks arrive and the first repository changes", () => {
    const [tasks, setTasks] = createSignal<Task[]>([]);
    const setSidebarOpen = vi.fn();
    const { getByRole } = renderList(() => (
      <TaskList {...taskListProps([])} tasks={tasks} selectedId="1" setSidebarOpen={setSidebarOpen} />
    ));
    const collapse = getByRole("button", { name: "Collapse sidebar" });
    collapse.focus();
    const running = { ...task("1"), repos: [{ name: "beta", branch: "work" }] };
    setTasks([running]);
    expect(collapse).toHaveFocus();
    setTasks([running, { ...task("2"), repos: [{ name: "alpha", branch: "work" }] }]);
    expect(collapse).toHaveFocus();
    fireEvent.click(collapse);
    expect(setSidebarOpen).toHaveBeenCalledWith(false);
  });

  it("puts repositories with active tasks first, with natural ordering within each tier", () => {
    const inactive: Task["state"][] = ["stopped", "stopping", "crashed", "purged", "purging", "failed"];
    const tasks: Task[] = inactive.map((state, index) => ({
      ...task(String(index + 1)),
      state,
      repos: [{ name: `repo${index + 1}`, branch: "work" }],
    }));
    tasks.push(
      { ...task("7"), repos: [{ name: "repo10", branch: "work" }] },
      { ...task("8"), state: "waiting", repos: [{ name: "repo8", branch: "work" }] },
      { ...task("9"), state: "stopped", repos: [{ name: "repo8", branch: "old" }] },
      task("A"),
    );
    const { container } = renderList(() => <TaskList {...taskListProps(tasks)} selectedId={null} />);

    expect(Array.from(container.querySelectorAll(`.${styles.repoGroupHeader}`), (el) => el.textContent)).toEqual([
      "repo8",
      "repo10",
      "repo1",
      "repo2",
      "repo3",
      "repo4 (1)",
      "repo5 (1)",
      "repo6 (1)",
      "Other",
    ]);
  });

  it("uses the repo name to disclose purged-only tasks, including Other", () => {
    const tasks: Task[] = [
      { ...task("1"), state: "purged", repos: [{ name: "archive", branch: "work" }] },
      { ...task("2"), state: "failed", repos: [{ name: "archive", branch: "work" }] },
      { ...task("3"), state: "purged" },
    ];
    const { container, getByRole, queryByRole } = renderList(() => (
      <TaskList {...taskListProps(tasks)} selectedId={null} />
    ));
    const disclosure = getByRole("button", { name: "archive: Purged (2)" });
    expect(disclosure).toHaveTextContent("archive (2)");
    expect(disclosure).toHaveAttribute("aria-expanded", "false");
    expect(queryByRole("button", { name: /^Purged/ })).toBeNull();
    expect(container.querySelector("[data-task-id='1']")).toBeNull();

    fireEvent.click(disclosure);
    expect(disclosure).toHaveAttribute("aria-expanded", "true");
    expect(container.querySelector("[data-task-id='1']")).toBeTruthy();
    expect(container.querySelector("[data-task-id='2']")).toBeTruthy();

    fireEvent.click(disclosure);
    expect(disclosure).toHaveAttribute("aria-expanded", "false");
    expect(container.querySelector("[data-task-id='1']")).toBeNull();
    fireEvent.click(getByRole("button", { name: "Other: Purged (1)" }));
    expect(container.querySelector("[data-task-id='3']")).toBeTruthy();
  });

  it("preserves separate purged rows for running or stopped repos and expands selected purged tasks", () => {
    const tasks: Task[] = [
      { ...task("1"), repos: [{ name: "running", branch: "work" }] },
      { ...task("2"), state: "purged", repos: [{ name: "running", branch: "work" }] },
      { ...task("3"), state: "stopped", repos: [{ name: "stopped", branch: "work" }] },
      { ...task("4"), state: "purged", repos: [{ name: "stopped", branch: "work" }] },
      { ...task("5"), state: "purged", repos: [{ name: "archive", branch: "work" }] },
    ];
    const { container, getAllByRole, getByRole } = renderList(() => (
      <TaskList {...taskListProps(tasks)} selectedId="5" />
    ));
    expect(getAllByRole("button", { name: "Purged (1)" })).toHaveLength(2);
    expect(getByRole("button", { name: "Stopped (1)" })).toBeTruthy();
    expect(getByRole("button", { name: "archive: Purged (1)" })).toHaveAttribute("aria-expanded", "true");
    expect(container.querySelector("[data-task-id='5']")).toBeTruthy();
  });

  it("lists stopped tasks newest state change first and breaks same-second ties by ID", () => {
    const at = (time: string) => new Date(`2026-09-03T00:00:${time}Z`);
    const repos = [{ name: "work", branch: "work" }];
    const tasks: Task[] = [
      { ...task("8"), state: "stopped", stateUpdatedAt: at("01"), repos },
      { ...task("9"), state: "stopped", stateUpdatedAt: at("01"), repos },
      { ...task("A"), state: "stopped", stateUpdatedAt: at("00"), repos },
      { ...task("7"), state: "stopped", stateUpdatedAt: at("02"), repos },
    ];
    const { container, getByRole } = renderList(() => <TaskList {...taskListProps(tasks)} selectedId={null} />);
    fireEvent.click(getByRole("button", { name: "Stopped (4)" }));
    const order = [...container.querySelectorAll("[data-task-id]")].map((card) => card.getAttribute("data-task-id"));
    expect(order).toEqual(["7", "9", "8", "A"]);
  });

  it("keeps stopped tasks collapsed as they load and expands them when a listed task stops", () => {
    const repos = [{ name: "work", branch: "work" }];
    const running = { ...task("1"), repos };
    const stopped: Task = { ...task("2"), state: "stopped", repos };
    const restored: Task = { ...task("3"), state: "stopped", repos };
    const [tasks, setTasks] = createSignal<Task[]>([]);
    const { getByRole } = renderList(() => <TaskList {...taskListProps([])} tasks={tasks} selectedId={null} />);

    setTasks([running, stopped]);
    expect(getByRole("button", { name: "Stopped (1)" })).toHaveAttribute("aria-expanded", "false");
    // The server lists more stopped tasks while it restores them.
    setTasks([running, stopped, restored]);
    expect(getByRole("button", { name: "Stopped (2)" })).toHaveAttribute("aria-expanded", "false");

    setTasks([{ ...running, state: "stopping" }, stopped, restored]);
    expect(getByRole("button", { name: "Stopped (3)" })).toHaveAttribute("aria-expanded", "true");
  });

  for (const [state, name] of [
    ["stopped", "Stopped (1)"],
    ["purged", "Purged (1)"],
  ] as const) {
    it(`leaves the open ${state} task when its section collapses`, () => {
      const repos = [{ name: "work", branch: "work" }];
      const tasks: Task[] = [
        { ...task("1"), repos },
        { ...task("2"), state, repos },
      ];
      const [selectedId, setSelectedId] = createSignal("2");
      const onLeave = vi.fn(() => setSelectedId("1"));
      const { container, getByRole } = renderList(() => (
        <TaskList {...taskListProps(tasks)} selectedId={selectedId()} onLeave={onLeave} />
      ));
      const disclosure = getByRole("button", { name });
      expect(disclosure).toHaveAttribute("aria-expanded", "true");

      fireEvent.click(disclosure);
      expect(onLeave).toHaveBeenCalledWith("2");
      expect(disclosure).toHaveAttribute("aria-expanded", "false");
      expect(container.querySelector("[data-task-id='2']")).toBeNull();

      // Without the open task, the section toggles in place.
      fireEvent.click(disclosure);
      fireEvent.click(disclosure);
      expect(disclosure).toHaveAttribute("aria-expanded", "false");
      expect(onLeave).toHaveBeenCalledTimes(1);
    });
  }

  it("distinguishes a reported zero from unknown cost across task updates", () => {
    const [tasks, setTasks] = createSignal([{ ...task("1"), costKnown: true, costComplete: true }, task("2")]);
    const { container } = renderList(() => <TaskList {...taskListProps([])} tasks={tasks} selectedId={null} />);
    const first = container.querySelector('[data-task-id="1"]');
    const second = container.querySelector('[data-task-id="2"]');
    expect(first?.querySelector('[data-testid="task-card-cost"]')).toHaveTextContent("$0.00");
    expect(second?.querySelector('[data-testid="task-card-cost"]')).toBeNull();
    setTasks([task("1"), { ...task("2"), costKnown: true, costComplete: true }]);
    expect(first?.querySelector('[data-testid="task-card-cost"]')).toBeNull();
    expect(second?.querySelector('[data-testid="task-card-cost"]')).toHaveTextContent("$0.00");
  });

  it("reorders repositories when their last active task stops or revives without replacing other cards", () => {
    const running = { ...task("1"), repos: [{ name: "repo2", branch: "work" }] };
    const other = { ...task("2"), repos: [{ name: "repo10", branch: "work" }] };
    let updateTasks: (tasks: Task[]) => void = () => undefined;
    const { container } = renderList(() => {
      const [tasks, setTasks] = createSignal([running, other]);
      updateTasks = setTasks;
      return <TaskList {...taskListProps([])} tasks={tasks} selectedId="2" />;
    });
    const repoOrder = () =>
      Array.from(container.querySelectorAll(`.${styles.repoGroupHeader}`), (el) => el.textContent);
    const card = container.querySelector<HTMLElement>("[data-task-id='2']");
    if (!card) throw new Error("task card not rendered");
    card.focus();
    expect(repoOrder()).toEqual(["repo2", "repo10"]);

    updateTasks([{ ...running, state: "stopped" }, other]);

    expect(repoOrder()).toEqual(["repo10", "repo2"]);
    expect(container.querySelector("[data-task-id='2']")).toBe(card);
    expect(card).toHaveFocus();

    updateTasks([running, other]);

    expect(repoOrder()).toEqual(["repo2", "repo10"]);
    expect(container.querySelector("[data-task-id='2']")).toBe(card);
    expect(card).toHaveFocus();
  });

  describe("focus lost to a live update", () => {
    function renderFocusedList() {
      const frames: FrameRequestCallback[] = [];
      vi.stubGlobal("requestAnimationFrame", (callback: FrameRequestCallback) => frames.push(callback));
      const tasks = [task("1"), task("2")];
      let updateTasks: (tasks: Task[]) => void = () => undefined;
      const { container } = renderList(() => {
        const [current, setCurrent] = createSignal(tasks);
        updateTasks = setCurrent;
        return <TaskList {...taskListProps([])} tasks={current} selectedId="1" />;
      });
      const card = (id: string) => {
        const el = container.querySelector<HTMLElement>(`[data-task-id='${id}']`);
        if (!el) throw new Error(`task card ${id} not rendered`);
        return el;
      };
      const flushFrames = () => {
        for (const callback of frames.splice(0)) callback(0);
      };
      card("1").focus();
      flushFrames();
      // The live update schedules the restore frame; the focused card then loses focus.
      const loseFocus = () => {
        updateTasks([{ ...task("1"), state: "stopping" }, task("2")]);
        card("1").blur();
        expect(document.activeElement).toBe(document.body);
      };
      return { card, flushFrames, loseFocus };
    }

    it("returns focus to the task's card", () => {
      const { card, flushFrames, loseFocus } = renderFocusedList();

      loseFocus();
      flushFrames();

      expect(card("1")).toHaveFocus();
    });

    it("yields to a pending focus transition scheduled after the update", () => {
      const { card, flushFrames, loseFocus } = renderFocusedList();

      loseFocus();
      deferFocus(() => card("2"));
      flushFrames();

      expect(card("2")).toHaveFocus();
    });
  });

  it("scrolls the summary bar to a newly selected task", async () => {
    let selectTask: (id: string) => void = () => undefined;
    const tasks = [task("1"), task("2")];

    renderList(() => {
      const [selectedId, setSelectedId] = createSignal("1");
      selectTask = setSelectedId;
      return <TaskList {...taskListProps(tasks)} selectedId={selectedId()} />;
    });

    await waitFor(() => expect(scrollIntoView).toHaveBeenCalled());
    scrollIntoView.mockClear();

    selectTask("2");

    await waitFor(() => expect(scrollIntoView).toHaveBeenCalledWith({ block: "nearest", inline: "nearest" }));
    expect(scrollIntoView.mock.contexts.at(-1)).toBe(document.querySelector("[data-task-id='2']"));
  });

  it("scrolls to a selected task that arrives after the selection", () => {
    const [tasks, setTasks] = createSignal([task("1")]);
    renderList(() => <TaskList {...taskListProps([])} tasks={tasks} selectedId="2" />);
    expect(scrollIntoView).not.toHaveBeenCalled();

    setTasks([task("1"), task("2")]);
    expect(scrollIntoView).toHaveBeenCalledWith({ block: "nearest", inline: "nearest" });
    expect(scrollIntoView.mock.contexts.at(-1)).toBe(document.querySelector("[data-task-id='2']"));
    scrollIntoView.mockClear();

    // Later updates must not pull a list the user scrolled back to the selection.
    setTasks([task("1"), { ...task("2"), state: "waiting" }, task("3")]);
    expect(scrollIntoView).not.toHaveBeenCalled();
  });

  it("keeps the selected task visible when the open sidebar resizes", async () => {
    renderList(() => <TaskList {...taskListProps([task("1"), task("2")])} selectedId="2" />);

    await waitFor(() => expect(scrollIntoView).toHaveBeenCalled());
    scrollIntoView.mockClear();

    resizeCallbacks.forEach((callback) => callback([], {} as ResizeObserver));

    expect(scrollIntoView).toHaveBeenCalledWith({ block: "nearest", inline: "nearest" });
    expect(scrollIntoView.mock.contexts.at(-1)).toBe(document.querySelector("[data-task-id='2']"));
  });

  it("preserves task card DOM identity across live task updates and insertions", () => {
    let updateTasks: (tasks: Task[]) => void = () => undefined;
    renderList(() => {
      const [tasks, setTasks] = createSignal([task("1")]);
      updateTasks = setTasks;
      return <TaskList {...taskListProps([])} tasks={tasks} selectedId="1" />;
    });
    const card = document.querySelector("[data-task-id='1']");
    if (!card) throw new Error("task card not rendered");

    updateTasks([{ ...task("1"), duration: 1 }]);

    expect(document.querySelector("[data-task-id='1']")).toBe(card);

    updateTasks([task("1"), task("2")]);

    expect(document.querySelector("[data-task-id='1']")).toBe(card);
  });

  it("previews purge while Shift is held, including in an editing control", () => {
    const { getByTestId } = renderList(() => (
      <>
        <textarea data-testid="editor" />
        <TaskList {...taskListProps([task("1")])} selectedId="1" />
      </>
    ));
    const card = document.querySelector("[data-task-id='1']");
    if (!card) throw new Error("task card not rendered");

    fireEvent.keyDown(document.body, { key: "Shift" });
    expect(card.querySelector("[data-testid='stop-task-icon']")).toBeNull();
    expect(card.querySelector("[data-testid='purge-task-icon']")).toBeTruthy();
    fireEvent.keyUp(document.body, { key: "Shift" });
    expect(card.querySelector("[data-testid='purge-task-icon']")).toBeNull();

    const editor = getByTestId("editor");
    editor.focus();
    fireEvent.keyDown(editor, { key: "Shift" });
    expect(card.querySelector("[data-testid='purge-task-icon']")).toBeTruthy();
  });
});
