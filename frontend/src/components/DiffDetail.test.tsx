// Tests for DiffDetail repository status rendering and diff parsing utilities.

import { defined } from "@tests/history";
import assert from "node:assert/strict";
import type { JSX } from "solid-js";
import { beforeEach, describe, it } from "node:test";
import { fireEvent, render, screen, waitFor, within } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import { expect, vi } from "@tests/expect";

import type { FileDiffResp, TaskDiffIndexResp } from "@sdk/types.gen";

import { Route, Router } from "@solidjs/router";

import { api } from "../api";
import { annotateDiffLines, extractDiffPath, splitDiff } from "./diffLines";
import DiffDetail, { elidePathAtBoundary } from "./DiffDetail";
import { taskDiffCache } from "../diffCache";
import styles from "./DiffDetail.module.css";

const getTaskDiffIndexMock = vi.spyOn(api, "getTaskDiffIndex");
const getTaskRangeDiffMock = vi.spyOn(api, "getTaskRangeDiff");
const getTaskFileDiffMock = vi.spyOn(api, "getTaskFileDiff");

function renderWithRouter(ui: () => JSX.Element) {
  window.history.replaceState({}, "", "/?mode=history");
  return render(() => (
    <Router>
      <Route path="/*" component={ui} />
    </Router>
  ));
}

