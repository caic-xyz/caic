// LoginPage offers provider login and device pairing, which it lists first in Go Mode, explains a failed login, preserves return paths, or says no provider can sign in.

import { For, Show } from "solid-js";
import { useSearchParams } from "@solidjs/router";
import { useHostMode } from "@gomodedev/gomode/web/HostMode";
import { APIError } from "@sdk/api.gen";

import { useAuth } from "../AuthContext";
import Alert from "../components/Alert";
import { errorMessage } from "../errors";
import { nextPage } from "../nextPage";
import GitHubIcon from "../components/github.svg?solid";
import GitLabIcon from "../components/gitlab.svg?solid";
import GoogleIcon from "../components/google.svg?solid";

function providerIcon(provider: string) {
  if (provider === "github") return <GitHubIcon width="1.4em" height="1.4em" />;
  if (provider === "gitlab") return <GitLabIcon width="1.4em" height="1.4em" />;
  if (provider === "google") return <GoogleIcon width="1.4em" height="1.4em" />;
  return null;
}

function providerLabel(provider: string): string {
  if (provider === "github") return "Sign in with GitHub";
  if (provider === "gitlab") return "Sign in with GitLab";
  if (provider === "google") return "Sign in with Google";
  return `Sign in with ${provider}`;
}

// Anyone can write the address, so only text in the shape of a code or an ID reaches the page.
function identifier(value: string | string[] | undefined): string | null {
  return typeof value === "string" && /^[\w-]{1,64}$/.test(value) ? value : null;
}

/**
 * The server redirects a failed login to /login with the error code, its request ID, and the next page. next
 * overrides the next page of the address; the server accepts only a path of its own.
 */
export default function LoginPage(props: { next?: string }) {
  const { providers } = useAuth();
  const { isGoModeHost } = useHostMode();
  const [search] = useSearchParams<{ error: string; next: string; request: string }>();
  const next = () => props.next ?? search.next;
  const nextQuery = () => {
    const path = next();
    return path ? `?next=${encodeURIComponent(path)}` : "";
  };
  // The approval page needs an account on this very device. Match its address as the router does.
  const offersPairing = () => !/^\/device\/?$/i.test(nextPage(next())?.pathname ?? "");
  const pairing = () => (
    <a href={`/device-login${nextQuery()}`} rel="external" class="login-button">
      Sign in with another device
    </a>
  );
  const failure = () => {
    const code = identifier(search.error);
    return code ? errorMessage(new APIError(500, code, undefined, null, identifier(search.request)), "sign in") : null;
  };

  return (
    <div class="login-page">
      <div class="login-card">
        <h1 class="login-title">caic</h1>
        <p class="login-subtitle">Coding Agents in Containers</p>
        <Show when={failure()}>{(error) => <Alert class="login-failure" error={error()} />}</Show>
        <Show when={providers().length > 0} fallback={<p class="login-unavailable">Sign-in is unavailable.</p>}>
          <div class="login-buttons">
            <Show when={offersPairing() && isGoModeHost()}>{pairing()}</Show>
            <For each={providers()}>
              {(provider) => (
                <a href={`/auth/${provider}/start${nextQuery()}`} rel="external" class="login-button">
                  {providerIcon(provider)}
                  {providerLabel(provider)}
                </a>
              )}
            </For>
            <Show when={offersPairing() && !isGoModeHost()}>{pairing()}</Show>
          </div>
        </Show>
      </div>
    </div>
  );
}
