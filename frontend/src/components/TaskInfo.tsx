// Task metadata pane for launch config and runtime facts.

import { For, Index, Show, createEffect, createSignal, untrack, type JSX } from "solid-js";
import { A } from "@solidjs/router";
import TaskViewHeader from "./TaskViewHeader";
import TaskViewTitle from "./TaskViewTitle";

import type {
  TaskInfo as TaskInfoData,
  TaskInfoCacheMount,
  TaskInfoMount,
  TaskInfoRepo,
  UnmappedRepository,
} from "@sdk/types.gen";

import type { ErrorMessage } from "@gomodedev/gomode/web/Errors";
import { errorMessage } from "../errors";
import Alert from "./Alert";
import { UnmappedRepoBadge } from "./RepoStateIcons";
import RetryButton from "./RetryButton";
import Table from "./Table";
import styles from "./TaskInfo.module.css";
import { api } from "../api";
import { harnessLabel } from "../harnessLabels";
import { naturalCompare, orderRepos } from "../ordering";
import { unmappedRepoName } from "../unmappedRepos";

interface Props {
  taskId: string;
  repo: string;
  branch: string;
  taskPath: string;
  unmappedRepos?: readonly UnmappedRepository[];
  onTaskRefreshError?: (taskId: string, err: unknown) => boolean;
}

function value(v: string | number | boolean | undefined): string {
  if (v === undefined || v === "" || v === 0 || v === false) return "—";
  if (v === true) return "yes";
  return String(v);
}

function formatTime(date?: Date): string {
  return date ? date.toLocaleString(navigator.language) : "—";
}

function boolText(v?: boolean): string {
  return v ? "yes" : "no";
}

function readOnlyText(v?: boolean): string {
  return v ? "✅" : "—";
}

function compareText(a?: string, b?: string): number {
  return naturalCompare(a || "", b || "");
}

function sortedMounts(mounts?: TaskInfoMount[]): TaskInfoMount[] | undefined {
  return mounts
    ?.slice()
    .sort((a, b) => compareText(a.hostPath, b.hostPath) || compareText(a.containerPath, b.containerPath));
}

function sortedCaches(caches?: TaskInfoCacheMount[]): TaskInfoCacheMount[] | undefined {
  return caches?.slice().sort((a, b) => compareText(a.name, b.name) || compareText(a.containerPath, b.containerPath));
}

function runtimeText(recorded?: string, observed?: string): string {
  if (recorded && observed && recorded !== observed) return `${recorded} requested, ${observed} running`;
  return observed || recorded || "";
}

function imageText(recorded?: string, observed?: string): string {
  if (recorded && observed && recorded !== observed) return `${recorded} requested, ${observed} running`;
  return observed || recorded || "";
}

function cpuText(recorded?: number, observed?: number): string {
  const quota = observed === undefined ? "quota unknown" : observed === 0 ? "no explicit quota" : `${observed} CPUs`;
  return recorded && recorded !== observed ? `${recorded} requested, ${quota}` : quota;
}

function Field(props: { label: string; value?: string | number | boolean; code?: boolean }) {
  return (
    <>
      <div class={styles.label}>{props.label}</div>
      <div class={props.code ? styles.code : styles.value}>{value(props.value)}</div>
    </>
  );
}

function Section(props: { title: string; children: JSX.Element }) {
  return (
    <section class={styles.section}>
      <h2 class={styles.sectionTitle}>{props.title}</h2>
      {props.children}
    </section>
  );
}

function TaskLink(props: { id: string }) {
  return (
    <A class={`${styles.code} ${styles.taskLink}`} href={`/task/@${props.id}`}>
      {props.id}
    </A>
  );
}

function LineageRow(props: { label: string; id: string }) {
  return (
    <div class={styles.lineage}>
      <span class={styles.lineageGlyph} aria-hidden="true">
        ↳
      </span>
      <span>{props.label}</span>
      <TaskLink id={props.id} />
    </div>
  );
}

function MountTable(props: { mounts?: TaskInfoMount[]; empty: string }) {
  return (
    <Show when={(props.mounts?.length ?? 0) > 0} fallback={<div class={styles.empty}>{props.empty}</div>}>
      <Table align="labels" label="Mounted paths">
        <thead>
          <tr>
            <th scope="col">Host path</th>
            <th scope="col">Runtime path</th>
            <th scope="col">Read-only</th>
          </tr>
        </thead>
        <tbody>
          <For each={sortedMounts(props.mounts)}>
            {(m) => (
              <tr>
                <td class={styles.pathCell}>{m.hostPath || "—"}</td>
                <td class={styles.pathCell}>{m.containerPath || "—"}</td>
                <td>{readOnlyText(m.readOnly)}</td>
              </tr>
            )}
          </For>
        </tbody>
      </Table>
    </Show>
  );
}