describe("DiffDetail", () => {
  beforeEach(() => {
    getTaskDiffIndexMock.mockReset();
    getTaskFileDiffMock.mockReset();
    getTaskRangeDiffMock.mockReset();
    taskDiffCache.evictTask("task-1");
  });

  it("defaults to each combined file once and loads only the selected aggregate patch", async () => {
    const index = diffIndexFixture();
    const repo = defined(defined(index.repositories)[0]);
    repo.files = [
      { path: "working.go", originalPath: "old.go", linesAdded: 2, linesDeleted: 1, oldSize: -1, newSize: -1 },
    ];
    getTaskDiffIndexMock.mockResolvedValueOnce(index);
    getTaskRangeDiffMock.mockResolvedValueOnce({ diff: "@@ -1 +1 @@\n-old\n+combined" });
    window.history.replaceState({}, "", "/");
    render(() => (
      <Router>
        <Route path="/*" component={() => <DiffDetail taskId="task-1" taskPath="/task/task-1" />} />
      </Router>
    ));
    const row = await screen.findByRole("button", { name: "old.go → working.go" });
    expect(screen.queryByText("Commit subject")).not.toBeInTheDocument();
    expect(getTaskRangeDiffMock).not.toHaveBeenCalled();
    await userEvent.setup().click(row);
    expect(await screen.findByText("+combined")).toBeInTheDocument();
    expect(getTaskRangeDiffMock).toHaveBeenCalledExactlyOnceWith(
      "task-1",
      "0",
      "",
      "",
      repo.diffBase,
      "working.go",
      "old.go",
    );
    expect(getTaskFileDiffMock).not.toHaveBeenCalled();
    expect(new URLSearchParams(window.location.search).get("file")).toBe("working.go");
  });

  it("renders the index before an expanded patch resolves", async () => {
    let resolvePatch: (response: FileDiffResp) => void = () => undefined;
    const patch = new Promise<FileDiffResp>((resolve) => {
      resolvePatch = resolve;
    });
    getTaskDiffIndexMock.mockResolvedValueOnce(diffIndexFixture());
    getTaskFileDiffMock.mockReturnValueOnce(patch);

    renderWithRouter(() => <DiffDetail taskId="task-1" taskPath="/task/task-1" />);

    expect(await screen.findByText("Commits ahead (1)")).toBeInTheDocument();
    const row = screen.getByRole("button", { name: "committed.go" });
    expect(getTaskFileDiffMock).not.toHaveBeenCalled();

    await userEvent.setup().click(row);

    expect(screen.getByRole("status")).toHaveTextContent("Loading file diff...");
    expect(screen.getByRole("status")).toHaveAttribute("aria-live", "polite");
    expect(screen.getByText("Commit subject")).toBeInTheDocument();
    expect(getTaskFileDiffMock).toHaveBeenCalledWith(
      "task-1",
      "0",
      "",
      "",
      "1234567890abcdef1234567890abcdef12345678",
      "committed.go",
      "",
    );
    resolvePatch({ diff: "@@ -1 +1 @@\n-old\n+new" });
    expect(await screen.findByText("+new")).toBeInTheDocument();
  });

  it("requests only the selector for the expanded row", async () => {
    getTaskDiffIndexMock.mockResolvedValueOnce(diffIndexFixture());
    getTaskFileDiffMock.mockResolvedValueOnce({
      diff: "@@ -1 +1 @@\n-old\n+new",
    });

    renderWithRouter(() => <DiffDetail taskId="task-1" taskPath="/task/task-1" />);
    const row = await screen.findByRole("button", {
      name: "old.go → working.go",
    });
    await userEvent.setup().click(row);

    expect(await screen.findByText("+new")).toBeInTheDocument();
    expect(getTaskFileDiffMock).toHaveBeenCalledTimes(1);
    expect(getTaskFileDiffMock).toHaveBeenCalledWith("task-1", "0", "", "", "", "working.go", "old.go");
  });

  it("groups missing upstream commits separately and loads their patches on demand", async () => {
    const user = userEvent.setup();
    const index = diffIndexFixture();
    assert.ok(defined(defined(index.repositories)[0]) !== undefined);
    defined(defined(index.repositories)[0]).behind = 1;
    defined(defined(index.repositories)[0]).commits?.push({
      sha: "abcdef1234567890abcdef1234567890abcdef12",
      subject: "Missing upstream change",
      authoredDate: "2026-09-16",
      behind: true,
      stat: [{ path: "upstream.go", linesAdded: 1, linesDeleted: 0, oldSize: -1, newSize: -1 }],
    });
    getTaskDiffIndexMock.mockResolvedValueOnce(index);
    getTaskFileDiffMock.mockResolvedValueOnce({ diff: "@@ -0,0 +1 @@\n+upstream change" });

    renderWithRouter(() => <DiffDetail taskId="task-1" taskPath="/task/task-1" />);
    expect(await screen.findByRole("heading", { name: "Commits ahead (1)" })).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Commits behind (1)" })).toBeInTheDocument();
    expect(screen.getByText("Missing upstream change")).toBeInTheDocument();
    expect(getTaskFileDiffMock).not.toHaveBeenCalled();

    const row = screen.getByRole("button", { name: "upstream.go" });
    row.focus();
    await user.keyboard("{Enter}");
    expect(await screen.findByText("+upstream change")).toBeInTheDocument();
    expect(getTaskFileDiffMock).toHaveBeenCalledWith(
      "task-1",
      "0",
      "",
      "",
      "abcdef1234567890abcdef1234567890abcdef12",
      "upstream.go",
      "",
    );
  });

  it("selects a file from the second repository by index", async () => {
    const index = diffIndexFixture();
    defined(index.repositories).push({
      repository: 1,
      submodule: "",
      files: [],
      diffBase: "0123456789abcdef0123456789abcdef01234567",
      diffBaseKind: "merge-base",
      name: "tools",
      branch: "feature",
      ahead: 0,
      behind: 0,
      commits: [],
      uncommitted: [
        {
          path: "second.go",
          worktreeStatus: "M",
          linesAdded: 2,
          linesDeleted: 0,
          oldSize: -1,
          newSize: -1,
        },
      ],
    });
    getTaskDiffIndexMock.mockResolvedValueOnce(index);
    getTaskFileDiffMock.mockResolvedValueOnce({
      diff: "@@ -0,0 +1 @@\n+second",
    });

    renderWithRouter(() => <DiffDetail taskId="task-1" taskPath="/task/task-1" />);
    await waitFor(() => expect(screen.getByRole("combobox", { name: "Diff repository" })).toHaveValue("caic"));
    fireEvent.change(screen.getByRole("combobox", { name: "Diff repository" }), { target: { value: "tools" } });
    await userEvent.setup().click(await screen.findByRole("button", { name: "second.go" }));

    expect(await screen.findByText("+second")).toBeInTheDocument();
    expect(getTaskFileDiffMock).toHaveBeenCalledWith("task-1", "1", "", "", "", "second.go", "");
  });

  it("lists the starting repository, the others by name with their submodules, then unmapped ones", async () => {
    const index = diffIndexFixture();
    const root = defined(defined(index.repositories)[0]);
    defined(index.repositories).push(
      { ...root, repository: 1, name: "zlib" },
      { ...root, repository: 2, name: "app" },
      { ...root, repository: 2, submodule: "vendor", name: "app/vendor" },
      { ...root, repository: 3, name: "app-tools" },
      { ...root, repository: -1, containerPath: "/home/user/src/parser", name: "/home/user/src/parser" },
    );
    getTaskDiffIndexMock.mockResolvedValueOnce(index);

    renderWithRouter(() => <DiffDetail taskId="task-1" taskPath="/task/task-1" />);

    const picker = await screen.findByRole("combobox", { name: "Diff repository" });
    expect(picker).toHaveValue("caic");
    const names = within(picker)
      .getAllByRole<HTMLOptionElement>("option")
      .map((option) => option.value);
    expect(names.filter((name) => !name.startsWith("app"))).toEqual(["caic", "zlib", "/home/user/src/parser"]);
    expect(names.indexOf("app/vendor")).toBe(names.indexOf("app") + 1);
    expect(names.indexOf("zlib")).toBe(4);
  });

  it("selects an unmapped repository by container path and confines its failure to its own section", async () => {
    const index = diffIndexFixture();
    const root = defined(defined(index.repositories)[0]);
    const clone = {
      ...root,
      repository: -1,
      containerPath: "/home/user/src/parser",
      name: "/home/user/src/parser",
      upstream: "origin/main",
    };
    const broken = {
      ...clone,
      containerPath: "/home/user/src/broken",
      name: "/home/user/src/broken",
      error: "failed to read the repository status",
      files: [],
      commits: [],
      uncommitted: [],
    };
    defined(index.repositories).push(clone, broken);
    getTaskDiffIndexMock.mockResolvedValueOnce(index);
    getTaskFileDiffMock.mockResolvedValueOnce({ diff: "@@ -0,0 +1 @@\n+clone content" });
    renderWithRouter(() => <DiffDetail taskId="task-1" taskPath="/task/task-1" />);
    const picker = await screen.findByRole("combobox", { name: "Diff repository" });
    fireEvent.change(picker, { target: { value: clone.name } });
    const region = await screen.findByRole("region", { name: `Changes in ${clone.name}` });
    await userEvent.setup().click(within(region).getByRole("button", { name: "committed.go" }));
    expect(await screen.findByText("+clone content")).toBeInTheDocument();
    expect(getTaskFileDiffMock).toHaveBeenCalledExactlyOnceWith(
      "task-1",
      "",
      "",
      "/home/user/src/parser",
      "1234567890abcdef1234567890abcdef12345678",
      "committed.go",
      "",
    );
    fireEvent.change(picker, { target: { value: broken.name } });
    const failed = await screen.findByRole("region", { name: `Changes in ${broken.name}` });
    expect(within(failed).getByRole("alert")).toHaveTextContent("Could not show its changes.");
    expect(within(failed).getByRole("button", { name: "Retry diff" })).toBeInTheDocument();
  });

  it("selects nested module patches by stable path and isolates the cache", async () => {
    const index = diffIndexFixture();
    const root = defined(index.repositories)[0];
    assert.ok(root !== undefined);
    const child = {
      ...root,
      submodule: "lib with space/nested",
      upstream: "refs/md/sync/HEAD",
      name: "caic/lib with space/nested",
      branch: "",
    };
    defined(index.repositories).unshift(child);
    getTaskDiffIndexMock.mockResolvedValueOnce(index);
    getTaskFileDiffMock.mockImplementation(async (_id, _repository, submodule) => ({
      diff: "@@ -0,0 +1 @@\n+" + (submodule ? "child content" : "root content"),
    }));
    renderWithRouter(() => <DiffDetail taskId="task-1" taskPath="/task/task-1" />);
    const childRegion = await screen.findByRole("region", { name: `Changes in ${child.name}` });
    await userEvent.setup().click(within(childRegion).getByRole("button", { name: "committed.go" }));
    expect(await screen.findByText("+child content")).toBeInTheDocument();
    expect(within(childRegion).getByText("detached HEAD")).toBeInTheDocument();
    expect(within(childRegion).getByText(/^Last sync \(/)).toBeInTheDocument();
    fireEvent.change(screen.getByRole("combobox", { name: "Diff repository" }), { target: { value: "caic" } });
    const rootRegion = await screen.findByRole("region", { name: "Changes in caic" });
    await userEvent.setup().click(within(rootRegion).getByRole("button", { name: "committed.go" }));
    expect(await screen.findByText("+root content")).toBeInTheDocument();
    expect(getTaskFileDiffMock).toHaveBeenCalledWith(
      "task-1",
      "0",
      "lib with space/nested",
      "",
      "1234567890abcdef1234567890abcdef12345678",
      "committed.go",
      "",
    );
    expect(getTaskFileDiffMock).toHaveBeenCalledWith(
      "task-1",
      "0",
      "",
      "",
      "1234567890abcdef1234567890abcdef12345678",
      "committed.go",
      "",
    );
  });

  it("keeps retry focus during loading and restores it to the row", async () => {
    const user = userEvent.setup();
    let resolveRetry: (response: FileDiffResp) => void = () => undefined;
    const retry = new Promise<FileDiffResp>((resolve) => {
      resolveRetry = resolve;
    });
    getTaskDiffIndexMock.mockResolvedValueOnce(diffIndexFixture());
    getTaskFileDiffMock.mockRejectedValueOnce(new Error("patch unavailable")).mockReturnValueOnce(retry);

    renderWithRouter(() => <DiffDetail taskId="task-1" taskPath="/task/task-1" />);
    const row = await screen.findByRole("button", { name: "committed.go" });
    await userEvent.setup().click(row);

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Could not load the file diff. An unexpected error occurred.",
    );
    const retryButton = screen.getByRole("button", {
      name: "Retry diff for committed.go",
    });
    retryButton.focus();
    await user.keyboard("{Enter}");

    expect(retryButton).toBeEnabled();
    expect(retryButton).toHaveAttribute("aria-disabled", "true");
    expect(retryButton).toHaveFocus();
    expect(retryButton).toHaveAttribute("aria-busy", "true");
    resolveRetry({ diff: "@@ -1 +1 @@\n-old\n+retried" });
    expect(await screen.findByText("+retried")).toBeInTheDocument();
    await waitFor(() => expect(row).toHaveFocus());
    expect(getTaskFileDiffMock).toHaveBeenCalledTimes(2);
  });

  it("restores row focus when a retry coalesces with a background refresh", async () => {
    const user = userEvent.setup();
    let resolveIndex: (response: TaskDiffIndexResp) => void = () => undefined;
    const refreshedIndex = new Promise<TaskDiffIndexResp>((resolve) => {
      resolveIndex = resolve;
    });
    let resolvePatch: (response: FileDiffResp) => void = () => undefined;
    const refreshedPatch = new Promise<FileDiffResp>((resolve) => {
      resolvePatch = resolve;
    });
    getTaskDiffIndexMock.mockResolvedValueOnce(diffIndexFixture()).mockReturnValueOnce(refreshedIndex);
    getTaskFileDiffMock.mockRejectedValueOnce(new Error("patch unavailable")).mockReturnValueOnce(refreshedPatch);

    renderWithRouter(() => <DiffDetail taskId="task-1" taskPath="/task/task-1" />);
    const row = await screen.findByRole("button", { name: "committed.go" });
    await userEvent.setup().click(row);
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Could not load the file diff. An unexpected error occurred.",
    );

    // An index revalidation bumps the version, so the expanded row reloads the
    // failed patch in the background before the user reaches the retry control.
    taskDiffCache.invalidate("task-1");
    resolveIndex(diffIndexFixture());
    await waitFor(() => expect(getTaskFileDiffMock).toHaveBeenCalledTimes(2));

    const retryButton = screen.getByRole("button", {
      name: "Retry diff for committed.go",
    });
    retryButton.focus();
    await user.keyboard("{Enter}");

    resolvePatch({ diff: "@@ -1 +1 @@\n-old\n+retried" });
    expect(await screen.findByText("+retried")).toBeInTheDocument();
    await waitFor(() => expect(row).toHaveFocus());
    expect(getTaskFileDiffMock).toHaveBeenCalledTimes(2);
  });

  it("deduplicates an in-flight request when a row is reopened", async () => {
    getTaskDiffIndexMock.mockResolvedValueOnce(diffIndexFixture());
    getTaskFileDiffMock.mockReturnValueOnce(new Promise(() => undefined));

    renderWithRouter(() => <DiffDetail taskId="task-1" taskPath="/task/task-1" />);
    const row = await screen.findByRole("button", { name: "committed.go" });
    await userEvent.setup().click(row);
    await userEvent.setup().click(row);
    await userEvent.setup().click(row);

    expect(screen.getByText("Loading file diff...")).toBeInTheDocument();
    expect(getTaskFileDiffMock).toHaveBeenCalledTimes(1);
  });

  it("reuses a successful patch when a row is reopened", async () => {
    getTaskDiffIndexMock.mockResolvedValueOnce(diffIndexFixture());
    getTaskFileDiffMock.mockResolvedValueOnce({
      diff: "@@ -1 +1 @@\n-old\n+loaded",
    });

    renderWithRouter(() => <DiffDetail taskId="task-1" taskPath="/task/task-1" />);
    const row = await screen.findByRole("button", { name: "committed.go" });
    await userEvent.setup().click(row);
    expect(await screen.findByText("+loaded")).toBeInTheDocument();
    await userEvent.setup().click(row);
    await userEvent.setup().click(row);

    expect(await screen.findByText("+loaded")).toBeInTheDocument();
    expect(getTaskFileDiffMock).toHaveBeenCalledTimes(1);
  });

  it("refreshes stale metadata while retaining an expanded loaded row", async () => {
    const refreshed = diffIndexFixture();
    assert.ok(defined(defined(refreshed.repositories)[0]) !== undefined);
    defined(defined(refreshed.repositories)[0]).behind = 2;
    let resolveRefresh: (response: TaskDiffIndexResp) => void = () => undefined;
    getTaskDiffIndexMock.mockResolvedValueOnce(diffIndexFixture()).mockReturnValueOnce(
      new Promise((resolve) => {
        resolveRefresh = resolve;
      }),
    );
    getTaskFileDiffMock.mockResolvedValueOnce({
      diff: "@@ -1 +1 @@\n-old\n+loaded",
    });

    renderWithRouter(() => <DiffDetail taskId="task-1" taskPath="/task/task-1" />);
    const row = await screen.findByRole("button", { name: "committed.go" });
    await userEvent.setup().click(row);
    expect(await screen.findByText("+loaded")).toBeInTheDocument();
    row.focus();

    taskDiffCache.invalidate("task-1");
    expect(screen.getByText("Updating diff...")).toBeInTheDocument();
    expect(await screen.findByText("+loaded")).toBeInTheDocument();
    expect(row).toHaveAttribute("aria-expanded", "true");
    resolveRefresh(refreshed);

    expect(await screen.findByRole("img", { name: "1 ahead, 2 behind" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "committed.go" })).toHaveAttribute("aria-expanded", "true");
    expect(await screen.findByText("+loaded")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "committed.go" })).toHaveFocus();
    expect(getTaskFileDiffMock).toHaveBeenCalledTimes(1);
  });

  it("keeps stale metadata without claiming a failed refresh is active", async () => {
    getTaskDiffIndexMock.mockResolvedValueOnce(diffIndexFixture()).mockRejectedValueOnce(new Error("refresh failed"));
    renderWithRouter(() => <DiffDetail taskId="task-1" taskPath="/task/task-1" />);
    expect(await screen.findByText("Commits ahead (1)")).toBeInTheDocument();

    taskDiffCache.invalidate("task-1");
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Could not refresh the diff. An unexpected error occurred.",
    );
    expect(screen.queryByText("Updating diff...")).not.toBeInTheDocument();
    expect(screen.getByText("Commit subject")).toBeInTheDocument();
  });

  it("clears repositories when a subscribed task cache is evicted", async () => {
    getTaskDiffIndexMock.mockResolvedValueOnce(diffIndexFixture());
    renderWithRouter(() => <DiffDetail taskId="task-1" taskPath="/task/task-1" />);
    expect(await screen.findByText("Commit subject")).toBeInTheDocument();

    taskDiffCache.evictTask("task-1");
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Could not show the diff. The task was purged or left the task list.",
    );
    expect(screen.queryByText("Commit subject")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "committed.go" })).not.toBeInTheDocument();
  });

  it("keeps an expanded working patch visible while its replacement loads", async () => {
    let resolveIndex: (response: TaskDiffIndexResp) => void = () => undefined;
    let resolvePatch: (response: FileDiffResp) => void = () => undefined;
    getTaskDiffIndexMock.mockResolvedValueOnce(diffIndexFixture()).mockReturnValueOnce(
      new Promise((resolve) => {
        resolveIndex = resolve;
      }),
    );
    getTaskFileDiffMock.mockResolvedValueOnce({ diff: "@@ -1 +1 @@\n-old\n+first" }).mockReturnValueOnce(
      new Promise((resolve) => {
        resolvePatch = resolve;
      }),
    );
    renderWithRouter(() => <DiffDetail taskId="task-1" taskPath="/task/task-1" />);
    const row = await screen.findByRole("button", {
      name: "old.go → working.go",
    });
    await userEvent.setup().click(row);
    expect(await screen.findByText("+first")).toBeInTheDocument();

    taskDiffCache.invalidate("task-1");
    expect(screen.getByText("+first")).toBeInTheDocument();
    resolveIndex(diffIndexFixture());
    expect(await screen.findByText("Updating file diff...")).toBeInTheDocument();
    expect(screen.getByText("+first")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "old.go → working.go" })).toBe(row);
    resolvePatch({ diff: "@@ -1 +1 @@\n-old\n+second" });
    expect(await screen.findByText("+second")).toBeInTheDocument();
    expect(screen.queryByText("+first")).not.toBeInTheDocument();
  });

  it("refreshes a working patch when metadata changes during its first load", async () => {
    let resolveFirstPatch: (response: FileDiffResp) => void = () => undefined;
    getTaskDiffIndexMock.mockResolvedValue(diffIndexFixture());
    getTaskFileDiffMock
      .mockReturnValueOnce(
        new Promise((resolve) => {
          resolveFirstPatch = resolve;
        }),
      )
      .mockResolvedValueOnce({ diff: "@@ -1 +1 @@\n-old\n+current" });
    renderWithRouter(() => <DiffDetail taskId="task-1" taskPath="/task/task-1" />);
    await userEvent.setup().click(await screen.findByRole("button", { name: "old.go → working.go" }));
    expect(getTaskFileDiffMock).toHaveBeenCalledTimes(1);

    taskDiffCache.invalidate("task-1");
    await vi.waitFor(() => expect(getTaskDiffIndexMock).toHaveBeenCalledTimes(2));
    expect(getTaskFileDiffMock).toHaveBeenCalledTimes(1);
    resolveFirstPatch({ diff: "@@ -1 +1 @@\n-old\n+obsolete" });

    expect(await screen.findByText("+current")).toBeInTheDocument();
    expect(screen.queryByText("+obsolete")).not.toBeInTheDocument();
    expect(getTaskFileDiffMock).toHaveBeenCalledTimes(2);
  });

  it("releases a collapsed oversized patch and reloads it on reopen", async () => {
    getTaskDiffIndexMock.mockResolvedValue(diffIndexFixture());
    getTaskFileDiffMock.mockResolvedValue({ diff: "@@ -0,0 +1 @@\n+" + "oversized".repeat(120_000) });
    renderWithRouter(() => <DiffDetail taskId="task-1" taskPath="/task/task-1" />);
    const row = await screen.findByRole("button", { name: "committed.go" });
    await userEvent.setup().click(row);
    await waitFor(() => expect(row).toHaveAttribute("aria-expanded", "true"));
    await waitFor(() => expect(screen.queryByText("Loading file diff...")).not.toBeInTheDocument());
    await userEvent.setup().click(row);
    await userEvent.setup().click(row);
    await vi.waitFor(() => expect(getTaskFileDiffMock).toHaveBeenCalledTimes(2));
  });

  it("coalesces collapse and reopen while the patch remains pending", async () => {
    const pending = Promise.withResolvers<FileDiffResp>();
    getTaskDiffIndexMock.mockResolvedValue(diffIndexFixture());
    getTaskFileDiffMock.mockReturnValue(pending.promise);
    renderWithRouter(() => <DiffDetail taskId="task-1" taskPath="/task/task-1" />);
    const row = await screen.findByRole("button", { name: "committed.go" });
    await userEvent.setup().click(row);
    await userEvent.setup().click(row);
    await userEvent.setup().click(row);
    expect(getTaskFileDiffMock).toHaveBeenCalledTimes(1);
    pending.resolve({ diff: "@@ -0,0 +1 @@\n+shared pending result" });
    expect(await screen.findByText("+shared pending result")).toBeInTheDocument();
  });

  it("ignores an oversized patch settling while its row stays collapsed", async () => {
    const pending = Promise.withResolvers<FileDiffResp>();
    getTaskDiffIndexMock.mockResolvedValue(diffIndexFixture());
    getTaskFileDiffMock.mockReturnValueOnce(pending.promise).mockResolvedValue({ diff: "@@ -0,0 +1 @@\n+fresh" });
    renderWithRouter(() => <DiffDetail taskId="task-1" taskPath="/task/task-1" />);
    const row = await screen.findByRole("button", { name: "committed.go" });
    await userEvent.setup().click(row);
    const firstCall = getTaskFileDiffMock.mock.calls[0];
    assert.ok(firstCall !== undefined);
    const [taskId, repository, submodule, containerPath, commit, path, originalPath] = firstCall;
    const settled = taskDiffCache.loadPatch({
      taskId,
      repository,
      submodule,
      containerPath,
      commit,
      path,
      originalPath,
    });
    fireEvent.click(row);
    pending.resolve({ diff: "@@ -0,0 +1 @@\n+" + "oversized".repeat(120_000) });
    await settled;
    expect(row).toHaveAttribute("aria-expanded", "false");
    await userEvent.setup().click(row);
    expect(await screen.findByText("+fresh")).toBeInTheDocument();
    expect(getTaskFileDiffMock).toHaveBeenCalledTimes(2);
  });

  for (const status of [404, 500]) {
    it(`ignores a collapsed row's late ${status} rejection and handles a fresh expanded failure`, async () => {
      const pending = Promise.withResolvers<FileDiffResp>();
      const reopened = Promise.withResolvers<FileDiffResp>();
      const onTaskRefreshError = vi.fn(() => status === 404);
      getTaskDiffIndexMock.mockResolvedValue(diffIndexFixture());
      getTaskFileDiffMock.mockReturnValueOnce(pending.promise).mockReturnValueOnce(reopened.promise);
      renderWithRouter(() => (
        <DiffDetail taskId="task-1" taskPath="/task/task-1" onTaskRefreshError={onTaskRefreshError} />
      ));
      const row = await screen.findByRole("button", { name: "committed.go" });
      await userEvent.setup().click(row);
      const firstCall = getTaskFileDiffMock.mock.calls[0];
      assert.ok(firstCall !== undefined);
      const [taskId, repository, submodule, containerPath, commit, path, originalPath] = firstCall;
      const settled = taskDiffCache.loadPatch({
        taskId,
        repository,
        submodule,
        containerPath,
        commit,
        path,
        originalPath,
      });
      fireEvent.click(row);
      pending.reject(Object.assign(new Error("obsolete collapsed failure"), { status }));
      await expect(settled).rejects.toThrow("obsolete collapsed failure");
      expect(onTaskRefreshError).not.toHaveBeenCalled();

      await userEvent.setup().click(row);
      expect(getTaskFileDiffMock).toHaveBeenCalledTimes(2);
      expect(screen.queryByText("obsolete collapsed failure")).not.toBeInTheDocument();
      expect(screen.getByText("Loading file diff...")).toBeInTheDocument();
      const current = taskDiffCache.loadPatch({
        taskId,
        repository,
        submodule,
        containerPath,
        commit,
        path,
        originalPath,
      });
      const err = Object.assign(new Error("current expanded failure"), { status });
      reopened.reject(err);
      await expect(current).rejects.toThrow("current expanded failure");
      expect(onTaskRefreshError).toHaveBeenCalledExactlyOnceWith("task-1", err);
      if (status === 500)
        expect(screen.getByRole("alert")).toHaveTextContent(
          "Could not load the file diff. An unexpected error occurred.",
        );
      else expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    });
  }

  it("does not send a disposed row's late error to the current task view", async () => {
    const pending = Promise.withResolvers<FileDiffResp>();
    const onTaskRefreshError = vi.fn(() => true);
    getTaskDiffIndexMock.mockResolvedValue(diffIndexFixture());
    getTaskFileDiffMock
      .mockReturnValueOnce(pending.promise)
      .mockResolvedValue({ diff: "@@ -0,0 +1 @@\n+current account" });
    const old = renderWithRouter(() => (
      <DiffDetail taskId="task-1" taskPath="/task/task-1" onTaskRefreshError={onTaskRefreshError} />
    ));
    await userEvent.setup().click(await screen.findByRole("button", { name: "committed.go" }));
    const firstCall = getTaskFileDiffMock.mock.calls[0];
    assert.ok(firstCall !== undefined);
    const [taskId, repository, submodule, containerPath, commit, path, originalPath] = firstCall;
    const settled = taskDiffCache.loadPatch({
      taskId,
      repository,
      submodule,
      containerPath,
      commit,
      path,
      originalPath,
    });
    old.unmount();
    taskDiffCache.clear();
    const err = Object.assign(new Error("old account task missing"), { status: 404 });
    pending.reject(err);
    await expect(settled).rejects.toThrow("old account task missing");
    renderWithRouter(() => <DiffDetail taskId="task-1" taskPath="/task/task-1" />);
    await userEvent.setup().click(await screen.findByRole("button", { name: "committed.go" }));
    expect(await screen.findByText("+current account")).toBeInTheDocument();
    expect(onTaskRefreshError).not.toHaveBeenCalled();
  });

  it("defers a queued working patch refresh while its row is collapsed", async () => {
    let resolveFirstPatch: (response: FileDiffResp) => void = () => undefined;
    const firstPatch = new Promise<FileDiffResp>((resolve) => {
      resolveFirstPatch = resolve;
    });
    const refreshed = diffIndexFixture();
    assert.ok(defined(defined(refreshed.repositories)[0]) !== undefined);
    defined(defined(refreshed.repositories)[0]).behind = 2;
    getTaskDiffIndexMock.mockResolvedValueOnce(diffIndexFixture()).mockResolvedValueOnce(refreshed);
    getTaskFileDiffMock.mockReturnValueOnce(firstPatch).mockResolvedValueOnce({ diff: "@@ -1 +1 @@\n-old\n+current" });
    renderWithRouter(() => <DiffDetail taskId="task-1" taskPath="/task/task-1" />);
    const row = await screen.findByRole("button", {
      name: "old.go → working.go",
    });
    await userEvent.setup().click(row);
    expect(getTaskFileDiffMock).toHaveBeenCalledTimes(1);
    const firstCall = getTaskFileDiffMock.mock.calls[0];
    assert.ok(firstCall !== undefined);
    const [taskId, repository, submodule, containerPath, commit, path, originalPath] = firstCall;
    const settled = taskDiffCache.loadPatch({
      taskId,
      repository,
      submodule,
      containerPath,
      commit,
      path,
      originalPath,
    });

    taskDiffCache.invalidate("task-1");
    expect(await screen.findByRole("img", { name: "1 ahead, 2 behind" })).toBeInTheDocument();
    await userEvent.setup().click(row);
    expect(row).toHaveAttribute("aria-expanded", "false");
    resolveFirstPatch({ diff: "@@ -1 +1 @@\n-old\n+obsolete" });
    await settled;
    expect(getTaskFileDiffMock).toHaveBeenCalledTimes(1);

    await userEvent.setup().click(row);
    expect(await screen.findByText("+current")).toBeInTheDocument();
    expect(getTaskFileDiffMock).toHaveBeenCalledTimes(2);
  });

  it("routes a file-patch 404 through task refresh handling", async () => {
    const err = Object.assign(new Error("task not found"), { status: 404 });
    const onTaskRefreshError = vi.fn(() => true);
    getTaskDiffIndexMock.mockResolvedValueOnce(diffIndexFixture());
    getTaskFileDiffMock.mockRejectedValueOnce(err);

    renderWithRouter(() => (
      <DiffDetail taskId="task-1" taskPath="/task/task-1" onTaskRefreshError={onTaskRefreshError} />
    ));
    await userEvent.setup().click(await screen.findByRole("button", { name: "committed.go" }));

    await vi.waitFor(() => {
      expect(onTaskRefreshError).toHaveBeenCalledWith("task-1", err);
      expect(screen.queryByRole("status")).not.toBeInTheDocument();
    });
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("separates upstream commits from uncommitted files", async () => {
    getTaskDiffIndexMock.mockResolvedValueOnce({
      repositories: [
        {
          repository: 0,
          submodule: "",
          files: [],
          diffBase: "0123456789abcdef0123456789abcdef01234567",
          diffBaseKind: "merge-base",
          name: "caic",
          branch: "caic-42",
          upstream: "origin/main",
          ahead: 2,
          behind: 1,
          commits: [
            {
              sha: "1234567890abcdef",
              authoredDate: "2026-09-03",
              decorations: "HEAD -> caic-42, host/caic-42, tag: v1.2.3",
              subject: "Surface git status",
              stat: [
                {
                  path: "frontend/view.tsx",
                  linesAdded: 10,
                  linesDeleted: 0,
                  oldSize: -1,
                  newSize: -1,
                },
              ],
            },
            {
              sha: "abcdef1234567890",
              authoredDate: "2026-09-02",
              subject: "Add status tests",
              stat: [
                {
                  path: "frontend/view.test.tsx",
                  linesAdded: 8,
                  linesDeleted: 0,
                  oldSize: -1,
                  newSize: -1,
                },
              ],
            },
            {
              sha: "fedcba9876543210fedcba9876543210fedcba98",
              authoredDate: "2026-09-02",
              subject: "Upstream change",
              behind: true,
              stat: [],
            },
          ],
          uncommitted: [
            {
              path: "frontend/working.tsx",
              worktreeStatus: "M",
              linesAdded: 2,
              linesDeleted: 1,
              oldSize: -1,
              newSize: -1,
            },
            {
              path: "frontend/new.tsx",
              indexStatus: "A",
              linesAdded: 1,
              linesDeleted: 0,
              oldSize: -1,
              newSize: -1,
            },
            {
              path: "frontend/untracked.tsx",
              indexStatus: "?",
              worktreeStatus: "?",
              linesAdded: 1,
              linesDeleted: 0,
              oldSize: -1,
              newSize: -1,
            },
          ],
        },
      ],
    });
    getTaskFileDiffMock.mockImplementation(async (_id, _repository, _submodule, _containerPath, _commit, path) => ({
      diff:
        path === "frontend/view.tsx"
          ? "@@ -1 +1 @@\n-old view\n+new view"
          : "@@ -1 +1,2 @@\n-old working\n+new working\n+line",
    }));

    renderWithRouter(() => (
      <DiffDetail
        taskId="task-1"
        taskPath="/task/task-1"
        taskRepos={[
          { name: "caic", branch: "caic-42", remoteURL: "https://github.com/caic-xyz/caic", forge: "github" },
        ]}
      />
    ));

    const base = await screen.findByRole("link", { name: "01234567" });
    expect(base.closest("span")).toHaveTextContent("origin/main (01234567)");
    expect(screen.getByRole("link", { name: "01234567" })).toHaveAttribute(
      "href",
      "https://github.com/caic-xyz/caic/commit/0123456789abcdef0123456789abcdef01234567",
    );
    expect(screen.getByRole("link", { name: "fedcba98" })).toHaveAttribute(
      "href",
      "https://github.com/caic-xyz/caic/commit/fedcba9876543210fedcba9876543210fedcba98",
    );
    expect(screen.queryByRole("link", { name: "12345678" })).not.toBeInTheDocument();
    expect(screen.getByRole("img", { name: "2 ahead, 1 behind" })).toBeInTheDocument();
    expect(screen.getByText("Commits ahead (2)")).toBeInTheDocument();
    assert.ok(styles.commitSha !== undefined);
    expect(screen.getByText("12345678")).toHaveClass(styles.commitSha);
    expect(screen.getByText("2026-09-03")).toHaveAttribute("datetime", "2026-09-03");
    assert.ok(styles.commitDecorations !== undefined);
    expect(screen.getByText("HEAD -> caic-42, host/caic-42, tag: v1.2.3")).toHaveClass(styles.commitDecorations);
    expect(screen.getByText("Surface git status")).toBeInTheDocument();
    assert.ok(styles.added !== undefined);
    expect(screen.getByText("+10")).toHaveClass(styles.added);
    expect(screen.getAllByText("1 file changed")).toHaveLength(2);
    expect(screen.getByText("Uncommitted changes (3)")).toBeInTheDocument();
    expect(screen.getByRole("img", { name: "staged and unstaged" })).toBeInTheDocument();
    expect(screen.queryByText("staged and unstaged")).not.toBeInTheDocument();
    expect(screen.getByText("staged: added")).toBeInTheDocument();
    expect(screen.getByText("untracked")).toBeInTheDocument();
    assert.ok(styles.added !== undefined);
    expect(screen.getByText("+2")).toHaveClass(styles.added);
    assert.ok(styles.deleted !== undefined);
    expect(screen.getByText("−1")).toHaveClass(styles.deleted);

    const committedFile = screen.getByRole("button", {
      name: /frontend\/view\.tsx/,
    });
    expect(committedFile).toHaveAttribute("aria-expanded", "false");
    await userEvent.setup().click(committedFile);
    expect(committedFile).toHaveAttribute("aria-expanded", "true");
    expect(await screen.findByText("+new view")).toBeInTheDocument();

    const workingFile = screen.getByRole("button", {
      name: /frontend\/working\.tsx/,
    });
    expect(workingFile).toHaveAttribute("aria-expanded", "false");
    await userEvent.setup().click(workingFile);
    expect(await screen.findByText("+new working")).toBeInTheDocument();
  });

  it("shows binary size changes instead of line counts", async () => {
    getTaskDiffIndexMock.mockResolvedValueOnce({
      repositories: [
        {
          repository: 0,
          submodule: "",
          files: [],
          diffBase: "0123456789abcdef0123456789abcdef01234567",
          diffBaseKind: "merge-base",
          name: "caic",
          branch: "feature",
          upstream: "origin/main",
          ahead: 0,
          behind: 0,
          commits: [],
          uncommitted: [
            {
              path: "assets/new.bin",
              indexStatus: "A",
              linesAdded: 0,
              linesDeleted: 0,
              oldSize: 0,
              newSize: 2048,
            },
            {
              path: "assets/edit.bin",
              worktreeStatus: "M",
              linesAdded: 0,
              linesDeleted: 0,
              oldSize: 1024,
              newSize: 4096,
            },
          ],
        },
      ],
    });

    renderWithRouter(() => <DiffDetail taskId="task-1" taskPath="/task/task-1" />);

    expect(await screen.findByText("2.0 KiB")).toBeInTheDocument();
    expect(screen.getByText("1.0 KiB → 4.0 KiB")).toBeInTheDocument();
  });

  it("hides the uncommitted section when the worktree is clean", async () => {
    const index = diffIndexFixture();
    defined(defined(index.repositories)[0]).uncommitted = [];
    getTaskDiffIndexMock.mockResolvedValueOnce(index);
    renderWithRouter(() => <DiffDetail taskId="task-1" taskPath="/task/task-1" />);
    expect(await screen.findByText("Commits ahead (1)")).toBeInTheDocument();
    expect(screen.queryByText(/Uncommitted changes/)).not.toBeInTheDocument();
    expect(screen.getByRole("img", { name: "clean" })).toBeInTheDocument();
  });

  it("retains complete long repository values", async () => {
    const branch = "feature/surface-complete-container-repository-status";
    const upstream = "origin/feature/with-a-very-long-upstream-branch-name";
    const subject = "Describe every committed file without truncating the complete commit subject";
    const committedPath = "frontend/src/components/repository-status/VeryLongCommittedFilename.tsx";
    const originalPath = "frontend/src/components/repository-status/VeryLongOriginalFilename.tsx";
    const uncommittedPath = "frontend/src/components/repository-status/VeryLongRenamedFilename.tsx";
    getTaskDiffIndexMock.mockResolvedValueOnce({
      repositories: [
        {
          repository: 0,
          submodule: "",
          files: [],
          diffBase: "0123456789abcdef0123456789abcdef01234567",
          diffBaseKind: "merge-base",
          name: "caic",
          branch,
          upstream,
          ahead: 1,
          behind: 0,
          commits: [
            {
              sha: "1234567890abcdef",
              authoredDate: "2026-09-03",
              subject,
              stat: [
                {
                  path: committedPath,
                  linesAdded: 1,
                  linesDeleted: 0,
                  oldSize: -1,
                  newSize: -1,
                },
              ],
            },
          ],
          uncommitted: [
            {
              path: uncommittedPath,
              originalPath,
              worktreeStatus: "R",
              linesAdded: 0,
              linesDeleted: 0,
              oldSize: -1,
              newSize: -1,
            },
          ],
        },
      ],
    });

    renderWithRouter(() => <DiffDetail taskId="task-1" taskPath="/task/task-1" />);

    expect(await screen.findByText(branch)).toBeInTheDocument();
    expect(screen.getByText((text) => text.startsWith(upstream + " ("))).toBeInTheDocument();
    expect(screen.getByText(subject)).toBeInTheDocument();
    const committedFile = screen.getByTitle(committedPath);
    expect(committedFile).toHaveAttribute("title", committedPath);
    expect(committedFile).toHaveAccessibleName(committedPath);
    expect(committedFile.querySelector(`.${styles.pathValue}`)).toHaveTextContent(committedPath);
    const renamedFile = screen.getByTitle(`${originalPath} → ${uncommittedPath}`);
    expect(renamedFile).toHaveAttribute("title", `${originalPath} → ${uncommittedPath}`);
    expect(renamedFile.querySelectorAll(`.${styles.pathValue}`)).toHaveLength(2);
    expect(renamedFile).toHaveTextContent(`${originalPath} → ${uncommittedPath}`);
  });
});

