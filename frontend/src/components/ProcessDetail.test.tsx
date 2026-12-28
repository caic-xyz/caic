// Tests process hierarchy, shared continuation lanes, name disclosures, command copies, and local start times.

import assert from "node:assert/strict";
import type { JSX } from "solid-js";
import { describe, it } from "node:test";
import { fireEvent, render, screen } from "@solidjs/testing-library";
import { expect, vi } from "@tests/expect";

import type { ProcessInfo } from "@sdk/types.gen";

import { Route, Router } from "@solidjs/router";

import { api } from "../api";
import { buildTree, default as ProcessDetail, visibleProcesses } from "./ProcessDetail";
import type { ProcessNode } from "./ProcessDetail";

const getTaskProcessesMock = vi.spyOn(api, "getTaskProcesses");

function renderWithRouter(ui: () => JSX.Element) {
  return render(() => (
    <Router>
      <Route path="/*" component={ui} />
    </Router>
  ));
}

function p(pid: number, ppid: number, command: string): ProcessInfo {
  return {
    pid,
    ppid,
    pgrp: ppid,
    user: "user",
    state: "S",
    priority: 20,
    nice: 0,
    threads: 1,
    cpu: 0,
    mem: 0,
    rssBytes: 0,
    cpuTime: 0,
    startedAt: new Date(),
    command,
  };
}

function flattenTree(roots: ProcessNode[], depth = 0): { pid: number; depth: number }[] {
  const result: { pid: number; depth: number }[] = [];
  for (const root of roots) {
    result.push({ pid: root.pid, depth });
    result.push(...flattenTree(root.children, depth + 1));
  }
  return result;
}

describe("ProcessDetail", () => {
  it("renders process metrics", async () => {
    const process = p(1, 0, "bash");
    process.openFDs = 17;
    process.startedAt = new Date(Date.now() - 90_000);
    getTaskProcessesMock.mockResolvedValue({ processes: [process] });

    renderWithRouter(() => <ProcessDetail taskId="task-1" repo="repo" branch="main" taskPath="/task/task-1" />);

    expect(await screen.findByText("1m 30s")).toBeInTheDocument();
    expect(screen.getByText("17")).toBeInTheDocument();
    expect(screen.getByRole("columnheader", { name: "CPU AVG %" })).toHaveAttribute(
      "title",
      "CPU use averaged over the process lifetime",
    );
  });
  it("asks before killing a process, but not before terminating it", async () => {
    getTaskProcessesMock.mockResolvedValue({ processes: [p(7, 0, "/usr/bin/node server.js")] });
    const signal = vi.spyOn(api, "signalProcess").mockResolvedValue({ status: "ok" });
    const confirm = vi.spyOn(window, "confirm").mockReturnValue(false);
    renderWithRouter(() => <ProcessDetail taskId="task-1" repo="repo" branch="main" taskPath="/task/task-1" />);

    fireEvent.click(await screen.findByRole("button", { name: "KILL" }));
    expect(confirm).toHaveBeenCalledWith("Kill process?\n\nnode (PID 7)");
    expect(signal).not.toHaveBeenCalled();

    confirm.mockReturnValue(true);
    fireEvent.click(screen.getByRole("button", { name: "KILL" }));
    expect(signal).toHaveBeenLastCalledWith("task-1", "7", { signal: "SIGKILL" });

    confirm.mockClear();
    await vi.waitFor(() => expect(screen.getByRole("button", { name: "TERM" })).toBeEnabled());
    fireEvent.click(screen.getByRole("button", { name: "TERM" }));
    expect(signal).toHaveBeenLastCalledWith("task-1", "7", { signal: "SIGTERM" });
    expect(confirm).not.toHaveBeenCalled();
  });
  it("shows executable basenames on the left and times for an all-today snapshot", async () => {
    const process = p(1, 0, "/usr/bin/bash -lc sleep");
    getTaskProcessesMock.mockResolvedValue({ processes: [process] });
    renderWithRouter(() => <ProcessDetail taskId="task-1" repo="repo" branch="main" taskPath="/task/task-1" />);

    const name = await screen.findByText("bash", { exact: true });
    expect(name.closest("td")).toBe(name.closest("tr")?.firstElementChild);
    expect(screen.getByText(process.command)).toBeInTheDocument();
    const date = new Date(process.startedAt);
    expect(screen.getByTitle(date.toLocaleString(navigator.language))).toHaveTextContent(
      date.toLocaleTimeString(navigator.language),
    );
  });

  it("keeps dates for every row when any process started before today", async () => {
    const today = p(1, 0, "/usr/bin/bash");
    const older = p(2, 1, "/usr/bin/sleep 10");
    const yesterday = new Date();
    yesterday.setDate(yesterday.getDate() - 1);
    older.startedAt = yesterday;
    getTaskProcessesMock.mockResolvedValue({ processes: [today, older] });
    renderWithRouter(() => <ProcessDetail taskId="task-1" repo="repo" branch="main" taskPath="/task/task-1" />);

    await screen.findByText("sleep", { exact: true });
    for (const process of [today, older]) {
      const timestamp = new Date(process.startedAt).toLocaleString(navigator.language);
      expect(screen.getByTitle(timestamp)).toHaveTextContent(timestamp);
    }
  });
});