function CacheTable(props: { caches?: TaskInfoCacheMount[] }) {
  return (
    <Show when={(props.caches?.length ?? 0) > 0} fallback={<div class={styles.empty}>No caches</div>}>
      <Table align="labels" label="Mounted caches">
        <thead>
          <tr>
            <th scope="col">Name</th>
            <th scope="col">Description</th>
            <th scope="col">Host path</th>
            <th scope="col">Runtime path</th>
            <th scope="col">Flags</th>
          </tr>
        </thead>
        <tbody>
          <For each={sortedCaches(props.caches)}>
            {(c) => {
              const flags = () =>
                [c.readOnly ? "read-only snapshot" : "", c.shallow ? "shallow copy" : ""].filter(Boolean).join(", ") ||
                "—";
              return (
                <tr>
                  <td>{c.name || "—"}</td>
                  <td>{c.description || "—"}</td>
                  <td class={styles.pathCell}>{c.hostPath || "—"}</td>
                  <td class={styles.pathCell}>{c.containerPath || "—"}</td>
                  <td>{flags()}</td>
                </tr>
              );
            }}
          </For>
        </tbody>
      </Table>
    </Show>
  );
}

// RemoteLink links a remote that a browser can open. The agent controls the
// remote of an unmapped repository, so any other scheme stays text.
function RemoteLink(props: { url?: string }) {
  return (
    <Show when={/^https?:\/\//i.test(props.url ?? "")} fallback={props.url || "—"}>
      <a class={styles.taskLink} href={props.url} target="_blank" rel="noopener">
        {props.url}
      </a>
    </Show>
  );
}

// RepoTable lists the task's repositories, then the unmapped ones in the runtime.
function RepoTable(props: { repos?: TaskInfoRepo[]; unmapped?: readonly UnmappedRepository[] }) {
  return (
    <Show
      when={(props.repos?.length ?? 0) + (props.unmapped?.length ?? 0) > 0}
      fallback={<div class={styles.empty}>No repositories</div>}
    >
      <Table align="labels" label="Task repositories">
        <thead>
          <tr>
            <th scope="col">Name</th>
            <th scope="col">Base</th>
            <th scope="col">Branch</th>
            <th scope="col">Git root</th>
            <th scope="col">Runtime path</th>
            <th scope="col">Remote</th>
          </tr>
        </thead>
        <tbody>
          <For each={orderRepos(props.repos ?? [], (r) => r.name)}>
            {(r) => (
              <tr>
                <td>{r.name}</td>
                <td>{r.baseBranch || "—"}</td>
                <td>{r.branch || "—"}</td>
                <td class={styles.pathCell}>{r.gitRoot || "—"}</td>
                <td class={styles.pathCell}>{r.containerPath || "—"}</td>
                <td class={styles.pathCell}>
                  <RemoteLink url={r.remoteURL} />
                </td>
              </tr>
            )}
          </For>
          {/* Index keeps each row's tooltip and focus across task snapshots. */}
          <Index each={props.unmapped}>
            {(r) => (
              <tr>
                <td>
                  <UnmappedRepoBadge repo={r()} />
                  {unmappedRepoName(r())}
                </td>
                <td>—</td>
                <td>{r().branch || "—"}</td>
                <td class={styles.pathCell}>—</td>
                <td class={styles.pathCell}>{r().containerPath}</td>
                <td class={styles.pathCell}>
                  <RemoteLink url={r().url} />
                </td>
              </tr>
            )}
          </Index>
        </tbody>
      </Table>
    </Show>
  );
}

function cacheRows(data: TaskInfoData): TaskInfoCacheMount[] | undefined {
  return (data.observed?.caches?.length ?? 0) > 0 ? data.observed?.caches : data.recorded.caches;
}

export default function TaskInfo(props: Props) {
  const [info, setInfo] = createSignal<TaskInfoData | null>(null);
  const [error, setError] = createSignal<ErrorMessage | null>(null);
  const [loading, setLoading] = createSignal(false);

  async function load(id: string) {
    const onTaskRefreshError = props.onTaskRefreshError;
    setLoading(true);
    try {
      const loaded = await api.getTaskInfo(id);
      if (id !== props.taskId) return;
      setInfo(loaded);
      setError(null);
    } catch (err: unknown) {
      if (!onTaskRefreshError?.(id, err) && id === props.taskId) setError(errorMessage(err, "load task info"));
    } finally {
      if (id === props.taskId) setLoading(false);
    }
  }
  createEffect(() => {
    const id = props.taskId;
    setInfo(null);
    setError(null);
    void untrack(() => load(id));
  });

  return (
    <div class={styles.container}>
      <TaskViewHeader taskPath={props.taskPath} label="Task info controls">
        <TaskViewTitle name="Info" repo={props.repo} branch={props.branch} />
      </TaskViewHeader>
      <div class={styles.content}>
        <Show when={error()}>
          {(message) => (
            <Alert
              actions={
                <RetryButton label="Retry task info" pending={loading()} onRetry={() => void load(props.taskId)} />
              }
              error={message()}
            />
          )}
        </Show>
        <Show
          when={info()}
          keyed
          fallback={
            <Show when={!error()}>
              <div class={styles.loading}>Loading task info...</div>
            </Show>
          }
        >
          {(data) => (
            <>
              <Section title="Overview">
                <div class={styles.grid}>
                  <Field label="Task ID" value={data.id} code />
                  <Field label="State" value={data.recorded.state} />
                  <Field label="Started" value={formatTime(data.recorded.startedAt)} />
                  <Field label="Harness" value={harnessLabel(data.recorded.harness)} />
                  <Field label="Requested model" value={data.recorded.requestedModel} code />
                  <Field label="Requested effort" value={data.recorded.requestedEffort} />
                  <Field label="Reported model" value={data.recorded.reportedModel} code />
                  <Field label="Reported effort" value={data.recorded.reportedEffort} />
                  <Field label="Agent version" value={data.recorded.agentVersion} code />
                  <Field label="Session ID" value={data.recorded.sessionID} code />
                </div>
              </Section>

              <Show when={data.recorded.parentTaskID || data.recorded.forkedFromTaskID}>
                <Section title="Lineage">
                  <Show
                    when={
                      data.recorded.forkedFromTaskID !== data.recorded.parentTaskID
                        ? data.recorded.forkedFromTaskID
                        : undefined
                    }
                    keyed
                  >
                    {(sourceID) => <LineageRow label="Forked from" id={sourceID} />}
                  </Show>
                  <Show when={data.recorded.parentTaskID} keyed>
                    {(parentID) => <LineageRow label="Child of" id={parentID} />}
                  </Show>
                </Section>
              </Show>

              <Section title="Runtime">
                <div class={styles.grid}>
                  <Field
                    label="Runtime"
                    value={runtimeText(
                      data.recorded.runtime.runtimeName,
                      data.observed?.runtimeName || data.observed?.runtime,
                    )}
                  />
                  <Field label="Instance" value={data.recorded.runtime.id} code />
                  <Field label="State" value={data.observed?.state || data.recorded.state} />
                  <Field label="Image" value={imageText(data.recorded.baseImage, data.observed?.imageRef)} code />
                  <Field label="Image ID" value={data.observed?.imageID} code />
                  <Field label="OS" value={runtimeText(data.recorded.containerOS, data.observed?.os)} code />
                  <Field
                    label="CPU architecture"
                    value={runtimeText(data.recorded.containerCPUArchitecture, data.observed?.cpuArchitecture)}
                    code
                  />
                  <Field
                    label="CPU quota"
                    value={cpuText(data.recorded.maxCPUs, data.observed ? (data.observed.cpuLimit ?? 0) : undefined)}
                  />
                  <Field label="Tailscale" value={boolText(data.recorded.capabilities.tailscale)} />
                  <Field label="USB" value={boolText(data.recorded.capabilities.usb)} />
                  <Field label="Display" value={boolText(data.recorded.capabilities.display)} />
                  <Field label="Sudo" value={boolText(data.recorded.capabilities.sudo)} />
                  <Field label="GitHub token injected" value={boolText(data.recorded.capabilities.gitHubToken)} />
                  <Field label="CAIC MCP delegation" value={boolText(data.recorded.caicMCP)} />
                </div>
              </Section>

              <Section title="Repositories">
                <RepoTable repos={data.recorded.repos} unmapped={props.unmappedRepos} />
              </Section>
              <Section title="Caches">
                <CacheTable caches={cacheRows(data)} />
              </Section>
              <Section title="Mounted paths">
                <MountTable mounts={data.observed?.mounts} empty="No mounted paths" />
              </Section>
              <Show when={(data.warnings?.length ?? 0) > 0}>
                <Section title="Diagnostics">
                  <ul class={styles.warningList}>
                    <For each={data.warnings}>{(w) => <li>{w}</li>}</For>
                  </ul>
                </Section>
              </Show>
            </>
          )}
        </Show>
      </div>
    </div>
  );
}