function diffIndexFixture(): TaskDiffIndexResp {
  return {
    repositories: [
      {
        repository: 0,
        submodule: "",
        files: [],
        diffBase: "0123456789abcdef0123456789abcdef01234567",
        diffBaseKind: "merge-base",
        name: "caic",
        branch: "feature",
        upstream: "origin/main",
        ahead: 1,
        behind: 0,
        commits: [
          {
            sha: "1234567890abcdef1234567890abcdef12345678",
            authoredDate: "2026-09-15",
            subject: "Commit subject",
            stat: [
              {
                path: "committed.go",
                linesAdded: 1,
                linesDeleted: 1,
                oldSize: -1,
                newSize: -1,
              },
            ],
          },
        ],
        uncommitted: [
          {
            path: "working.go",
            originalPath: "old.go",
            worktreeStatus: "R",
            linesAdded: 1,
            linesDeleted: 1,
            oldSize: -1,
            newSize: -1,
          },
        ],
      },
    ],
  };
}

describe("elidePathAtBoundary", () => {
  const measureCharacters = (text: string) => text.length;

  it("removes complete directory segments before touching the filename", () => {
    expect(elidePathAtBoundary("backend/internal/server/apiconv/oauth_handlers_test.go", 33, measureCharacters)).toBe(
      "backend/…/oauth_handlers_test.go",
    );
  });

  it("keeps the complete path when it fits", () => {
    expect(elidePathAtBoundary("backend/internal/types.go", 40, measureCharacters)).toBe("backend/internal/types.go");
  });

  it("keeps the complete basename when only the basename fits", () => {
    expect(elidePathAtBoundary("backend/internal/server/oauth_handlers_test.go", 22, measureCharacters)).toBe(
      "oauth_handlers_test.go",
    );
  });
});

