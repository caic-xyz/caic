// Process trees with true-depth indentation, clickable names, aligned actions, and two-line commands to copy.
// Processes are displayed as a tree grouped by parent/child PID relationships.
// The tree is built and flattened iteratively, and subtrees below
// AUTO_COLLAPSE_DEPTH start collapsed, so an unusually deep or cyclic process
// chain cannot overflow the render stack or mount tens of thousands of rows.
// Exports buildTree, visibleProcesses, and ProcessNode for unit testing.

import { createSignal, createEffect, createMemo, For, Show, onMount, onCleanup } from "solid-js";
import TaskViewHeader from "./TaskViewHeader";
import TaskViewTitle from "./TaskViewTitle";
import ActionButton from "./ActionButton";
import CheckIcon from "@material-symbols/svg-400/outlined/check.svg?solid";
import ChevronRightIcon from "@material-symbols/svg-400/outlined/chevron_right.svg?solid";
import CopyIcon from "@material-symbols/svg-400/outlined/content_copy.svg?solid";

import type { ProcessInfo } from "@sdk/types.gen";

import { formatBytes, formatElapsed, formatTime } from "../formatting";
import type { ErrorMessage } from "@gomodedev/gomode/web/Errors";
import { errorMessage } from "../errors";
import { copyText } from "../clipboard";
import Alert from "./Alert";
import RetryButton from "./RetryButton";
import Table from "./Table";
import styles from "./ProcessDetail.module.css";
import { api } from "../api";

// AUTO_COLLAPSE_DEPTH is the tree depth at which subtrees start collapsed. A
// container can hold tens of thousands of processes in one parent chain, and
// painting every level eagerly makes the page unusable.
const AUTO_COLLAPSE_DEPTH = 25;

// CollapseMode is the tree-wide collapse override selected by the toolbar.
type CollapseMode = "default" | "expanded" | "collapsed";

// ProcessContinuation shares an ancestor's still-open sibling lane between descendants.
interface ProcessContinuation {
  column: number;
  parent: ProcessContinuation | null;
}

// ProcessNode extends ProcessInfo with hierarchy and shared graph continuation lanes.
export interface ProcessNode extends ProcessInfo {
  children: ProcessNode[];
  // depth is the node's distance from its root, assigned by buildTree.
  depth: number;
  lastChild: boolean;
  continuations: ProcessContinuation | null;
}

// resolvedParents returns the effective parent PID for every process. The
// parent link of the lowest PID in a parent cycle is replaced with 0: a real
// process table is acyclic, but PID reuse can make a snapshot look cyclic, and
// the tree must stay finite.
function resolvedParents(byPID: ReadonlyMap<number, ProcessNode>): Map<number, number> {
  const parent = new Map<number, number>();
  for (const node of byPID.values()) {
    parent.set(node.pid, byPID.has(node.ppid) ? node.ppid : 0);
  }
  const settled = new Set<number>();
  for (const start of byPID.keys()) {
    if (settled.has(start)) continue;
    const path: number[] = [];
    const onPath = new Set<number>();
    let cur = start;
    for (;;) {
      if (onPath.has(cur)) {
        // Cut the cycle at its lowest PID so the cycle keeps a single root.
        const cycle = path.slice(path.indexOf(cur));
        let cut = cur;
        for (const pid of cycle) {
          if (pid < cut) cut = pid;
        }
        parent.set(cut, 0);
        break;
      }
      if (settled.has(cur)) break;
      onPath.add(cur);
      path.push(cur);
      const next = parent.get(cur) ?? 0;
      if (next === 0) break;
      cur = next;
    }
    for (const pid of path) settled.add(pid);
  }
  return parent;
}

// assignTreeLayout labels actual depths and shares ancestor lanes without copying
// ever-longer prefixes. Only rendered rows enumerate these persistent links.
function assignTreeLayout(roots: ProcessNode[]): void {
  const queue: ProcessNode[] = [...roots];
  for (const node of queue) {
    const continuations =
      node.depth > 0 && !node.lastChild ? { column: node.depth - 1, parent: node.continuations } : node.continuations;
    for (const [j, child] of node.children.entries()) {
      child.depth = node.depth + 1;
      child.lastChild = j === node.children.length - 1;
      child.continuations = continuations;
      queue.push(child);
    }
  }
}

