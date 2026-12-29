// SettingsForm presents autosaved harness compaction, container, storage, automation, and server settings, and the Tailscale token and tags.

import { useSearchParams } from "@solidjs/router";
import {
  createEffect,
  createMemo,
  createSignal,
  createUniqueId,
  For,
  Match,
  onCleanup,
  Show,
  Switch,
  type Accessor,
  type Setter,
} from "solid-js";

import type {
  CacheMappingResp,
  CacheSize,
  Harness,
  HarnessInfo,
  HarnessSettings,
  ImageRefreshStatus,
  OAuthGrantResp,
  MountMappingResp,
  Platform,
  RuntimeInfo,
  RuntimeSettings,
  TailscaleKeyResp,
  UpdatePreferencesReq,
  VersionResp,
  WellKnownCachesResp,
} from "@sdk/types.gen";
import CloudDoneIcon from "@material-symbols/svg-400/outlined/cloud_done.svg?solid";
import CloudOffIcon from "@material-symbols/svg-400/outlined/cloud_off.svg?solid";
import CloudUploadIcon from "@material-symbols/svg-400/outlined/cloud_upload.svg?solid";
import EditNoteIcon from "@material-symbols/svg-400/outlined/edit_note.svg?solid";
import RefreshIcon from "@material-symbols/svg-400/outlined/refresh.svg?solid";
import type { AppStore, ImageRefresh } from "../AppState";
import Button from "./Button";
import ActionButton from "./ActionButton";
import Alert from "./Alert";
import RetryButton from "./RetryButton";
import SettingsMappings, { containerSortPath } from "./SettingsMappings";

import { formatDuration, parseDuration } from "../duration";
import type { ErrorMessage } from "@gomodedev/gomode/web/Errors";
import { errorMessage } from "../errors";
import { formatTime } from "../formatting";
import {
  createTailscaleKey,
  formatRemaining,
  parseTags,
  TAILSCALE_KEYS_URL,
  TAILSCALE_TAGS_URL,
} from "../tailscaleKey";
import { harnessLabel } from "../harnessLabels";

import styles from "./SettingsForm.module.css";

type SettingsOverrides = Partial<UpdatePreferencesReq["settings"]>;

interface SettingsFormProps {
  selectedImage: Accessor<string>;
  setSelectedImage: Setter<string>;
  harnessSettings: Accessor<Required<HarnessSettings>>;
  setHarnessSettings: Setter<Required<HarnessSettings>>;
  runtimeSettings: Accessor<Record<string, RuntimeSettings | undefined>>;
  updateRuntimeSettings: (name: string, settings: Partial<RuntimeSettings>) => void;
  purgeDelay: Accessor<number>;
  setPurgeDelay: Setter<number>;
  mirrorGitTags: Accessor<boolean | null>;
  setMirrorGitTags: Setter<boolean | null>;
  runtimes: Accessor<RuntimeInfo[]>;
  harnesses: Accessor<HarnessInfo[]>;
  selectedRuntimeName: Accessor<string>;
  setSelectedRuntimeName: (runtimeName: string) => void;
  wellKnownCaches: Accessor<Record<string, boolean | undefined>>;
  setWellKnownCaches: Setter<Record<string, boolean | undefined>>;
  wellKnownCachesList: Accessor<NonNullable<WellKnownCachesResp["wellKnown"]>>;
  wellKnownCacheSizes: Accessor<Record<string, CacheSize | undefined>>;
  cacheMappings: Accessor<CacheMappingResp[]>;
  setCacheMappings: Setter<CacheMappingResp[]>;
  customMounts: Accessor<MountMappingResp[]>;
  setCustomMounts: Setter<MountMappingResp[]>;
  settingsError: Accessor<ErrorMessage | null>;
  settingsSaveState: AppStore["settingsSaveState"];
  markSettingsDraft: AppStore["markSettingsDraft"];
  autoFixCI: Accessor<boolean>;
  setAutoFixCI: Setter<boolean>;
  autoFixPR: Accessor<boolean>;
  setAutoFixPR: Setter<boolean>;
  mcpOAuthAvailable: Accessor<boolean>;
  oauthGrants: Accessor<OAuthGrantResp[]>;
  oauthGrantError: Accessor<ErrorMessage | null>;
  loadOAuthGrants: () => Promise<void>;
  oauthRevokeError: AppStore["oauthRevokeError"];
  revokingOAuthGrantID: Accessor<string | null>;
  revokeOAuthClientGrant: (grantID: string) => Promise<void>;
  /** Whether to offer server updates and explain why a check for them failed. */
  isAdmin: Accessor<boolean>;
  versionInfo: Accessor<VersionResp | null>;
  versionCheckError: Accessor<ErrorMessage | null>;
  checkingUpdate: Accessor<boolean>;
  updating: Accessor<boolean>;
  updateStatus: Accessor<string>;
  updateError: Accessor<ErrorMessage | null>;
  refreshingHarness: Accessor<Harness | null>;
  modelRefreshStatus: AppStore["modelRefreshStatus"];
  imageRefresh: AppStore["imageRefresh"];
  startImageRefresh: (runtimeName: string) => Promise<void>;
  saveSettings: (overrides?: SettingsOverrides) => Promise<void>;
  checkForUpdate: () => Promise<void>;
  triggerServerUpdate: () => Promise<void>;
  refreshAvailableModels: (harness: Harness) => Promise<void>;
  applyTailscaleKey: (status: TailscaleKeyResp) => void;
}

