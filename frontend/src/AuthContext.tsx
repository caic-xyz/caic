// Owns cookie identity, page-bound frontend preparation, and in-place account transitions, reloading only a document that holds another account's state.

import { batch, createContext, createSignal, useContext, onCleanup, onMount, type ParentComponent } from "solid-js";

import { type Config, RoleAdmin, RoleSuperAdmin, type UserResp } from "@sdk/types.gen";
import { APIError, createApiClient } from "@sdk/api.gen";
import { api } from "./api";
import { responseError, validatedClient } from "@gomodedev/gomode/web/Errors";
import { fetchCaic } from "./newBuild";
import { createFrontendPreparationClient, type FrontendPreparation } from "@gomodedev/gomode/web/FrontendVoiceTools";

interface AuthState {
  /** True once the initial auth check has completed. */
  ready: () => boolean;
  /** The failure of an initial check that could neither confirm a session nor its absence; only a reload retries it. */
  checkError: () => { cause: unknown } | null;
  /** Available OAuth providers, e.g. ["github", "gitlab"]; non-empty means auth is enabled. */
  providers: () => string[];
  /** The currently logged-in user, or null. */
  user: () => UserResp | null;
  /** True for an administrator, including the operator of a server without auth. The server enforces it. */
  isAdmin: () => boolean;
  frontendPreparation: () => FrontendPreparation | null;
  /** Sign out and clear the session cookie. */
  logout: () => Promise<void>;
  /** Settle as signed out after /api/caic/v2/auth/me confirms the session is missing. */
  confirmLoggedOut: () => void;
  /** Invalidate native identity before reloading the current cookie session. */
  reloadIdentity: (destination?: string) => void;
  /** Record that this document now holds state scoped to the current account, which only a reload clears. */
  bindAccountState: () => void;
  /**
   * Re-read the cookie identity and adopt it in place: another session, signed out, or another account. A change
   * to another account reloads instead once bindAccountState has run.
   */
  refreshIdentity: () => Promise<void>;
}

const AuthContext = createContext<AuthState>();

/** Reports whether a getMe failure confirms that the session is missing. */
export function isConfirmedLoggedOut(error: unknown): boolean {
  return error instanceof APIError && (error.status === 401 || error.status === 404);
}

/** Names the account that owns account-scoped state; the app tree and the document reload both key on it. */
export function accountKey(u: UserResp): string {
  return `${u.provider}:${u.id}`;
}