// buildTree builds a tree from a flat process list using pid/ppid
// relationships. Roots are processes whose parent is absent from the list,
// plus the process that breaks a parent cycle.
export function buildTree(procs: ProcessInfo[]): ProcessNode[] {
  const byPID = new Map<number, ProcessNode>();
  for (const proc of procs) {
    byPID.set(proc.pid, { ...proc, children: [], depth: 0, lastChild: true, continuations: null });
  }
  const parent = resolvedParents(byPID);
  const roots: ProcessNode[] = [];
  for (const node of byPID.values()) {
    const ppid = parent.get(node.pid) ?? 0;
    const parentNode = ppid === 0 ? undefined : byPID.get(ppid);
    if (parentNode) {
      parentNode.children.push(node);
    } else {
      roots.push(node);
    }
  }
  assignTreeLayout(roots);
  return roots;
}

// visibleProcesses flattens the tree depth-first for rendering and omits the
// descendants of collapsed nodes. It returns the stable ProcessNode identities
// so <For> reuses existing rows, and it is iterative so any tree depth renders
// without growing the call stack.
export function visibleProcesses(roots: ProcessNode[], isCollapsed: (node: ProcessNode) => boolean): ProcessNode[] {
  const visible: ProcessNode[] = [];
  const stack = [...roots].reverse();
  while (stack.length > 0) {
    const node = stack.pop();
    if (node === undefined) break;
    visible.push(node);
    if (isCollapsed(node)) continue;
    for (let i = node.children.length - 1; i >= 0; i--) {
      const child = node.children[i];
      if (!child) throw new Error("Missing process child");
      stack.push(child);
    }
  }
  return visible;
}

// State color mapping for process state characters.
function stateColor(state: string): string {
  switch (state) {
    case "R":
      return "var(--color-success)";
    case "D":
    case "Z":
      return "var(--color-danger)";
    case "T":
      return "var(--color-warning-text)";
    default:
      return "var(--color-text-muted)";
  }
}

interface Props {
  taskId: string;
  repo: string;
  branch: string;
  taskPath: string;
  onTaskRefreshError?: (taskId: string, err: unknown) => boolean;
}

interface RowProps {
  node: ProcessNode;
  collapsed: boolean;
  onToggle: (node: ProcessNode) => void;
  signallingPid: () => number | null;
  now: () => number;
  todayOnly: boolean;
  onSignal: (node: ProcessNode, sig: "SIGTERM" | "SIGKILL") => void;
  // onCopy copies the full command and reports whether it succeeded.
  onCopy: (node: ProcessNode) => Promise<boolean>;
}

function processName(node: ProcessNode): string {
  const executable = node.command.trim().match(/^\S*/)?.[0] ?? "";
  return executable.slice(executable.lastIndexOf("/") + 1);
}

// ElidedText shows text that its class cuts, and shows it in full on hover only when cut.
function ElidedText(props: { class: string; text: string }) {
  const [cut, setCut] = createSignal(false);
  return (
    <span
      class={props.class}
      title={cut() ? props.text : undefined}
      onPointerEnter={({ currentTarget: el }) =>
        setCut(el.scrollWidth > el.clientWidth || el.scrollHeight > el.clientHeight)
      }
    >
      {props.text}
    </span>
  );
}

