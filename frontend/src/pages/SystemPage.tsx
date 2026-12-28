// SystemPage refreshes whole-machine resource history from host health events.

import { loadCode } from "../codeLoad";
import { Show, Suspense, createEffect, createMemo, createSignal, lazy, on, onCleanup } from "solid-js";
import type { SystemStatsResp } from "@sdk/types.gen";

import { useAppState } from "../AppState";
import { api } from "../api";
import Alert from "../components/Alert";
import type { ResourceSample } from "../components/StatsCharts";
import type { ErrorMessage } from "@gomodedev/gomode/web/Errors";
import { errorMessage } from "../errors";
import styles from "./SystemPage.module.css";

const ResourceCharts = lazy(() =>
  loadCode(import("../components/StatsCharts")).then((m) => ({ default: m.ResourceCharts })),
);

export default function SystemPage() {
  const state = useAppState();
  const [data, setData] = createSignal<SystemStatsResp | null>(null);
  const [loadError, setLoadError] = createSignal<ErrorMessage | null>(null);
  const sampleTime = createMemo(() => state.serverHealth()?.time?.getTime());
  const samplingError = createMemo(() => {
    const health = state.serverHealth();
    // The health feed uses a warm-up status that the history response omits.
    const warning = health?.error ?? "";
    return !health?.time && warning === "Waiting for the first system sample" ? "" : warning;
  });
  const lifetime = new AbortController();
  onCleanup(() => lifetime.abort());
  let loading = false;
  let changed = false;
  const needsRefresh = () => {
    const snapshot = data();
    if (!snapshot || loadError()) return true;
    if (state.serverHealth() === null) return false;
    const latest = snapshot.samples.at(-1)?.time.getTime();
    const observed = sampleTime();
    // HTTP can already have a sample that has yet to reach the health stream.
    if (observed !== undefined && latest !== undefined && observed < latest) return false;
    return observed !== latest || samplingError() !== (snapshot.error ?? "");
  };
  const refresh = async () => {
    if (loading) {
      changed = true;
      return;
    }
    if (!needsRefresh()) return;
    loading = true;
    do {
      changed = false;
      try {
        const result = await api.getSystemStats(lifetime.signal);
        if (!lifetime.signal.aborted) {
          setData(result);
          setLoadError(null);
        }
      } catch (e: unknown) {
        if (!lifetime.signal.aborted) setLoadError(errorMessage(e, "load system utilization"));
      }
      // One fetch can cover several health events that arrived while it ran.
    } while (!lifetime.signal.aborted && changed && state.connected() && needsRefresh());
    loading = false;
  };
  createEffect(
    on([sampleTime, samplingError, state.connected], ([, , connected], previous) => {
      if (connected || !previous) void refresh();
    }),
  );
  const stats = createMemo<ResourceSample[]>((previous) => {
    const samples = data()?.samples ?? [];
    const last = samples.at(-1);
    // The collector only appends immutable samples and evicts the oldest.
    if (samples.length === previous.length && (!last || last.time.getTime() === previous.at(-1)?.ts)) {
      return previous;
    }
    return samples.map((s) => ({
      ts: s.time.getTime(),
      cpuPerc: (s.cpus ?? []).reduce((sum, cpu) => sum + cpu.usagePerc, 0),
      cpuCount: (s.cpus ?? []).length,
      cpuCeiling: null,
      cpuQuota: null,
      runtimeCPUs: null,
      memUsed: s.memUsed,
      memLimit: s.memTotal,
      memPerc: s.memPerc,
      netRx: s.netRx,
      netTx: s.netTx,
      blockRead: 0,
      blockWrite: 0,
      diskUsed: s.diskUsed,
      diskTotal: s.diskTotal,
    }));
  }, []);
  const retained = () => (stats().length > 0 ? " Shown samples may be out of date." : "");
  return (
    <section class={styles.page} aria-label="System">
      <Show when={loadError()}>
        {/* The next health event loads the samples again. */}
        {(error) => <Alert error={{ ...error(), text: `${error().text}${retained()}` }} />}
      </Show>
      <Show when={!loadError() && data()?.error}>
        {(cause) => {
          const error = () => errorMessage(cause(), "sample system utilization");
          return <Alert error={{ ...error(), text: `${error().text}${retained()}` }} />;
        }}
      </Show>
      <Show
        when={stats().length > 0}
        fallback={
          <Show when={!loadError()}>
            <p>Waiting for system samples…</p>
          </Show>
        }
      >
        <Suspense fallback={<p>Loading charts…</p>}>
          <ResourceCharts stats={stats()} scope="machine" />
        </Suspense>
      </Show>
    </section>
  );
}