describe("ProcessDetail command copy", () => {
  const command = `/usr/bin/node ${"long-argument/".repeat(100)}`;

  it("copies the full command", async () => {
    const writeText = vi.fn((_text: string) => Promise.resolve());
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
    getTaskProcessesMock.mockResolvedValue({ processes: [p(7, 0, command)] });
    renderWithRouter(() => <ProcessDetail taskId="task-1" repo="repo" branch="main" taskPath="/task/task-1" />);

    fireEvent.click(await screen.findByRole("button", { name: "Copy command of node (PID 7)" }));
    expect(writeText).toHaveBeenCalledWith(command);
  });

  it("reports a copy that the browser cannot do", async () => {
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: undefined });
    getTaskProcessesMock.mockResolvedValue({ processes: [p(7, 0, command)] });
    renderWithRouter(() => <ProcessDetail taskId="task-1" repo="repo" branch="main" taskPath="/task/task-1" />);

    fireEvent.click(await screen.findByRole("button", { name: "Copy command of node (PID 7)" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Could not copy the command. The browser offers no clipboard on this page.",
    );
  });
});

describe("buildTree", () => {
  it("returns empty array for empty input", () => {
    expect(buildTree([])).toEqual([]);
  });

  it("single root process with no parent", () => {
    const procs = [p(1, 0, "bash")];
    const tree = buildTree(procs);
    expect(tree).toHaveLength(1);
    assert.ok(tree[0] !== undefined);
    expect(tree[0].pid).toBe(1);
    expect(tree[0].children).toEqual([]);
  });

  it("multiple root processes", () => {
    const procs = [p(1, 0, "bash"), p(2, 0, "ssh"), p(10, 1, "sleep")];
    const tree = buildTree(procs);
    // Roots: 1 (with child 10) and 2 (no children).
    expect(tree).toHaveLength(2);
    expect(tree.map((n) => n.pid).sort()).toEqual([1, 2]);
    const bash = tree.find((n) => n.pid === 1);
    expect(bash).toBeDefined();
    if (!bash) throw new Error("unreachable");
    expect(bash.children).toHaveLength(1);
    assert.ok(bash.children[0] !== undefined);
    expect(bash.children[0].pid).toBe(10);
    expect(bash.children[0].children).toEqual([]);
    const ssh = tree.find((n) => n.pid === 2);
    expect(ssh).toBeDefined();
    if (!ssh) throw new Error("unreachable");
    expect(ssh.children).toEqual([]);
  });

  it("nested parent-child chain", () => {
    const procs = [p(1, 0, "init"), p(10, 1, "bash"), p(100, 10, "make"), p(1000, 100, "gcc")];
    const tree = buildTree(procs);
    expect(tree).toHaveLength(1);
    assert.ok(tree[0] !== undefined);
    expect(tree[0].pid).toBe(1);
    expect(tree[0].children).toHaveLength(1);
    assert.ok(tree[0].children[0] !== undefined);
    expect(tree[0].children[0].pid).toBe(10);
    expect(tree[0].children[0].children).toHaveLength(1);
    assert.ok(tree[0].children[0].children[0] !== undefined);
    expect(tree[0].children[0].children[0].pid).toBe(100);
    expect(tree[0].children[0].children[0].children).toHaveLength(1);
    const treeItem = tree[0].children[0].children[0].children[0];
    assert.ok(treeItem !== undefined);
    expect(treeItem.pid).toBe(1000);
  });

  it("multiple children under same parent", () => {
    const procs = [p(1, 0, "bash"), p(10, 1, "make"), p(11, 1, "gcc"), p(12, 1, "ld")];
    const tree = buildTree(procs);
    expect(tree).toHaveLength(1);
    assert.ok(tree[0] !== undefined);
    expect(tree[0].children).toHaveLength(3);
    expect(tree[0].children.map((c) => c.pid).sort()).toEqual([10, 11, 12]);
  });

  it("processes whose ppid refers outside the list become roots", () => {
    // ppid 999 is not in the list, so 10 becomes a root.
    const procs = [p(10, 999, "orphan"), p(11, 10, "child-of-orphan")];
    const tree = buildTree(procs);
    expect(tree).toHaveLength(1);
    assert.ok(tree[0] !== undefined);
    expect(tree[0].pid).toBe(10);
    expect(tree[0].children).toHaveLength(1);
    assert.ok(tree[0].children[0] !== undefined);
    expect(tree[0].children[0].pid).toBe(11);
  });

  it("preserves all ProcessInfo fields on tree nodes", () => {
    const proc = p(5, 0, "myprocess");
    proc.user = "root";
    proc.state = "R";
    proc.cpu = 12.5;
    proc.mem = 3.2;
    proc.cpuTime = 83;
    proc.rssBytes = 2_097_152;
    proc.startedAt = new Date("2026-03-20T10:30:00Z");
    const tree = buildTree([proc]);
    const node = tree[0];
    assert.ok(node !== undefined);
    expect(node.pid).toBe(5);
    expect(node.ppid).toBe(0);
    expect(node.user).toBe("root");
    expect(node.state).toBe("R");
    expect(node.cpu).toBe(12.5);
    expect(node.mem).toBe(3.2);
    expect(node.cpuTime).toBe(83);
    expect(node.rssBytes).toBe(2_097_152);
    expect(node.startedAt).toEqual(new Date("2026-03-20T10:30:00Z"));
    expect(node.command).toBe("myprocess");
  });

  it("handles unordered input correctly", () => {
    // Children listed before parents should still nest correctly.
    const procs = [p(100, 10, "gcc"), p(10, 1, "make"), p(1, 0, "bash"), p(11, 1, "ld")];
    const tree = buildTree(procs);
    expect(tree).toHaveLength(1);
    assert.ok(tree[0] !== undefined);
    expect(tree[0].pid).toBe(1);
    expect(tree[0].children.map((c) => c.pid).sort()).toEqual([10, 11]);
    const makeNode = tree[0].children.find((c) => c.pid === 10);
    expect(makeNode).toBeDefined();
    if (!makeNode) throw new Error("unreachable");
    assert.ok(makeNode.children[0] !== undefined);
    expect(makeNode.children[0].pid).toBe(100);
  });

  it("flattens to expected depths", () => {
    const procs = [p(1, 0, "init"), p(2, 1, "daemon"), p(3, 2, "worker1"), p(4, 2, "worker2"), p(5, 0, "other")];
    const flat = flattenTree(buildTree(procs));
    expect(flat).toEqual([
      { pid: 1, depth: 0 },
      { pid: 2, depth: 1 },
      { pid: 3, depth: 2 },
      { pid: 4, depth: 2 },
      { pid: 5, depth: 0 },
    ]);
  });

  it("continues open sibling branches through descendants and ends the final sibling", () => {
    const tree = buildTree([p(1, 0, "init"), p(2, 1, "a"), p(3, 2, "b"), p(4, 1, "c")]);
    const [root, first, descendant, last] = visibleProcesses(tree, () => false);
    assert.ok(root !== undefined);
    expect(root.continuations).toBeNull();
    assert.ok(first !== undefined);
    expect(first.lastChild).toBe(false);
    assert.ok(descendant !== undefined);
    expect(descendant.continuations).toEqual({ column: 0, parent: null });
    assert.ok(last !== undefined);
    expect(last.lastChild).toBe(true);
    expect(last.continuations).toBeNull();
  });

  it("shares open ancestor lanes across deeper sibling branches", () => {
    const tree = buildTree([p(1, 0, "init"), p(2, 1, "a"), p(3, 2, "b"), p(4, 3, "c"), p(5, 2, "d"), p(6, 1, "e")]);
    const nodes = new Map(visibleProcesses(tree, () => false).map((node) => [node.pid, node]));
    expect(nodes.get(3)?.continuations).toBe(nodes.get(5)?.continuations);
    expect(nodes.get(4)?.continuations).toEqual({ column: 1, parent: { column: 0, parent: null } });
  });

  it("treats a self-parent process as a root", () => {
    const tree = buildTree([p(7, 7, "loop")]);
    expect(tree).toHaveLength(1);
    assert.ok(tree[0] !== undefined);
    expect(tree[0].pid).toBe(7);
    expect(tree[0].children).toEqual([]);
  });

  it("cuts a parent cycle at its lowest PID", () => {
    const tree = buildTree([p(1, 2, "a"), p(2, 1, "b"), p(3, 2, "c")]);
    expect(tree).toHaveLength(1);
    assert.ok(tree[0] !== undefined);
    expect(tree[0].pid).toBe(1);
    expect(tree[0].children.map((n) => n.pid)).toEqual([2]);
    assert.ok(tree[0].children[0] !== undefined);
    expect(tree[0].children[0].children.map((n) => n.pid)).toEqual([3]);
  });

  it("labels depths in a 20,000-deep chain without overflowing", () => {
    const procs: ProcessInfo[] = [];
    for (let i = 1; i <= 20_000; i++) procs.push(p(i, i - 1, "bash"));
    const tree = buildTree(procs);
    expect(tree).toHaveLength(1);
    let node = tree[0];
    let depth = 0;
    assert.ok(node !== undefined);
    while (node.children.length > 0) {
      const child: ProcessNode | undefined = node.children[0];
      assert.ok(child !== undefined);
      node = child;
      depth += 1;
    }
    expect(depth).toBe(19_999);
    expect(node.depth).toBe(19_999);
    expect(node.continuations).toBeNull();
  });
});