function ProcessRow(props: RowProps) {
  const [copied, setCopied] = createSignal(false);
  let copiedTimer: ReturnType<typeof setTimeout> | undefined;
  onCleanup(() => clearTimeout(copiedTimer));
  const copy = async () => {
    if (!(await props.onCopy(props.node))) return;
    setCopied(true);
    clearTimeout(copiedTimer);
    copiedTimer = setTimeout(() => setCopied(false), 1500);
  };
  const hasChildren = () => props.node.children.length > 0;
  const name = () => processName(props.node);

  const continuationColumns = () => {
    const columns: number[] = [];
    for (let lane = props.node.continuations; lane !== null; lane = lane.parent) {
      columns.push(lane.column);
    }
    return columns;
  };

  return (
    <tr>
      <td class={styles.processCell} style={{ "--tree-depth": `${props.node.depth}` }}>
        <span class={styles.treeLines} data-testid="process-graph" aria-hidden="true">
          <For each={continuationColumns()}>
            {(column) => (
              <span class={`${styles.treeLane} ${styles.treeStem}`} style={{ "--tree-column": `${column}` }} />
            )}
          </For>
          <Show when={props.node.depth > 0}>
            <span
              class={`${styles.treeLane} ${styles.treeStem} ${styles.treeBranch} ${props.node.lastChild ? styles.treeEnd : ""}`}
              data-testid="process-parent-lane"

              style={{ "--tree-column": `${props.node.depth - 1}` }}
            />
          </Show>
          <Show when={hasChildren() && !props.collapsed}>
            <span
              class={`${styles.treeLane} ${styles.treeStem} ${styles.treeChildStem}`}
              data-testid="process-child-lane"
              style={{ "--tree-column": `${props.node.depth}` }}
            />
          </Show>
        </span>
        <div class={styles.processName}>
          <Show when={props.node.depth > 0}>
            <span class={styles.treeSpace} aria-hidden="true" />
          </Show>
          <Show when={hasChildren()} fallback={<ElidedText class={styles.nameText} text={name()} />}>
            <button
              class={styles.processToggle}
              onClick={() => props.onToggle(props.node)}
              aria-expanded={!props.collapsed}
              aria-label={`${props.collapsed ? "Expand" : "Collapse"} ${name()} children (PID ${props.node.pid})`}
              title={props.collapsed ? "Expand children" : "Collapse children"}
            >
              <ElidedText class={styles.nameText} text={name()} />
              <span class={`${styles.disclosure} ${!props.collapsed ? styles.expanded : ""}`} aria-hidden="true">
                <ChevronRightIcon width={12} height={12} />
              </span>
            </button>
          </Show>
        </div>
      </td>
      <td>
        <div class={styles.actionsRow}>
          <button
            class={styles.signalBtn}
            onClick={() => props.onSignal(props.node, "SIGTERM")}
            disabled={props.signallingPid() === props.node.pid}
            title="Send SIGTERM (graceful termination)"
          >
            TERM
          </button>
          <button
            class={`${styles.signalBtn} ${styles.signalKill}`}
            onClick={() => props.onSignal(props.node, "SIGKILL")}
            disabled={props.signallingPid() === props.node.pid}
            title="Send SIGKILL (force kill)"
          >
            KILL
          </button>
        </div>
      </td>
      <td>{props.node.pid}</td>
      <td>{props.node.pgrp}</td>
      <td>{props.node.user}</td>
      <td>
        <span class={styles.state} style={{ "--state-color": stateColor(props.node.state) }}>
          {props.node.state}
        </span>
      </td>
      <td>{props.node.priority}</td>
      <td>{props.node.nice}</td>
      <td>{props.node.threads}</td>
      <td>{props.node.openFDs ?? "—"}</td>
      <td>{props.node.cpu.toFixed(1)}</td>
      <td>{props.node.mem.toFixed(1)}</td>
      <td>{formatBytes(props.node.rssBytes)}</td>
      <td>{formatElapsed(props.node.cpuTime * 1000)}</td>
      <td title={formatTime(props.node.startedAt)}>
        {props.todayOnly
          ? props.node.startedAt.toLocaleTimeString(navigator.language)
          : formatTime(props.node.startedAt)}
      </td>
      <td>{formatElapsed(props.now() - props.node.startedAt.getTime())}</td>
      <td class={styles.commandCell}>
        <div class={styles.command}>
          <ElidedText class={styles.commandText} text={props.node.command} />
          <ActionButton
            class={styles.copyBtn}
            label={`Copy command of ${name()} (PID ${props.node.pid})`}
            title="Copy command"
            onClick={() => void copy()}
          >
            <Show when={copied()} fallback={<CopyIcon width={14} height={14} />}>
              <CheckIcon width={14} height={14} class={styles.copied} />
            </Show>
          </ActionButton>
        </div>
      </td>
    </tr>
  );
}

