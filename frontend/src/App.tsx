// Application shell: persistent chrome, scoped loading, and render/import failures with their recovery actions.

import {
  createEffect,
  createMemo,
  createSignal,
  ErrorBoundary,
  For,
  onCleanup,
  onMount,
  Show,
  Suspense,
  type JSX,
} from "solid-js";
import { useIsRouting, useLocation } from "@solidjs/router";

import { ConversationViewportContext } from "./ConversationViewportContext";
import { MarkdownConversationContext } from "./MarkdownConversationContext";
import VoiceTaskFocus from "./VoiceTaskFocus";
import BrowserVoiceShell from "./BrowserVoiceShell";
import { HostModeProvider } from "@gomodedev/gomode/web/HostMode";

import { currentErrorReport } from "./errorReport";
import { copyText } from "./clipboard";
import { type ErrorMessage, NetworkRequestError } from "@gomodedev/gomode/web/Errors";
import { errorMessage } from "./errors";
import { fetchCaic, newBuildServed } from "./newBuild";
import { CodeLoadError } from "./codeLoad";
import { AppStateProvider, useAppState } from "./AppState";
import { accountKey, useAuth } from "./AuthContext";
import LoginPage from "./pages/LoginPage";
import ServerHealthIndicator from "./components/ServerHealthIndicator";
import AccountMenu from "./components/AccountMenu";
import Button from "./components/Button";
import ForkDialog from "./components/ForkDialog";
import KeyboardShortcuts from "./components/KeyboardShortcuts";
import MessageIndicator from "./components/MessageIndicator";
import Alert from "./components/Alert";
import PageNotice from "./components/PageNotice";
import UsageBadges from "./components/UsageBadges";
import CloneRepoDialog from "./components/CloneRepoDialog";
import MobileVoiceTasks from "./components/MobileVoiceTasks";
import { getVoiceTaskNumber, voiceAvailable, voiceConnected } from "./voiceTaskState";
import styles from "./App.module.css";
import { useTaskView } from "./taskView";

/**
 * Fallback UI shown when an ErrorBoundary catches a render error. After an upgrade, a chunk of this page's build is
 * missing from the server, and the error may have ended the app state that reloads the page. So ask the server for its
 * build here, and show the error only without a new one or when loadNewBuild holds the reload.
 */
function ErrorFallback(props: { error: unknown; reset: () => void; loadNewBuild: () => boolean }) {
  const [checkingBuild, setCheckingBuild] = createSignal(true);
  const disposal = new AbortController();
  onCleanup(() => disposal.abort());
  onMount(() => {
    const signal = AbortSignal.any([disposal.signal, AbortSignal.timeout(5000)]);
    void (newBuildServed() ? Promise.resolve() : fetchCaic("/server-info/config", { signal }))
      // The error shows when the server cannot tell its build.
      .catch(() => undefined)
      .then(() => {
        if (disposal.signal.aborted) return;
        if (!newBuildServed() || !props.loadNewBuild()) setCheckingBuild(false);
      });
  });
  const [copyError, setCopyError] = createSignal<ErrorMessage | null>(null);
  const [copied, setCopied] = createSignal(false);
  const codeLoadFailure = () => props.error instanceof CodeLoadError;
  const reloadRequired = () => props.error instanceof CodeLoadError && !props.error.canRetry;
  const message = () =>
    props.error instanceof CodeLoadError
      ? errorMessage(
          props.error.canRetry
            ? new NetworkRequestError(props.error.message, { cause: props.error.cause })
            : props.error.cause,
          "load the page code",
        )
      : errorMessage(props.error, "show this page");
  const report = createMemo(() => currentErrorReport(props.error));
  createEffect(() => console.error("caic frontend ErrorBoundary caught a render error.\n" + report()));

  async function copyDiagnosticDetails() {
    try {
      await copyText(report());
      setCopied(true);
      setCopyError(null);
    } catch (error) {
      setCopyError(errorMessage(error, "copy the details"));
    }
  }

  return (
    <Show when={!checkingBuild()} fallback={<p role="status">Loading page…</p>}>
      <PageNotice
        title={codeLoadFailure() ? "Page content could not be loaded" : "Something went wrong"}
        data-testid="error-fallback"
        actions={
          <>
            <Show when={!reloadRequired()}>
              <Button type="button" variant="gray" onClick={props.reset}>
                Try again
              </Button>
            </Show>
            <Button type="button" variant="gray" onClick={() => window.location.reload()}>
              Reload page
            </Button>
            <Button type="button" variant="gray" onClick={() => void copyDiagnosticDetails()}>
              {copied() ? "Copied details" : "Copy diagnostic details"}
            </Button>
          </>
        }
        footer={<Show when={copyError()}>{(error) => <Alert error={error()} />}</Show>}
      >
        <Alert error={{ text: message().text, details: report() }} />
      </PageNotice>
    </Show>
  );
}