export const AuthProvider: ParentComponent = (props) => {
  const nativeFrontend = createFrontendPreparationClient();
  const [ready, setReady] = createSignal(false);
  const [checkError, setCheckError] = createSignal<{ cause: unknown } | null>(null);
  const [providers, setProviders] = createSignal<string[]>([]);
  const [user, setUser] = createSignal<UserResp | null>(null);
  const [frontendPreparation, setFrontendPreparation] = createSignal<FrontendPreparation | null>(null);
  // Module-level caches outlive the account-keyed app tree, so the account they were built for owns the document.
  let documentAccount: string | null = null;
  let disposed = false;

  function publishAuth(message: Record<string, unknown>) {
    if (disposed) return;
    frontendPreparation()?.dispose();
    setFrontendPreparation(nativeFrontend.publishAuth(message));
  }

  function settleIdentity(currentUser: UserResp | null, nativeAccess: boolean) {
    if (disposed) return;
    batch(() => {
      publishAuth({ authChanged: true, nativeAccess });
      setUser(currentUser);
      setReady(true);
    });
  }

  onCleanup(() => {
    disposed = true;
    frontendPreparation()?.dispose();
  });

  // eslint-disable-next-line @typescript-eslint/no-misused-promises -- Solid runs this self-contained initialization without awaiting it.
  onMount(async () => {
    // The backend injects auth state into the served document so the logged-in
    // user is hydrated without a round-trip and the login page never flashes.
    const boot = window.__CAIC_BOOTSTRAP__;
    if (boot) {
      const authProviders = boot.authProviders ?? [];
      setProviders(authProviders);
      settleIdentity(boot.user ?? null, authProviders.length === 0 || (boot.user !== undefined && boot.user !== null));
      return;
    }
    // Fallback for documents served without injection (e.g. the Vite dev
    // server): fetch config from the public /server-info endpoint (the /api/
    // variant is session-gated and would 401 before login completes).
    let settled = false;
    let nativeAccess = false;
    let failure: unknown;
    try {
      const res = await fetchCaic("/server-info/config", undefined);
      if (!res.ok) throw await responseError(res);
      const cfg = (await res.json()) as Config;
      const authProviders = cfg.authProviders ?? [];
      setProviders(authProviders);
      if (authProviders.length === 0) {
        settled = true;
        nativeAccess = true;
      } else {
        try {
          const me = await api.getMe();
          setUser(me);
          settled = true;
          nativeAccess = true;
        } catch (error) {
          // /api/caic/v2/auth/me returns 404 when there is no user; 401 also confirms no session.
          settled = isConfirmedLoggedOut(error);
          failure = error;
        }
      }
    } catch (error) {
      failure = error;
    } finally {
      if (settled) settleIdentity(user(), nativeAccess);
      else if (!disposed) setCheckError({ cause: failure });
    }
  });

  const isAdmin = () => {
    const role = user()?.role;
    return providers().length === 0 || role === RoleAdmin || role === RoleSuperAdmin;
  };

  const logout = async () => {
    if (disposed) return;
    const previousUser = user();
    const sessionID = previousUser?.sessionID;
    if (!sessionID) {
      reloadIdentity();
      return;
    }
    batch(() => {
      publishAuth({ authChanging: true });
      setReady(false);
    });
    try {
      await api.logout(sessionID);
    } catch {
      if (disposed) return;
      try {
        await refreshIdentity();
      } catch {
        if (disposed) return;
        setUser(previousUser);
        setReady(true);
      }
      return;
    }
    settleIdentity(null, false);
  };

  const confirmLoggedOut = () => {
    settleIdentity(null, false);
  };

  const reloadIdentity = (destination?: string) => {
    if (disposed) return;
    if (ready()) publishAuth({ authChanging: true });
    setReady(false);
    if (destination) window.location.assign(destination);
    else window.location.reload();
  };

  const bindAccountState = () => {
    const u = user();
    if (u) documentAccount ??= accountKey(u);
  };

  const refreshIdentity = async (): Promise<void> => {
    if (disposed) return;
    const shown = user();
    let fresh: UserResp | null;
    try {
      fresh = await validatedClient(createApiClient, (url, init) =>
        fetchCaic(url, { ...init, cache: "no-store" }),
      ).getMe();
    } catch (error) {
      if (disposed || user() !== shown) return;
      if (!isConfirmedLoggedOut(error)) throw error;
      fresh = null;
    }
    if (disposed || user() !== shown) return;
    if (fresh && shown && fresh.sessionID === shown.sessionID && ready()) {
      setUser(fresh);
      return;
    }
    if (fresh && documentAccount !== null && accountKey(fresh) !== documentAccount) {
      reloadIdentity();
      return;
    }
    // logout() already announced the change while it holds readiness.
    if (ready()) publishAuth({ authChanging: true });
    settleIdentity(fresh, fresh !== null);
  };

  return (
    <AuthContext.Provider
      value={{
        ready,
        checkError,
        providers,
        user,
        isAdmin,
        frontendPreparation,
        logout,
        confirmLoggedOut,
        reloadIdentity,
        bindAccountState,
        refreshIdentity,
      }}
    >
      {props.children}
    </AuthContext.Provider>
  );
};

export function useAuth(): AuthState {
  const ctx = useContext(AuthContext);
  if (!ctx) throw new Error("useAuth must be used inside AuthProvider");
  return ctx;
}