describe("extractDiffPath", () => {
  it("returns path from +++ line for modified file", () => {
    const section = `diff --git a/foo/bar.ts b/foo/bar.ts\nindex abc..def 100644\n--- a/foo/bar.ts\n+++ b/foo/bar.ts\n@@ -1 +1 @@\n-old\n+new\n`;
    expect(extractDiffPath(section)).toBe("foo/bar.ts");
  });

  it("returns path from --- line for deleted file", () => {
    const section = `diff --git a/foo/bar.ts b/foo/bar.ts\ndeleted file mode 100644\nindex abc..000 100644\n--- a/foo/bar.ts\n+++ /dev/null\n@@ -1 +0,0 @@\n-old\n`;
    expect(extractDiffPath(section)).toBe("foo/bar.ts");
  });

  it("returns path from diff --git line for binary/empty file", () => {
    const section = `diff --git a/img.png b/img.png\nnew file mode 100644\nindex 000..abc\nBinary files /dev/null and b/img.png differ\n`;
    expect(extractDiffPath(section)).toBe("img.png");
  });

  it("returns canonical multi-repo path from no-prefix binary diff headers", () => {
    const section = `diff --git caic/img file.png caic/img file.png\nBinary files caic/img file.png and caic/img file.png differ\n`;
    expect(extractDiffPath(section)).toBe("caic/img file.png");
  });

  it("returns destination path for renamed file", () => {
    const section = `diff --git a/old/name#suffix b/new/name/suffix\nsimilarity index 100%\nrename from old/name#suffix\nrename to new/name/suffix\n`;
    expect(extractDiffPath(section)).toBe("new/name/suffix");
  });

  it("returns canonical multi-repo paths for pure renames", () => {
    const section = `diff --git a/caic/old.txt b/caic/new.txt\nsimilarity index 100%\nrename from old.txt\nrename to new.txt\n`;
    expect(extractDiffPath(section)).toBe("caic/new.txt");
  });

  it("returns canonical multi-repo paths", () => {
    const section = `diff --git a/caic/main.go b/caic/main.go\nindex abc..def 100644\n--- a/caic/main.go\n+++ b/caic/main.go\n@@ -1 +1 @@\n-old\n+new\n`;
    expect(extractDiffPath(section)).toBe("caic/main.go");
  });

  it("keeps no-prefix paths that start with b", () => {
    const section = `diff --git b/main.go b/main.go\nindex abc..def 100644\n--- b/main.go\n+++ b/main.go\n@@ -1 +1 @@\n-old\n+new\n`;
    expect(extractDiffPath(section)).toBe("b/main.go");
  });

  it("removes git's trailing tab marker from no-prefix paths", () => {
    const section = `diff --git path with space.txt path with space.txt\nindex abc..def 100644\n--- path with space.txt\t\n+++ path with space.txt\t\n@@ -1 +1 @@\n-old\n+new\n`;
    expect(extractDiffPath(section)).toBe("path with space.txt");
  });
});

