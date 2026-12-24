// Public pairing pages host the shared display and approval with normal caic cookie sessions, keeping a scanned code through sign-in.

import { Show } from "solid-js";
import { useLocation } from "@solidjs/router";
import { DeviceLoginApproval, DeviceLoginDisplay } from "@gomodedev/gomode/web/DeviceLogin";
import { useAuth } from "../AuthContext";
import LoginPage from "./LoginPage";
import styles from "./DeviceLoginPage.module.css";

export function DeviceLoginPage() {
  const auth = useAuth();
  return (
    <main class={styles.page}>
      <h1>Sign in to caic</h1>
      <Show when={auth.ready()} fallback={<p role="status">Checking session…</p>}>
        <Show when={auth.providers().length > 0} fallback={<p>Device sign-in is unavailable.</p>}>
          <DeviceLoginDisplay
            options={{
              onCheckSession: () => window.location.assign("/"),
              onSession: () => {
                auth.reloadIdentity("/");
              },
            }}
          />
        </Show>
      </Show>
    </main>
  );
}

export function DeviceApprovalPage() {
  const auth = useAuth();
  const location = useLocation();
  // The approver key covers what the page shows, so a refreshed identity that differs refuses the decision.
  const approver = () => {
    const u = auth.user();
    return u?.sessionID
      ? { key: [u.id, u.sessionID, u.username, u.provider].join("\u0000"), label: `${u.username} (${u.provider})` }
      : null;
  };
  return (
    <Show when={auth.ready()} fallback={<p role="status">Checking session…</p>}>
      <Show
        when={auth.providers().length > 0}
        fallback={
          <main class={styles.page}>
            <p>Device sign-in is unavailable.</p>
          </main>
        }
      >
        <Show when={auth.user()?.sessionID} fallback={<LoginPage next={location.pathname + location.search} />}>
          <main class={styles.page}>
            <h1>Approve device sign-in</h1>
            <DeviceLoginApproval
              approver={approver()}
              refreshApprover={auth.refreshIdentity}
              onChangeAccount={() => void auth.logout()}
              headers={() => ({ "X-Caic-Session": auth.user()?.sessionID ?? "" })}
              onAuthenticationRequired={() => auth.reloadIdentity()}
            />
          </main>
        </Show>
      </Show>
    </Show>
  );
}
