// Tests TaskDetailHeader disk usage, repo/diff/performance links, loading indicator, and header layout elision.

import { beforeEach, describe, it } from "node:test";
import { expect, vi } from "@tests/expect";
import { Router } from "@solidjs/router";
import { taskRoutes } from "@tests/taskRoute";
import { fixtureHistoryResponse } from "@tests/history";
import { render, screen, waitFor, within } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import { createSignal, type ComponentProps } from "solid-js";

import type { HistoryActivity } from "@sdk/types.gen";
import type { AgentRun } from "../agentRuns";
import { api } from "../api";
import { TaskTimelineProvider } from "../TaskTimelineContext";
import { FakeEventSource } from "@tests/eventSource";
import TaskDetailHeader from "./TaskDetailHeader";

type TaskDetailHeaderProps = ComponentProps<typeof TaskDetailHeader>;

const pushedRepoStates = [
  {
    repository: 0,
    submodule: "",
    name: "my-repo",
    branch: "task-branch",
    ahead: 1,
    behind: 0,
    changedFiles: 2,
    linesAdded: 15,
    linesDeleted: 3,
    uncommittedFiles: 1,
    conflicts: 0,
  },
];

const baseProps: TaskDetailHeaderProps = {
  taskId: "abc",
  taskState: "running",
  isActive: true,
  cpuThrottled: false,
  repo: "my-repo",
  remoteURL: "https://github.com/org/my-repo",
  branch: "feature-branch",
  stoppedDiskUsedBytes: -1,
  now: Date.parse("2026-07-08T12:00:00Z"),
  repoStates: pushedRepoStates,
  agents: [],
  fullscreen: false,
  stopFailed: false,
  onStop: () => {},
  onPurge: () => {},
  onClose: () => {},
  onActionError: () => {},
};

beforeEach(() => {
  vi.spyOn(api, "historyEvents").mockImplementation(() => new FakeEventSource(""));
  vi.spyOn(api, "getTaskDiffIndex").mockResolvedValue({ repositories: [] });
  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => fixtureHistoryResponse(String(input), [], ""));
});

async function renderHeader(props?: Partial<TaskDetailHeaderProps>) {
  window.history.replaceState(null, "", "/task/@abc+test-task");
  const view = render(() => (
    <Router>
      {taskRoutes(() => (
        <TaskTimelineProvider taskId={baseProps.taskId}>
          <TaskDetailHeader {...baseProps} {...props} />
        </TaskTimelineProvider>
      ))}
    </Router>
  ));
  await waitFor(() => expect(screen.queryByRole("status", { name: "Loading history" })).not.toBeInTheDocument());
  return view;
}

