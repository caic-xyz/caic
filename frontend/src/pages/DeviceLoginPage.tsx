// Public pairing pages host the shared display and approval with normal caic cookie sessions, re-reading a refused approver in place and keeping an entered code or the next page through sign-in.

import { Show } from "solid-js";
import { useLocation, useSearchParams } from "@solidjs/router";
import { DeviceLoginApproval, DeviceLoginDisplay } from "@gomodedev/gomode/web/DeviceLogin";
import { HostModeProvider } from "@gomodedev/gomode/web/HostMode";
import { useAuth } from "../AuthContext";
import { nextPage } from "../nextPage";
import LoginPage from "./LoginPage";
import styles from "./DeviceLoginPage.module.css";

export function DeviceLoginPage() {
  const auth = useAuth();
  const [search] = useSearchParams<{ next: string }>();
  const destination = () => nextPage(search.next)?.href ?? "/";
  return (
    <main class={styles.page}>
      <h1>Sign in to caic</h1>
      <Show when={auth.ready()} fallback={<p role="status">Checking session…</p>}>
        <DeviceLoginDisplay
          options={{
            onCheckSession: () => window.location.assign(destination()),
            onSession: () => {
              auth.reloadIdentity(destination());
            },
          }}
        />
      </Show>
    </main>
  );
}

export function DeviceApprovalPage() {
  const auth = useAuth();
  const location = useLocation();
  const [, setSearch] = useSearchParams();
  // The server refuses a decision whose X-Caic-Session differs from the cookie session, so the
  // header must name the session this page renders. A refusal re-reads the identity in place: the
  // approval stays mounted and keeps its refusal while the approver changes, and a missing
  // session swaps in sign-in. Sign-in returns to the current address, which keeps user_code only
  // until the approval has mounted and consumed it; an account change puts the entered code back.
  const approver = () => {
    const u = auth.user();
    return u?.sessionID ? { username: u.username, sessionID: u.sessionID } : null;
  };
  const reread = () => {
    // A failed read keeps the rendered identity; the next refusal reads it again.
    auth.refreshIdentity().catch(() => undefined);
  };
  return (
    <Show when={auth.ready()} fallback={<p role="status">Checking session…</p>}>
      <Show
        when={approver()}
        fallback={
          <HostModeProvider>
            <LoginPage next={location.pathname + location.search} />
          </HostModeProvider>
        }
      >
        {(a) => (
          <main class={styles.page}>
            <h1>Approve device sign-in</h1>
            <DeviceLoginApproval
              account={a().username}
              onChangeAccount={(userCode) => {
                setSearch({ user_code: userCode }, { replace: true });
                void auth.logout();
              }}
              headers={() => ({ "X-Caic-Session": a().sessionID })}
              onAuthenticationRequired={reread}
            />
          </main>
        )}
      </Show>
    </Show>
  );
}