/** imageRefreshText describes a running or finished image refresh; empty when there is none to describe. */
function imageRefreshText(status: ImageRefreshStatus): string {
  switch (status.state) {
    case "running":
      return status.scheduled
        ? "Scheduled image warmup is running on this runtime…"
        : "Refreshing image and coding agents…";
    case "succeeded":
      return "Image and coding agents refreshed. New tasks will use the updated image.";
    case "idle":
    case "failed":
      return "";
  }
}

function imageRefreshError(refresh: ImageRefresh): ErrorMessage | null {
  if (refresh.startError) return refresh.startError;
  return refresh.status.state === "failed" ? errorMessage(refresh.status.error ?? "", "refresh the image") : null;
}

export default function SettingsForm(props: SettingsFormProps) {
  const modelRefreshError = () => {
    const status = props.modelRefreshStatus();
    return status?.state === "error" ? status.error : null;
  };
  const modelRefreshMessage = () => {
    const status = props.modelRefreshStatus();
    return status?.state === "success" ? status.message : null;
  };
  const [search] = useSearchParams();
  const section = () => (search.section === "storage" || search.section === "server" ? search.section : "general");
  const drafts = new Set<HTMLInputElement>();
  // Track DOM drafts too: invalid durations and unblurred fields are not yet
  // represented in the preference payload. Section changes discard those DOM drafts.
  createEffect(() => {
    section();
    drafts.clear();
    props.markSettingsDraft(false);
  });
  onCleanup(() => props.markSettingsDraft(false));
  const tailscale = createTailscaleKey((status) => props.applyTailscaleKey(status));
  createEffect(() => {
    if (section() === "server") void tailscale.load();
  });
  const [tailscaleDraft, setTailscaleDraft] = createSignal("");
  // null until edited, so the field follows the saved tags.
  const [tagsDraft, setTagsDraft] = createSignal<string | null>(null);
  const tailscaleSummary = (st: TailscaleKeyResp): string => {
    const origin = st.source === "saved" ? "saved here" : "from TAILSCALE_API_KEY";
    if (st.error) return `${origin}.`;
    if (!st.expiresAt) return `${origin}, never expires.`;
    return `${origin}, expires ${formatRemaining(st.expiresAt.getTime(), Date.now())} (${formatTime(st.expiresAt)}).`;
  };
  const saveLabel = () =>
    props.settingsError()
      ? "Settings not saved"
      : props.settingsSaveState() === "dirty"
        ? "Unsaved settings"
        : props.settingsSaveState() === "saving"
          ? "Saving settings…"
          : props.settingsSaveState() === "saved"
            ? "Settings saved"
            : "";
  const compactionHarnesses = () =>
    props
      .harnesses()
      .filter((h): h is HarnessInfo & { name: "claude" | "codex" } => h.name === "claude" || h.name === "codex");
  const budgetHarnesses = () =>
    props
      .harnesses()
      .filter((h): h is HarnessInfo & { name: "pi" | "opencode" } => h.name === "pi" || h.name === "opencode");
  const saveHarnessSettings = (harnesses: Required<HarnessSettings>) => {
    props.setHarnessSettings(harnesses);
    void props.saveSettings({ harnesses });
  };
  const BudgetField = (field: {
    label: string;
    description: string;
    value: number | null;
    save: (value: number | null) => void;
  }) => {
    const descriptionId = createUniqueId();
    return (
      <label class={styles.settingsLabel}>
        {field.label}
        <input
          type="number"
          class={styles.settingsInput}
          aria-label={field.label}
          aria-describedby={`settings-compaction-description ${descriptionId}`}
          min="0"
          max="2147483647"
          step="1"
          placeholder="Harness default"
          value={field.value ?? ""}
          onBlur={(e) => {
            const input = e.currentTarget;
            if (!drafts.has(input) || !input.reportValidity()) return;
            field.save(input.value === "" ? null : input.valueAsNumber);
          }}
        />
        <span id={descriptionId} class={styles.settingsDescription}>
          {field.description}
        </span>
      </label>
    );
  };
  const refreshableHarnesses = () => props.harnesses().filter((harness) => harness.supportsModelRefresh);
  const formatBytes = (bytes: number): string => {
    if (bytes <= 0) return "0 B";
    const units = ["B", "KiB", "MiB", "GiB", "TiB"];
    const i = Math.min(Math.floor(Math.log2(bytes) / 10), units.length - 1);
    const value = bytes / 1024 ** i;
    return `${value >= 10 || i === 0 ? value.toFixed(0) : value.toFixed(1)} ${units[i]}`;
  };
  const cacheSizeLabel = (name: string): string => {
    const size = props.wellKnownCacheSizes()[name];
    if (!size) return "pending";
    if (size.error) return "error";
    return formatBytes(size.sizeBytes ?? 0);
  };
  const formatDate = (value?: Date): string => (value ? value.toLocaleString(navigator.language) : "Never");
  const caches = createMemo(() =>
    [...props.wellKnownCachesList()].sort((a, b) => {
      const firstPath = (mounts: string[]) => mounts.map(containerSortPath).sort()[0] ?? "";
      const left = firstPath(a.mounts ?? []);
      const right = firstPath(b.mounts ?? []);
      return left < right ? -1 : left > right ? 1 : a.name.localeCompare(b.name, navigator.language);
    }),
  );

  return (
    <div class={styles.settingsPage}>
      <div
        class={styles.settingsPanel}
        data-section={section()}
        onInput={(event) => {
          const input = event.target;
          if (input instanceof HTMLInputElement && (input.type === "text" || input.type === "number")) {
            drafts.add(input);
            props.markSettingsDraft(true);
          }
        }}
        onFocusOut={(event) => {
          const input = event.target;
          if (input instanceof HTMLInputElement && input.validity.valid && drafts.delete(input)) {
            props.markSettingsDraft(drafts.size > 0);
          }
        }}
      >
        <div class={styles.settingsHeader}>
          <h2 class={styles.settingsPanelTitle}>Settings</h2>
          <span
            class={styles.saveStatus}
            role="status"
            aria-label="Settings save status"
            title={saveLabel()}
            data-state={props.settingsError() ? "error" : props.settingsSaveState()}
          >
            <Switch>
              <Match when={props.settingsError()}>
                <CloudOffIcon aria-hidden="true" />
              </Match>
              <Match when={props.settingsSaveState() === "saving"}>
                <CloudUploadIcon aria-hidden="true" />
              </Match>
              <Match when={props.settingsSaveState() === "dirty"}>
                <EditNoteIcon aria-hidden="true" />
              </Match>
              <Match when={props.settingsSaveState() === "saved"}>
                <CloudDoneIcon aria-hidden="true" />
              </Match>
            </Switch>
            <span class={styles.saveMessage}>{saveLabel()}</span>
          </span>
        </div>
        <nav class={styles.sectionNav} aria-label="Settings sections">
          <a link href="/settings" aria-current={section() === "general" ? "page" : undefined}>
            General
          </a>
          <a link href="/settings?section=storage" aria-current={section() === "storage" ? "page" : undefined}>
            Storage
          </a>
          <a link href="/settings?section=server" aria-current={section() === "server" ? "page" : undefined}>
            Server
          </a>
        </nav>
        <Show when={props.settingsError()}>{(error) => <Alert class={styles.settingsAlert} error={error()} />}</Show>
        <Show when={section() === "general"}>
          <section
            class={`${styles.settingsSection} ${styles.compactionSettings}`}
            aria-labelledby="settings-compaction"
          >
            <h3 id="settings-compaction" class={styles.settingsSectionTitle}>
              Auto-compaction
            </h3>
            <p class={styles.settingsDescription} id="settings-compaction-description">
              Changes apply to new tasks. Clear a field to use the harness default. Model limits and native compaction
              settings still apply; these overrides do not enable disabled auto-compaction.
            </p>
            <For each={compactionHarnesses()}>
              {(h) => (
                <label class={styles.settingsLabel}>
                  {harnessLabel(h.name)} threshold (tokens)
                  <input
                    type="number"
                    class={styles.settingsInput}
                    aria-describedby="settings-compaction-description settings-threshold-description"
                    min="1"
                    max="2147483647"
                    step="1"
                    placeholder="Harness default"
                    value={props.harnessSettings()[h.name].autoCompactTokenLimit || ""}
                    onBlur={(e) => {
                      const input = e.currentTarget;
                      if (!drafts.has(input) || !input.reportValidity()) return;
                      const harnesses = {
                        ...props.harnessSettings(),
                        [h.name]: {
                          ...props.harnessSettings()[h.name],
                          autoCompactTokenLimit: input.value === "" ? 0 : input.valueAsNumber,
                        },
                      };
                      saveHarnessSettings(harnesses);
                    }}
                  />
                </label>
              )}
            </For>
            <p class={styles.settingsDescription} id="settings-threshold-description">
              Thresholds count used context tokens. Model limits may trigger compaction earlier.
            </p>
            <For each={budgetHarnesses()}>
              {(h) => (
                <fieldset class={styles.compactionBudget}>
                  <legend>{harnessLabel(h.name)}</legend>
                  <BudgetField
                    label={`${harnessLabel(h.name)} compaction headroom (tokens)`}
                    description={
                      h.name === "pi"
                        ? "Tokens reserved before the context fills. Larger values trigger earlier compaction."
                        : "Token buffer for compaction. Its effect depends on native model, input, and output limits."
                    }
                    value={
                      h.name === "pi"
                        ? props.harnessSettings().pi.reserveTokens
                        : props.harnessSettings().opencode.bufferTokens
                    }
                    save={(value) => {
                      const settings = props.harnessSettings();
                      saveHarnessSettings(
                        h.name === "pi"
                          ? { ...settings, pi: { ...settings.pi, reserveTokens: value } }
                          : { ...settings, opencode: { ...settings.opencode, bufferTokens: value } },
                      );
                    }}
                  />
                  <BudgetField
                    label={`${harnessLabel(h.name)} recent history (tokens)`}
                    description="Recent conversation kept after the summary, subject to the harness's retention limits."
                    value={props.harnessSettings()[h.name].keepRecentTokens}
                    save={(value) => {
                      const settings = props.harnessSettings();
                      saveHarnessSettings(
                        h.name === "pi"
                          ? { ...settings, pi: { ...settings.pi, keepRecentTokens: value } }
                          : { ...settings, opencode: { ...settings.opencode, keepRecentTokens: value } },
                      );
                    }}
                  />
                </fieldset>
              )}
            </For>
          </section>
          <section class={styles.settingsSection} aria-labelledby="settings-container">
            <h3 id="settings-container" class={styles.settingsSectionTitle}>
              Container
            </h3>
            <label class={styles.automationOption}>
              <input
                type="checkbox"
                checked={props.mirrorGitTags() ?? false}
                disabled={props.mirrorGitTags() === null}
                onChange={(e) => {
                  const mirrorGitTags = e.currentTarget.checked;
                  props.setMirrorGitTags(mirrorGitTags);
                  void props.saveSettings({ mirrorGitTags });
                }}
              />
              Mirror Git tags
            </label>
            <label class={styles.settingsLabel}>
              Docker image
              <input
                type="text"
                class={styles.settingsInput}
                placeholder="ghcr.io/caic-xyz/md-user:latest"
                value={props.selectedImage() || ""}
                onChange={(e) => props.setSelectedImage(e.currentTarget.value)}
                onBlur={(e) => {
                  if (drafts.has(e.currentTarget)) void props.saveSettings();
                }}
              />
            </label>
            <Show when={props.runtimes().length > 1}>
              <label class={styles.settingsLabel}>
                Default runtime
                <select
                  class={styles.settingsInput}
                  value={props.selectedRuntimeName()}
                  onChange={(e) => {
                    const runtimeName = e.currentTarget.value;
                    props.setSelectedRuntimeName(runtimeName);
                    void props.saveSettings({ runtimeName });
                  }}
                >
                  <For each={props.runtimes()}>
                    {(rt) => (
                      <option value={rt.name} selected={rt.name === props.selectedRuntimeName()}>
                        {rt.name}
                      </option>
                    )}
                  </For>
                </select>
              </label>
            </Show>
            <For each={props.runtimes()}>
              {(rt) => (
                <fieldset class={styles.runtimeSettings}>
                  <legend>{rt.name}</legend>
                  <label class={styles.settingsLabel}>
                    CPU architecture
                    <select
                      class={styles.settingsInput}
                      value={props.runtimeSettings()[rt.name]?.containerPlatform ?? ""}
                      onChange={(e) => {
                        props.updateRuntimeSettings(rt.name, { containerPlatform: e.currentTarget.value as Platform });
                        void props.saveSettings();
                      }}
                    >
                      <option value="">Native</option>
                      <option value="linux/amd64">linux/amd64</option>
                      <option value="linux/arm64">linux/arm64</option>
                    </select>
                  </label>
                  <label class={`${styles.settingsLabel} ${styles.shortField}`}>
                    CPU cores
                    <input
                      type="number"
                      class={styles.settingsInput}
                      placeholder="Automatic"
                      min="0"
                      step="1"
                      value={props.runtimeSettings()[rt.name]?.maxCPUs || ""}
                      onChange={(e) =>
                        props.updateRuntimeSettings(rt.name, { maxCPUs: parseInt(e.currentTarget.value, 10) || 0 })
                      }
                      onBlur={(e) => {
                        if (drafts.has(e.currentTarget)) void props.saveSettings();
                      }}
                    />
                  </label>
                  <div class={styles.runtimeRefresh}>
                    <ActionButton
                      label={`Refresh image and coding agents for ${rt.name}`}
                      loading={props.imageRefresh(rt.name).status.state === "running"}
                      onClick={() => void props.startImageRefresh(rt.name)}
                    >
                      <RefreshIcon class={styles.actionIcon} aria-hidden="true" />
                    </ActionButton>
                    <Show when={imageRefreshText(props.imageRefresh(rt.name).status)}>
                      {(text) => (
                        <p class={styles.settingsDescription} role="status">
                          {text()}
                        </p>
                      )}
                    </Show>
                    <Show when={imageRefreshError(props.imageRefresh(rt.name))}>
                      {(message) => <Alert error={message()} />}
                    </Show>
                    <Show when={props.imageRefresh(rt.name).statusError}>{(error) => <Alert error={error()} />}</Show>
                  </div>
                </fieldset>
              )}
            </For>
          </section>
        </Show>
        <Show when={section() === "storage"}>
          <section class={styles.settingsSection} aria-labelledby="settings-well-known-caches">
            <h3 id="settings-well-known-caches" class={styles.settingsSectionTitle}>
              Well-known caches
            </h3>
            <div class={styles.cacheGrid}>
              <For each={caches()}>
                {(cache) => {
                  const state = () => props.wellKnownCaches()[cache.name];
                  const isEnabled = () => state() === true;
                  return (
                    <label
                      class={styles.cacheCheckbox}
                      data-state={isEnabled() ? "enabled" : "disabled"}
                      title={cache.description}
                    >
                      <input
                        type="checkbox"
                        aria-label={cache.name}
                        checked={isEnabled()}
                        onChange={(e) => {
                          const newCaches = { ...props.wellKnownCaches() };
                          newCaches[cache.name] = e.currentTarget.checked;
                          props.setWellKnownCaches(newCaches);
                          void props.saveSettings({
                            wellKnownCaches: newCaches as Record<string, boolean>,
                          });
                        }}
                      />
                      <span class={styles.cacheInfo}>
                        <span class={styles.cacheName}>{cache.name}</span>
                        <span class={styles.cachePath}>
                          {[...(cache.mounts ?? [])]
                            .sort((a, b) =>
                              containerSortPath(a).localeCompare(containerSortPath(b), navigator.language),
                            )
                            .map((path) => path.replace(/^\/home\/user(?=\/|$)/, "~"))
                            .join(" · ")}
                        </span>
                      </span>
                      <span class={styles.cacheSize} data-testid="cache-size">
                        {cacheSizeLabel(cache.name)}
                      </span>
                    </label>
                  );
                }}
              </For>
            </div>
          </section>
          <section class={styles.settingsSection} aria-labelledby="settings-custom-caches">
            <h3 id="settings-custom-caches" class={styles.settingsSectionTitle}>
              Custom caches
            </h3>
            <p class={styles.settingsDescription}>Directories copied into the container</p>
            <SettingsMappings
              isDirty={(input) => drafts.has(input)}
              items={props.cacheMappings()}
              mounts={false}
              setItems={props.setCacheMappings}
              save={(cacheMappings) => {
                void props.saveSettings({ cacheMappings });
              }}
            />
          </section>
          <section class={styles.settingsSection} aria-labelledby="settings-custom-mounts">
            <h3 id="settings-custom-mounts" class={styles.settingsSectionTitle}>
              Custom mounts
            </h3>
            <p class={styles.settingsDescription}>Directories directly available to the container</p>
            <SettingsMappings
              isDirty={(input) => drafts.has(input)}
              items={props.customMounts()}
              mounts={true}
              setItems={props.setCustomMounts}
              save={(customMounts) => {
                void props.saveSettings({ customMounts });
              }}
            />
          </section>
        </Show>
        <Show when={section() === "server" && (tailscale.status() || tailscale.loadError())}>
          <section class={styles.settingsSection} aria-labelledby="settings-tailscale">
            <h3 id="settings-tailscale" class={styles.settingsSectionTitle}>
              Tailscale
            </h3>
            <Show
              when={tailscale.status()}
              fallback={
                <Show when={tailscale.loadError()}>
                  {(error) => (
                    <Alert
                      actions={<RetryButton label="Retry Tailscale token" onRetry={() => void tailscale.load()} />}
                      error={error()}
                    />
                  )}
                </Show>
              }
            >
              {(st) => (
                <>
                  <p class={styles.settingsDescription} data-testid="tailscale-key-status">
                    <Switch>
                      <Match when={st().source === "none"}>No API access token; new tasks cannot use Tailscale.</Match>
                      <Match when={st().source !== "none"}>
                        <Show when={st().keyID} fallback="Unrecognized token">
                          {(id) => (
                            <>
                              Key <code>{id()}</code>
                            </>
                          )}
                        </Show>{" "}
                        {tailscaleSummary(st())}
                      </Match>
                    </Switch>
                  </p>
                  <Show when={st().source !== "none" && st().error}>
                    <Alert error={errorMessage(st().error, "check the token")} />
                  </Show>
                  <form
                    class={styles.tailscaleForm}
                    onSubmit={(e) => {
                      e.preventDefault();
                      void tailscale.save(tailscaleDraft()).then((saved) => {
                        if (saved) setTailscaleDraft("");
                      });
                    }}
                  >
                    <label class={styles.settingsLabel}>
                      {st().source === "none" ? "API access token" : "New token"}
                      <input
                        type="password"
                        class={styles.settingsInput}
                        autocomplete="off"
                        spellcheck={false}
                        placeholder="tskey-api-…"
                        value={tailscaleDraft()}
                        onInput={(e) => {
                          setTailscaleDraft(e.currentTarget.value);
                          tailscale.clearActionError();
                        }}
                      />
                    </label>
                    <div class={styles.buttonRow}>
                      <Button
                        type="submit"
                        disabled={!tailscaleDraft().trim() || tailscale.pending() === "remove"}
                        loading={tailscale.pending() === "save"}
                      >
                        {tailscale.pending() === "save" ? "Verifying…" : "Save"}
                      </Button>
                      <Show when={st().source === "saved"}>
                        <Button
                          type="button"
                          variant="gray"
                          disabled={tailscale.pending() === "save"}
                          loading={tailscale.pending() === "remove"}
                          onClick={() => {
                            void tailscale.remove();
                          }}
                        >
                          {st().configKeyID ? `Use configured key ${st().configKeyID}` : "Remove token"}
                        </Button>
                      </Show>
                      <a
                        class={styles.tailscaleCreate}
                        href={TAILSCALE_KEYS_URL}
                        target="_blank"
                        rel="noopener noreferrer"
                      >
                        Create a token
                      </a>
                    </div>
                  </form>
                  <Show when={tailscale.actionError()}>{(error) => <Alert error={error()} />}</Show>
                  <form
                    class={styles.tailscaleForm}
                    onSubmit={(e) => {
                      e.preventDefault();
                      const draft = tagsDraft();
                      if (draft === null) return;
                      void tailscale.saveTags(parseTags(draft)).then((saved) => {
                        if (saved) setTagsDraft(null);
                      });
                    }}
                  >
                    <label class={styles.settingsLabel}>
                      Node tags
                      <input
                        type="text"
                        class={styles.settingsInput}
                        autocomplete="off"
                        spellcheck={false}
                        placeholder="tag:caic"
                        aria-describedby="tailscale-tags-hint"
                        value={tagsDraft() ?? (st().tags ?? []).join(" ")}
                        onInput={(e) => {
                          setTagsDraft(e.currentTarget.value);
                          tailscale.clearTagsError();
                        }}
                      />
                    </label>
                    <p id="tailscale-tags-hint" class={`${styles.settingsDescription} ${styles.tailscaleHint}`}>
                      Space-separated. The token's owner must own each tag.
                    </p>
                    <div class={styles.buttonRow}>
                      <Button
                        type="submit"
                        disabled={
                          tagsDraft() === null ||
                          parseTags(tagsDraft() ?? "").join(" ") === (st().tags ?? []).join(" ") ||
                          tailscale.pending() !== null
                        }
                        loading={tailscale.pending() === "tags"}
                      >
                        Save tags
                      </Button>
                      <a
                        class={styles.tailscaleCreate}
                        href={TAILSCALE_TAGS_URL}
                        target="_blank"
                        rel="noopener noreferrer"
                      >
                        Tag owners
                      </a>
                    </div>
                  </form>
                  <Show when={tailscale.tagsError()}>{(error) => <Alert error={error()} />}</Show>
                </>
              )}
            </Show>
          </section>
        </Show>
        <Show when={section() === "server" && props.mcpOAuthAvailable()}>
          <section class={styles.settingsSection} aria-labelledby="settings-mcp-clients">
            <h3 id="settings-mcp-clients" class={styles.settingsSectionTitle}>
              MCP clients
            </h3>
            <p class={styles.settingsDescription}>Clients with access to caic.</p>
            <Show
              when={!props.oauthGrantError()}
              fallback={
                <Show when={props.oauthGrantError()}>
                  {(error) => (
                    <Alert
                      actions={<RetryButton label="Retry MCP clients" onRetry={() => void props.loadOAuthGrants()} />}
                      error={error()}
                    />
                  )}
                </Show>
              }
            >
              <Show
                when={props.oauthGrants().length > 0}
                fallback={<p class={styles.settingsDescription}>No connected MCP clients.</p>}
              >
                <div class={styles.oauthGrantList}>
                  <For each={props.oauthGrants()}>
                    {(grant) => (
                      <div class={styles.oauthGrantCard} data-status={grant.status}>
                        <div class={styles.oauthGrantHeader}>
                          <div>
                            <div class={styles.oauthGrantName}>{grant.clientName || grant.clientID}</div>
                            <div class={styles.oauthGrantMeta}>{grant.clientID}</div>
                          </div>
                          <span class={styles.oauthGrantStatus}>{grant.status}</span>
                        </div>
                        <div class={styles.oauthGrantDetails}>
                          <div>Scopes: {grant.scopes?.join(", ")}</div>
                          <div>Resource: {grant.resource}</div>
                          <div>Created: {formatDate(grant.createdAt)}</div>
                          <div>Last used: {formatDate(grant.lastUsedAt)}</div>
                          <div>Expires: {formatDate(grant.expiresAt)}</div>
                        </div>
                        <Show when={grant.status !== "revoked"}>
                          <Button
                            type="button"
                            variant="red"
                            loading={props.revokingOAuthGrantID() === grant.id}
                            onClick={() => {
                              void props.revokeOAuthClientGrant(grant.id);
                            }}
                          >
                            {props.revokingOAuthGrantID() === grant.id ? "Revoking…" : "Revoke access"}
                          </Button>
                        </Show>
                        <Show when={props.oauthRevokeError()?.grantID === grant.id && props.oauthRevokeError()}>
                          {(failure) => <Alert error={failure().error} />}
                        </Show>
                      </div>
                    )}
                  </For>
                </div>
              </Show>
            </Show>
          </section>
        </Show>
        <Show when={section() === "general"}>
          <section class={styles.settingsSection} aria-labelledby="settings-automation">
            <h3 id="settings-automation" class={styles.settingsSectionTitle}>
              Automation
            </h3>
            <label class={`${styles.settingsLabel} ${styles.shortField}`}>
              Purge delay
              <input
                type="text"
                class={styles.settingsInput}
                value={formatDuration(props.purgeDelay())}
                aria-describedby="purge-delay-description"
                onInput={(e) => {
                  e.currentTarget.setCustomValidity(
                    parseDuration(e.currentTarget.value) === null ? "Enter a duration such as 1m31s." : "",
                  );
                }}
                onChange={(e) => {
                  const delay = parseDuration(e.currentTarget.value);
                  if (delay === null) {
                    e.currentTarget.reportValidity();
                    return;
                  }
                  e.currentTarget.setCustomValidity("");
                  e.currentTarget.value = formatDuration(delay);
                  props.setPurgeDelay(delay);
                  void props.saveSettings({ purgeDelay: delay });
                }}
              />
            </label>
            <p id="purge-delay-description" class={styles.settingsDescription}>
              10s–24h before deletion.
            </p>
            <label class={styles.automationOption}>
              <input
                type="checkbox"
                checked={props.autoFixCI()}
                onChange={(e) => {
                  const val = e.currentTarget.checked;
                  props.setAutoFixCI(val);
                  void props.saveSettings({ autoFixOnCIFailure: val });
                }}
              />
              Auto-fix CI failures
            </label>
            <label class={styles.automationOption}>
              <input
                type="checkbox"
                checked={props.autoFixPR()}
                onChange={(e) => {
                  const val = e.currentTarget.checked;
                  props.setAutoFixPR(val);
                  void props.saveSettings({ autoFixOnPROpen: val });
                }}
              />
              Review and fix new PRs
            </label>
          </section>
        </Show>
        <Show when={section() === "server"}>
          <section class={styles.settingsSection} aria-labelledby="settings-models">
            <h3 id="settings-models" class={styles.settingsSectionTitle}>
              Reload models
            </h3>
            <div class={styles.buttonRow}>
              <For
                each={refreshableHarnesses()}
                fallback={<p class={styles.settingsDescription}>No installed coding agents support model refresh.</p>}
              >
                {(harness) => (
                  <Button
                    type="button"
                    variant="gray"
                    disabled={props.refreshingHarness() !== null}
                    loading={props.refreshingHarness() === harness.name}
                    onClick={() => {
                      void props.refreshAvailableModels(harness.name);
                    }}
                  >
                    {harnessLabel(harness.name)}
                  </Button>
                )}
              </For>
            </div>
            <Show when={modelRefreshError()}>{(error) => <Alert error={error()} />}</Show>
            <Show when={modelRefreshMessage()}>
              {(message) => (
                <p class={styles.settingsDescription} role="status" aria-label="Model reload status">
                  {message()}
                </p>
              )}
            </Show>
          </section>
          <section class={styles.settingsSection} aria-labelledby="settings-version">
            <h3 id="settings-version" class={styles.settingsSectionTitle}>
              Version
            </h3>
            <Show when={props.versionInfo()}>
              {(v) => (
                <>
                  <p class={styles.settingsDescription}>
                    <strong>{v().current ? `caic v${v().current}` : "caic development build"}</strong>
                    <Show when={v().latest}>
                      {" — "}
                      <Show when={v().updateAvailable} fallback={<>latest: v{v().latest} (up to date)</>}>
                        latest: <strong>v{v().latest}</strong> (update available)
                      </Show>
                    </Show>
                  </p>
                  <Show when={props.isAdmin() && v().checkError}>
                    <Alert class={styles.versionAlert} error={errorMessage(v().checkError, "check for updates")} />
                  </Show>
                </>
              )}
            </Show>
            <Show when={props.versionCheckError()}>
              {(error) => <Alert class={styles.versionAlert} error={error()} />}
            </Show>
            <Show when={props.isAdmin()}>
              <div class={styles.buttonRow}>
                <Button
                  type="button"
                  variant="gray"
                  loading={props.checkingUpdate()}
                  onClick={() => {
                    void props.checkForUpdate();
                  }}
                >
                  {props.checkingUpdate() ? "Checking…" : "Check for updates"}
                </Button>
                <Show when={props.versionInfo()?.autoUpdateEnabled && props.versionInfo()?.updateAvailable}>
                  <Button
                    type="button"
                    loading={props.updating()}
                    onClick={() => {
                      void props.triggerServerUpdate();
                    }}
                  >
                    {props.updating() ? "Updating…" : "Update now"}
                  </Button>
                </Show>
              </div>
            </Show>
            <Show when={props.updateError()}>{(error) => <Alert class={styles.versionAlert} error={error()} />}</Show>
            <Show when={props.updateStatus()}>
              <p class={styles.settingsDescription} role="status">
                {props.updateStatus()}
              </p>
            </Show>
          </section>
        </Show>
      </div>
    </div>
  );
}