describe("TaskDetailHeader", () => {
  it("hides unavailable disk usage for an old stopped task", async () => {
    await renderHeader({ taskState: "stopped", isActive: false });

    expect(screen.queryByText(/^Disk /)).not.toBeInTheDocument();
  });

  it("links a merge request on its own GitLab instance", async () => {
    await renderHeader({
      forge: "gitlab",
      remoteURL: "https://git.example.com/group/sub/app",
      forgeOwner: "group/sub",
      forgeRepo: "app",
      forgePR: 3,
    });

    expect(await screen.findByRole("link", { name: "MR #3" })).toHaveAttribute(
      "href",
      "https://git.example.com/group/sub/app/-/merge_requests/3",
    );
  });

  it("replaces the Diff link with a repository state marker", async () => {
    await renderHeader();

    expect(
      await screen.findByRole("link", {
        name: "my-repo: 2 changed files, 15 additions, 3 deletions, 1 uncommitted file, 1 commit ahead of upstream",
      }),
    ).toHaveAttribute("href", "/task/@abc+test-task/diff");
    expect(screen.queryByText("Diff")).not.toBeInTheDocument();
  });

  it("keeps the focused repository link while the agent changes files", async () => {
    const [states, setStates] = createSignal(pushedRepoStates);
    await renderHeader({
      get repoStates() {
        return states();
      },
    });
    const link = await screen.findByRole("link", { name: /^my-repo: 2 changed files/ });
    link.focus();
    setStates(pushedRepoStates.map((state) => ({ ...state, changedFiles: 3 })));
    const after = screen.getByRole("link", { name: /^my-repo: 3 changed files/ });
    expect(after === link).toBe(true);
    expect(document.activeElement === link).toBe(true);
  });

  it("links task performance to the Performance view", async () => {
    await renderHeader();

    expect(screen.getByRole("link", { name: "Task performance" })).toHaveAttribute("href", "/task/@abc+test-task/perf");
  });

  it("links to the subagent list, or straight to the only subagent", async () => {
    const run = (id: string): AgentRun => ({
      key: id,
      activity: { id, status: "completed", sectionID: "1", anchorAt: new Date(0) } as HistoryActivity,
      from: null,
      until: null,
    });
    const view = await renderHeader({ agents: [[run("a")], [run("b")]] });
    expect(screen.getByRole("link", { name: "Subagents: 2" })).toHaveAttribute("href", "/task/@abc+test-task/agents");
    view.unmount();
    await renderHeader({ agents: [[run("a")]] });
    expect(screen.getByRole("link", { name: "Subagents: 1" })).toHaveAttribute("href", "/task/@abc+test-task/agents/a");
  });

  it("shows the loading spinner in the header next to task performance while loading", async () => {
    let resolveHistory!: (value: Response) => void;
    const historyPromise = new Promise<Response>((resolve) => {
      resolveHistory = resolve;
    });
    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      if (String(input).endsWith("/manifest")) return historyPromise;
      return Promise.resolve(fixtureHistoryResponse(String(input), [], ""));
    });

    window.history.replaceState(null, "", "/task/@abc+test-task");
    render(() => (
      <Router>
        {taskRoutes(() => (
          <TaskTimelineProvider taskId="abc">
            <TaskDetailHeader
              {...baseProps}
              taskId="abc"
              cumulativeInputTokens={1000}
              cumulativeOutputTokens={500}
              costUSD={0.02}
            />
          </TaskTimelineProvider>
        ))}
      </Router>
    ));

    const header = screen.getByTestId("task-detail-header");
    const spinner = within(header).getByRole("status", { name: "Loading history" });
    expect(spinner).toBeInTheDocument();
    const stats = within(header).getByRole("link", { name: "Task performance" });
    expect(stats).toBeInTheDocument();
    expect(spinner.previousElementSibling).toBe(stats);

    resolveHistory(fixtureHistoryResponse("/manifest", [], ""));
    await waitFor(() => expect(screen.queryByRole("status", { name: "Loading history" })).not.toBeInTheDocument());
  });

  it("keeps header Git line totals when its capped title ellipsizes", async () => {
    const title = "OAuth security hardening and migration";
    await renderHeader({ title });

    const titleElement = screen.getByText(title);
    Object.defineProperties(titleElement, {
      clientWidth: { configurable: true, value: 160 },
      scrollWidth: { configurable: true, value: 320 },
    });
    window.dispatchEvent(new Event("resize"));
    await new Promise<void>((resolve) => requestAnimationFrame(() => resolve()));

    const link = await screen.findByRole("link", {
      name: /my-repo: 2 changed files/,
    });
    expect(link).not.toHaveAttribute("data-elide-diff-stats");
  });

  it("re-decides header Git line totals when a late item wraps the header", async () => {
    await renderHeader();

    const header = screen.getByTestId("task-detail-header-content");
    const link = await screen.findByRole("link", {
      name: /my-repo: 2 changed files/,
    });
    const layOut = (centers: number[]) => {
      Array.from(header.children).forEach((child, index) => {
        const center = centers[index] ?? centers[centers.length - 1] ?? 0;
        const height = 16;
        const top = center - height / 2;
        vi.spyOn(child, "getBoundingClientRect").mockReturnValue({
          bottom: top + height,
          height,
          left: 0,
          right: 10,
          toJSON: () => ({}),
          top,
          width: 10,
          x: 0,
          y: top,
        });
      });
    };

    // Everything shares one flex line, so the raw totals stay.
    layOut(Array.from(header.children).map(() => 40));
    header.append(document.createElement("span"));
    await waitFor(() => expect(link).not.toHaveAttribute("data-elide-diff-stats"));

    // A header item that arrives later occupies a second line.
    layOut(Array.from(header.children).map((_, index) => (index === 0 ? 40 : 60)));
    header.append(document.createElement("span"));
    await waitFor(() => expect(link).toHaveAttribute("data-elide-diff-stats", ""));
  });

  it("keeps header Git line totals on one center-aligned flex line", async () => {
    await renderHeader();

    const header = screen.getByTestId("task-detail-header-content");
    Array.from(header.children).forEach((child, index) => {
      const height = 16 + index * 2;
      const top = 40 - height / 2;
      vi.spyOn(child, "getBoundingClientRect").mockReturnValue({
        bottom: top + height,
        height,
        left: 0,
        right: 0,
        toJSON: () => ({}),
        top,
        width: 0,
        x: 0,
        y: top,
      });
    });
    window.dispatchEvent(new Event("resize"));

    const link = await screen.findByRole("link", {
      name: /my-repo: 2 changed files/,
    });
    await waitFor(() => expect(link).not.toHaveAttribute("data-elide-diff-stats"));
  });

  it("repository state diff link href ends with /diff", async () => {
    await renderHeader();
    const link = await screen.findByRole("link", {
      name: /my-repo: 2 changed files/,
    });
    expect(link).toHaveAttribute("href", "/task/@abc+test-task/diff");
  });

  it("clicking a repository state marker navigates to the diff", async () => {
    const user = userEvent.setup();
    await renderHeader();
    await user.click(await screen.findByRole("link", { name: /my-repo: 2 changed files/ }));
    await waitFor(() => expect(window.location.pathname).toBe("/task/@abc+test-task/diff"));
  });
});