export default function ProcessDetail(props: Props) {
  const [processes, setProcesses] = createSignal<ProcessInfo[] | null>(null);
  const [error, setError] = createSignal<ErrorMessage | null>(null);
  const [actionError, setActionError] = createSignal<ErrorMessage | null>(null);
  const [loading, setLoading] = createSignal(true);
  const [signallingPid, setSignallingPid] = createSignal<number | null>(null);
  const [now, setNow] = createSignal(Date.now());
  const [collapsed, setCollapsed] = createSignal<ReadonlyMap<number, boolean>>(new Map());
  const [collapseMode, setCollapseMode] = createSignal<CollapseMode>("default");

  const tree = createMemo(() => {
    const procs = processes();
    return procs ? buildTree(procs) : null;
  });

  const total = () => processes()?.length ?? 0;
  const today = createMemo(() => new Date(now()).toDateString());
  const todayOnly = createMemo(() => {
    const date = today();
    return processes()?.every((proc) => proc.startedAt.toDateString() === date) ?? false;
  });

  // isCollapsed resolves a node's collapse state: an explicit per-node override
  // wins, then the toolbar mode, then the depth-based default.
  const isCollapsed = (node: ProcessNode): boolean => {
    const override = collapsed().get(node.pid);
    if (override !== undefined) return override;
    if (collapseMode() === "expanded") return false;
    if (collapseMode() === "collapsed") return true;
    return node.depth >= AUTO_COLLAPSE_DEPTH;
  };

  const visible = createMemo(() => {
    const roots = tree();
    return roots ? visibleProcesses(roots, isCollapsed) : [];
  });

  const toggleCollapsed = (node: ProcessNode) => {
    const next = !isCollapsed(node);
    const overrides = new Map(collapsed());
    overrides.set(node.pid, next);
    setCollapsed(overrides);
  };

  const expandAll = () => {
    setCollapsed(new Map());
    setCollapseMode("expanded");
  };

  const collapseAll = () => {
    setCollapsed(new Map());
    setCollapseMode("collapsed");
  };

  const refresh = async () => {
    const id = props.taskId;
    const onTaskRefreshError = props.onTaskRefreshError;
    setLoading(true);
    try {
      const resp = await api.getTaskProcesses(id);
      setProcesses(resp.processes);
      setError(null);
    } catch (e: unknown) {
      if (!onTaskRefreshError?.(id, e)) setError(errorMessage(e, "load the processes"));
    } finally {
      setLoading(false);
    }
  };

  createEffect(() => {
    void refresh();
  });

  onMount(() => {
    const interval = setInterval(() => setNow(Date.now()), 1000);
    onCleanup(() => clearInterval(interval));
  });

  const handleSignal = async (node: ProcessNode, sig: "SIGTERM" | "SIGKILL") => {
    const pid = node.pid;
    if (sig === "SIGKILL" && !window.confirm(`Kill process?\n\n${processName(node)} (PID ${pid})`)) return;
    const id = props.taskId;
    const onTaskRefreshError = props.onTaskRefreshError;
    setSignallingPid(pid);
    setActionError(null);
    try {
      await api.signalProcess(id, String(pid), { signal: sig });
      await refresh();
    } catch (e: unknown) {
      if (!onTaskRefreshError?.(id, e)) setActionError(errorMessage(e, `send ${sig} to process ${pid}`));
    } finally {
      setSignallingPid(null);
    }
  };

  const handleCopy = async (node: ProcessNode): Promise<boolean> => {
    setActionError(null);
    try {
      await copyText(node.command);
      return true;
    } catch (e: unknown) {
      setActionError(errorMessage(e, "copy the command"));
      return false;
    }
  };

  return (
    <div class={styles.container}>
      <TaskViewHeader taskPath={props.taskPath} label="Process controls">
        <TaskViewTitle name="Processes" repo={props.repo} branch={props.branch} />
      </TaskViewHeader>
      <Show when={!loading() && !error() && total() > 0}>
        <div class={styles.toolbar}>
          <span class={styles.processCount}>{total().toLocaleString(navigator.language)} processes</span>
          <button class={styles.toolbarBtn} onClick={expandAll}>
            Expand all
          </button>
          <button class={styles.toolbarBtn} onClick={collapseAll}>
            Collapse all
          </button>
        </div>
      </Show>
      <div class={styles.content}>
        <Show when={loading() && !error()}>
          <div class={styles.loading}>Loading processes...</div>
        </Show>
        <Show when={error()}>
          {(message) => (
            <Alert
              actions={<RetryButton label="Retry processes" pending={loading()} onRetry={() => void refresh()} />}
              error={message()}
            />
          )}
        </Show>
        <Show when={actionError()}>{(message) => <Alert error={message()} />}</Show>
        <Show when={!loading() && !error()}>
          <Show when={tree()} keyed fallback={<div class={styles.empty}>No running processes</div>}>
            {(roots) => (
              <Show when={roots.length > 0} fallback={<div class={styles.empty}>No running processes</div>}>
                <Table align="labels" class={styles.scroller} label="Running processes">
                  <thead>
                    <tr>
                      <th scope="col">PROCESS</th>
                      <th scope="col">ACTIONS</th>
                      <th scope="col">PID</th>
                      <th scope="col">PGRP</th>
                      <th scope="col">USER</th>
                      <th scope="col">S</th>
                      <th scope="col">PRI</th>
                      <th scope="col">NI</th>
                      <th scope="col">THREADS</th>
                      <th scope="col">FDS</th>
                      <th scope="col" title="CPU use averaged over the process lifetime">
                        CPU AVG %
                      </th>
                      <th scope="col">MEM</th>
                      <th scope="col">RSS</th>
                      <th scope="col">CPU TIME</th>
                      <th scope="col">STARTED</th>
                      <th scope="col">AGE</th>
                      <th scope="col">COMMAND</th>
                    </tr>
                  </thead>
                  <tbody>
                    <For each={visible()}>
                      {(node) => (
                        <ProcessRow
                          node={node}
                          collapsed={isCollapsed(node)}
                          onToggle={toggleCollapsed}
                          signallingPid={signallingPid}
                          now={now}
                          todayOnly={todayOnly()}
                          onSignal={handleSignal}
                          onCopy={handleCopy}
                        />
                      )}
                    </For>
                  </tbody>
                </Table>
              </Show>
            )}
          </Show>
        </Show>
      </div>
    </div>
  );
}