describe("visibleProcesses", () => {
  function chain(length: number): ProcessInfo[] {
    const procs: ProcessInfo[] = [];
    for (let i = 1; i <= length; i++) procs.push(p(i, i - 1, "bash"));
    return procs;
  }

  it("flattens depth-first in order", () => {
    const procs = [p(1, 0, "init"), p(2, 1, "a"), p(3, 2, "b"), p(4, 0, "other")];
    const visible = visibleProcesses(buildTree(procs), () => false);
    expect(visible.map((n) => n.pid)).toEqual([1, 2, 3, 4]);
  });

  it("omits the descendants of collapsed nodes", () => {
    const procs = [p(1, 0, "init"), p(2, 1, "a"), p(3, 2, "b"), p(4, 0, "other")];
    const visible = visibleProcesses(buildTree(procs), (node) => node.pid === 2);
    expect(visible.map((n) => n.pid)).toEqual([1, 2, 4]);
  });

  it("flattens a 50,000-deep chain without overflowing the call stack", () => {
    const visible = visibleProcesses(buildTree(chain(50_000)), () => false);
    expect(visible).toHaveLength(50_000);
    assert.ok(visible[0] !== undefined);
    expect(visible[0].depth).toBe(0);
    const last = visible[visible.length - 1];
    assert.ok(last !== undefined);
    expect(last.depth).toBe(49_999);
  });
});