describe("annotateDiffLines", () => {
  it("treats hunk content lines starting with file-header markers as changes", () => {
    const diff = [
      "diff --git a/README.md b/README.md",
      "--- a/README.md",
      "+++ b/README.md",
      "@@ -1,2 +1,2 @@",
      "--- old heading",
      "+++ new heading",
    ].join("\n");

    const lines = annotateDiffLines(diff);

    expect(lines.find((line) => line.text === "--- old heading")?.kind).toBe("deleted");
    expect(lines.find((line) => line.text === "+++ new heading")?.kind).toBe("added");
  });

  it("marks matching added and deleted blocks as moved", () => {
    const diff = [
      "diff --git a/src/main.ts b/src/main.ts",
      "--- a/src/main.ts",
      "+++ b/src/main.ts",
      "@@ -1,8 +1,8 @@",
      " const keep = true;",
      "-function movedExample() {",
      "-  return alphaBetaGammaDelta;",
      "-}",
      " const middle = true;",
      "+function movedExample() {",
      "+  return alphaBetaGammaDelta;",
      "+}",
    ].join("\n");

    const lines = annotateDiffLines(diff);

    expect(lines.filter((line) => line.kind === "movedDeleted")).toHaveLength(3);
    expect(lines.filter((line) => line.kind === "movedAdded")).toHaveLength(3);
  });

  it("does not mark matching blocks below Git's alphanumeric threshold", () => {
    const diff = [
      "diff --git a/src/main.ts b/src/main.ts",
      "--- a/src/main.ts",
      "+++ b/src/main.ts",
      "@@ -1,5 +1,5 @@",
      "-x = 1;",
      " context",
      "+x = 1;",
    ].join("\n");

    const lines = annotateDiffLines(diff);

    expect(lines.some((line) => line.kind === "movedDeleted" || line.kind === "movedAdded")).toBe(false);
  });

  it("marks paired added and deleted lines that only change whitespace", () => {
    const diff = [
      "diff --git a/src/main.ts b/src/main.ts",
      "--- a/src/main.ts",
      "+++ b/src/main.ts",
      "@@ -1,3 +1,3 @@",
      " const keep = true;",
      "-const value = alpha + beta;",
      "+const value = alpha  + beta;",
      "-const changedText = alpha;",
      "+const changedText = beta;",
    ].join("\n");

    const lines = annotateDiffLines(diff);

    expect(lines.find((line) => line.text === "-const value = alpha + beta;")?.whitespaceOnly).toBe(true);
    expect(lines.find((line) => line.text === "+const value = alpha  + beta;")?.whitespaceOnly).toBe(true);
    expect(lines.find((line) => line.text === "-const changedText = alpha;")?.whitespaceOnly).toBeUndefined();
    expect(lines.find((line) => line.text === "+const changedText = beta;")?.whitespaceOnly).toBeUndefined();
  });

  it("alternates moved block variants", () => {
    const diff = [
      "diff --git a/src/main.ts b/src/main.ts",
      "--- a/src/main.ts",
      "+++ b/src/main.ts",
      "@@ -1,12 +1,12 @@",
      "-function firstMovedBlock() {",
      "-  return firstMovedValue;",
      "-}",
      " context",
      "-function secondMovedBlock() {",
      "-  return secondMovedValue;",
      "-}",
      " context",
      "+function firstMovedBlock() {",
      "+  return firstMovedValue;",
      "+}",
      " context",
      "+function secondMovedBlock() {",
      "+  return secondMovedValue;",
      "+}",
    ].join("\n");

    const movedDeleted = annotateDiffLines(diff).filter((line) => line.kind === "movedDeleted");
    assert.ok(movedDeleted[0] !== undefined);
    expect(movedDeleted[0].movedVariant).toBe(0);
    assert.ok(movedDeleted[3] !== undefined);
    expect(movedDeleted[3].movedVariant).toBe(1);
  });
});

describe("splitDiff", () => {
  it("preserves moved annotations across files", () => {
    const raw = [
      "diff --git a/old.ts b/old.ts",
      "--- a/old.ts",
      "+++ b/old.ts",
      "@@ -1,3 +0,0 @@",
      "-function movedBetweenFiles() {",
      "-  return movedBetweenFilesValue;",
      "-}",
      "diff --git a/new.ts b/new.ts",
      "--- a/new.ts",
      "+++ b/new.ts",
      "@@ -0,0 +1,3 @@",
      "+function movedBetweenFiles() {",
      "+  return movedBetweenFilesValue;",
      "+}",
    ].join("\n");

    const files = splitDiff(raw);

    expect(files).toHaveLength(2);
    assert.ok(files[0] !== undefined);
    expect(files[0].lines.filter((line) => line.kind === "movedDeleted")).toHaveLength(3);
    assert.ok(files[1] !== undefined);
    expect(files[1].lines.filter((line) => line.kind === "movedAdded")).toHaveLength(3);
  });
});