// ConnectionStatus is the worst-wins ordering of the navbar wordmark:
// disconnected or failed (red) > loading (amber) > connected (black).
// A disconnected stream reconnects on its own unless the browser is offline.
type ConnectionStatus = "disconnected" | "settled-error" | "settled-loading" | "connected";

function connectionStatus(connected: boolean, settledError: string, settledLoading: boolean): ConnectionStatus {
  if (!connected) return "disconnected";
  if (settledError !== "") return "settled-error";
  if (settledLoading) return "settled-loading";
  return "connected";
}

function connectionStatusLabel(status: ConnectionStatus, settledError: string, offline: boolean): string {
  switch (status) {
    case "disconnected":
      return offline ? "Offline" : "Reconnecting…";
    case "settled-error":
      return settledError;
    case "settled-loading":
      return "Restoring tasks…";
    case "connected":
      return "Connected";
  }
}

/** Holds the screen while cookie identity is unresolved, and offers a reload once the check fails. */
function SessionCheckPage() {
  const auth = useAuth();
  return (
    <Show
      when={auth.checkError()}
      fallback={
        <div class="login-page">
          <div class="login-card" role="status">
            <h1 class="login-title">caic</h1>
            <p class="login-subtitle">Checking your session…</p>
          </div>
        </div>
      }
    >
      {(failure) => (
        <PageNotice
          title="Could not check your session"
          actions={
            <Button type="button" variant="gray" onClick={() => window.location.reload()}>
              Reload page
            </Button>
          }
        >
          <Alert error={errorMessage(failure().cause, "check your session")} />
        </PageNotice>
      )}
    </Show>
  );
}