// Rendering a few hundred jsdom rows under coverage instrumentation can exceed
// the 5s default test timeout on a loaded CI runner, so these heavy tests set
// their own generous ceiling.
const HEAVY_TREE_TIMEOUT = 20_000;

describe("ProcessDetail tree collapsing", () => {
  function chain(length: number): ProcessInfo[] {
    const procs: ProcessInfo[] = [];
    for (let i = 1; i <= length; i++) procs.push(p(i, i - 1, `cmd${i}`));
    return procs;
  }

  function renderProcesses(procs: ProcessInfo[]): void {
    getTaskProcessesMock.mockResolvedValue({ processes: procs });
    renderWithRouter(() => <ProcessDetail taskId="task-1" repo="repo" branch="main" taskPath="/task/task-1" />);
  }

  it("collapses through the process name and keeps that button mounted", async () => {
    renderProcesses([p(1, 0, "/sbin/init"), p(2, 1, "/usr/bin/bash"), p(3, 2, "/usr/bin/sleep 100")]);
    const toggle = await screen.findByRole("button", { name: "Collapse bash children (PID 2)" });
    expect(toggle).toHaveTextContent("bash");
    expect(screen.queryByRole("button", { name: /sleep children/ })).not.toBeInTheDocument();
    fireEvent.click(toggle);
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByText("sleep", { exact: true })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Expand bash children (PID 2)" })).toBe(toggle);
    fireEvent.click(toggle);
    expect(screen.getByText("sleep", { exact: true })).toBeInTheDocument();
    expect(toggle).toHaveAttribute("aria-expanded", "true");
  });

  it("collapses subtrees past the auto-collapse depth", { timeout: HEAVY_TREE_TIMEOUT }, async () => {
    renderProcesses(chain(200));

    expect((await screen.findAllByText("cmd26"))[0]).toBeInTheDocument();
    expect(screen.getAllByText("cmd25")[0]).toBeInTheDocument();
    expect(screen.queryByText("cmd27")).not.toBeInTheDocument();
    expect(screen.getAllByTitle("Expand children")).toHaveLength(1);
    expect(screen.getAllByTitle("Collapse children")).toHaveLength(25);

    fireEvent.click(screen.getByTitle("Expand children"));
    expect(screen.getAllByText("cmd27")[0]).toBeInTheDocument();
    expect(screen.queryByText("cmd28")).not.toBeInTheDocument();
    expect(screen.getAllByTitle("Collapse children")).toHaveLength(26);
  });

  it("expands and collapses every subtree from the toolbar", { timeout: HEAVY_TREE_TIMEOUT }, async () => {
    renderProcesses(chain(200));

    expect((await screen.findAllByText("cmd26"))[0]).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Expand all" }));
    expect(screen.getAllByText("cmd200")[0]).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "Collapse all" }));
    expect(screen.getAllByText("cmd1")[0]).toBeInTheDocument();
    expect(screen.queryByText("cmd2")).not.toBeInTheDocument();
  });

  it("renders a 20,000 process chain with a bounded row count", { timeout: HEAVY_TREE_TIMEOUT }, async () => {
    renderProcesses(chain(20_000));

    expect((await screen.findAllByText("cmd1"))[0]).toBeInTheDocument();
    expect(screen.getAllByText("cmd26")[0]).toBeInTheDocument();
    expect(screen.getByText(/^20\D?000 processes$/)).toBeInTheDocument();
    expect(screen.getAllByRole("row").length).toBeLessThan(100);
  });
});