/** Top-level chrome: navbar, modals, overlays, and the routed detail panes. */
function Shell(props: { children?: JSX.Element }) {
  const s = useAppState();
  const location = useLocation();
  const routing = useIsRouting();
  const auth = s.auth;
  const [shortcutsOpen, setShortcutsOpen] = createSignal(false);
  let accountToggle: HTMLButtonElement | undefined;
  const status = () => connectionStatus(s.connected(), s.settledError(), s.settledLoading());
  const statusLabel = () => connectionStatusLabel(status(), s.settledError(), s.offline());
  const mobileQuery = window.matchMedia("(max-width: 768px)");
  const [mobile, setMobile] = createSignal(mobileQuery.matches);
  const mobileVoice = () => mobile() && voiceConnected() && location.pathname === "/";
  const view = useTaskView();
  const taskView = view.mode;
  const fullscreen = view.fullscreen;
  const [viewport, setViewport] = createSignal<HTMLDivElement>();
  const scrollingConversation = createMemo(() => mobile() && s.selectedId() !== null && taskView() === "closed");
  const scrollingDocument = createMemo(
    () => mobile() && taskView() === "docked" && location.pathname.endsWith("/view"),
  );
  const documentNavigation = createMemo(() => (scrollingDocument() ? location.pathname + location.search : null));
  createEffect(() => {
    if (!documentNavigation()) return;
    const element = viewport();
    if (element) element.scrollTop = 0;
  });
  const conversationViewport = createMemo(() => (scrollingConversation() ? viewport() : undefined));

  onMount(() => {
    const onViewportChange = (event: MediaQueryListEvent) => setMobile(event.matches);
    mobileQuery.addEventListener("change", onViewportChange);
    onCleanup(() => mobileQuery.removeEventListener("change", onViewportChange));
  });

  return (
    <Show when={auth.ready() || auth.providers().length === 0} fallback={<SessionCheckPage />}>
      <Show when={auth.providers().length === 0 || auth.user()} fallback={<LoginPage />}>
        <div
          class={`${styles.app} ${taskView() !== "closed" ? styles.subviewOpen : ""} ${fullscreen() ? styles.fullscreen : ""}`}
          data-testid="app-shell"
        >
          <div class={styles.viewport} ref={setViewport} data-testid="app-viewport">
            <div
              class={`${styles.normalContent} ${scrollingConversation() || scrollingDocument() ? styles.scrollingPage : ""} ${mobileVoice() ? styles.voiceHidden : ""}`}
              aria-hidden={mobileVoice()}
              data-testid="normal-content"
            >
              <header
                class={`${styles.navbar} ${s.warnings().length > 0 ? styles.hasMessages : ""} ${fullscreen() ? styles.chromeHidden : ""}`}
              >
                <h1 class={styles.title}>
                  <button
                    class={styles.titleButton}
                    type="button"
                    onClick={() => s.navigate("/")}
                    title={`New task — ${statusLabel()}`}
                    aria-describedby="connection-status"
                    data-status={status()}
                    data-testid="new-task-button"
                  >
                    caic
                  </button>
                </h1>
                <span id="connection-status" class={styles.visuallyHidden} aria-live="polite">
                  {statusLabel()}
                </span>
                <span class={styles.subtitle}>Coding Agents in Containers</span>
                <UsageBadges usage={s.usage} now={s.now} />
                <div class={styles.headerActions}>
                  <Show when={s.warnings().length > 0}>
                    <MessageIndicator onEmptied={() => accountToggle?.focus()} />
                  </Show>
                  <ServerHealthIndicator health={s.serverHealth()} connected={s.connected()} />
                  <AccountMenu
                    ref={(el) => {
                      accountToggle = el;
                    }}
                    onKeyboardShortcuts={() => setShortcutsOpen(true)}
                  />
                </div>
                <Show when={routing()}>
                  <progress class={styles.routeLoading} aria-label="Loading page" title="Loading page" />
                </Show>
              </header>

              <ErrorBoundary
                fallback={(error: unknown, reset) => (
                  <ErrorFallback error={error} reset={reset} loadNewBuild={s.loadNewBuild} />
                )}
              >
                <ConversationViewportContext.Provider value={conversationViewport}>
                  <MarkdownConversationContext.Provider value={s.resolveConversationHref}>
                    <Suspense fallback={<p role="status">Loading page…</p>}>{props.children}</Suspense>
                  </MarkdownConversationContext.Provider>
                </ConversationViewportContext.Provider>
              </ErrorBoundary>
            </div>

            <Show when={mobileVoice()}>
              <MobileVoiceTasks
                tasks={s.tasks}
                tasksLoading={s.tasksLoading}
                settledLoading={s.settledLoading}
                getTaskNumber={getVoiceTaskNumber}
              />
            </Show>
          </div>

          <Show when={s.cloneOpen()}>
            <CloneRepoDialog
              loading={s.cloning()}
              error={s.cloneError()}
              onClone={s.submitClone}
              onClose={() => {
                s.setCloneOpen(false);
                s.setCloneError(null);
              }}
            />
          </Show>

          {/* The message list stays closed until asked for, so each new message
              is announced here: full screen hides the navbar, and a voice
              session on a phone hides the whole page. */}
          <div class={styles.visuallyHidden} aria-live="polite" data-testid="message-announcements">
            <For each={s.warnings()}>{(w) => <p>{w.message}</p>}</For>
          </div>

          <ForkDialog />
          <KeyboardShortcuts
            open={shortcutsOpen()}
            onOpenChange={setShortcutsOpen}
            voiceAvailable={voiceAvailable()}
            taskListCovered={mobileVoice()}
          />
          <VoiceTaskFocus mobile={mobile} />
          <div
            class={`${styles.voiceShell} ${fullscreen() ? styles.chromeHidden : ""}`}
            inert={fullscreen()}
            aria-hidden={fullscreen()}
          >
            <BrowserVoiceShell />
          </div>
        </div>
      </Show>
    </Show>
  );
}

/** Router layout for "/": provides the app store and renders the shell around routed panes. */
export default function App(props: { children?: JSX.Element }) {
  const auth = useAuth();
  const accountScope = () => {
    if (!auth.ready()) return null;
    if (auth.providers().length === 0) return "auth-disabled";
    const user = auth.user();
    return user ? accountKey(user) : null;
  };

  return (
    <ErrorBoundary
      fallback={(error: unknown, reset) => (
        <ErrorFallback
          error={error}
          reset={reset}
          loadNewBuild={() => {
            window.location.reload();
            return true;
          }}
        />
      )}
    >
      <HostModeProvider>
        <Show
          when={accountScope()}
          keyed
          fallback={
            <Show when={auth.ready()} fallback={<SessionCheckPage />}>
              <LoginPage />
            </Show>
          }
        >
          {(_scope) => (
            <AppStateProvider>
              <Shell>{props.children}</Shell>
            </AppStateProvider>
          )}
        </Show>
      </HostModeProvider>
    </ErrorBoundary>
  );
}
