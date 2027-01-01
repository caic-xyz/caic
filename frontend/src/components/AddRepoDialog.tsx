// Modal dialog that adds a repository: clones a URL, or first creates it on GitHub, in the signed-in user's account or an organization.

import { createSignal, For, type JSX, Show, splitProps } from "solid-js";

import type { RepoVisibility } from "@sdk/types.gen";
import type { ErrorMessage } from "@gomodedev/gomode/web/Errors";
import { APIError } from "@sdk/api.gen";
import { useAppState } from "../AppState";
import { api } from "../api";
import { errorMessage } from "../errors";
import Alert from "./Alert";
import Button from "./Button";
import { ControlSelect } from "./FormControls";
import ModalDialog from "./ModalDialog";
import styles from "./AddRepoDialog.module.css";

type RepoSource = "clone" | "create";

const sources: readonly { value: RepoSource; label: string }[] = [
  { value: "clone", label: "Clone from URL" },
  { value: "create", label: "New on GitHub" },
];

const visibilities: readonly { value: RepoVisibility; label: string }[] = [
  { value: "private", label: "Private" },
  { value: "public", label: "Public" },
];

// The server's rule, applied as the user types: GitHub would replace other characters without reporting it.
function normalizeName(value: string): string {
  return value.replace(/[^a-zA-Z0-9._-]+/g, "-").replace(/^[^a-zA-Z0-9]+/, "");
}

// A sign-in from before caic requested read:org cannot list organizations.
function lacksScope(cause: unknown): boolean {
  return cause instanceof APIError && cause.code === "FORGE_SCOPE_MISSING";
}

export default function AddRepoDialog() {
  const s = useAppState();
  let form!: HTMLFormElement;
  const [source, setSource] = createSignal<RepoSource>("clone");
  const [url, setURL] = createSignal("");
  const [path, setPath] = createSignal("");
  const [name, setName] = createSignal("");
  const [owner, setOwner] = createSignal("");
  const [orgs, setOrgs] = createSignal<readonly string[]>([]);
  const [orgsLoading, setOrgsLoading] = createSignal(false);
  const [orgsError, setOrgsError] = createSignal<{ cause: unknown } | null>(null);
  let orgsLoaded = false;
  const [description, setDescription] = createSignal("");
  const [visibility, setVisibility] = createSignal<RepoVisibility>("private");
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal<ErrorMessage | null>(null);
  const creating = () => source() === "create";
  const title = () => (s.gitHubAccount() === null ? "Clone Repository" : "Add Repository");
  const canSubmit = () => !busy() && (creating() ? name() : url().trim()) !== "";

  function selectSource(value: RepoSource) {
    setSource(value);
    setError(null);
    if (creating()) void loadOrgs();
  }

  // A failure leaves the user's own account; choosing the source again retries.
  async function loadOrgs() {
    if (orgsLoaded || orgsLoading()) return;
    setOrgsLoading(true);
    setOrgsError(null);
    try {
      setOrgs((await api.listGitHubOrgs()).orgs);
      orgsLoaded = true;
    } catch (cause: unknown) {
      setOrgsError({ cause });
    } finally {
      setOrgsLoading(false);
    }
  }

  // After creating a repository, the dialog moves to cloning its URL, so a retry after a failed clone does not create
  // it again.
  async function submit() {
    if (!canSubmit()) return;
    let action = "clone the repository";
    setBusy(true);
    setError(null);
    try {
      if (creating()) {
        action = "create the repository";
        // GitHub drops the suffix.
        setName(name().replace(/(\.git)+$/, ""));
        const text = description().trim();
        const created = await api.createGitHubRepo({
          name: name(),
          visibility: visibility(),
          ...(owner() ? { owner: owner() } : {}),
          ...(text ? { description: text } : {}),
        });
        action = "clone the new GitHub repository";
        setURL(created.url);
        setPath("");
        setSource("clone");
      }
      await s.addRepo(url().trim(), path().trim());
    } catch (e: unknown) {
      setError(errorMessage(e, action));
      setBusy(false);
      // Disabling the fields dropped the focus. The first one, the name or the URL, is the one to correct.
      form.querySelector<HTMLInputElement>("input[type='text']")?.focus();
    }
  }

  return (
    <ModalDialog
      class={styles.dialog}
      onClose={() => s.setAddRepoOpen(false)}
      dismissOnBackdrop={!busy()}
      dismissOnEscape={!busy()}
    >
      <form
        ref={form}
        class={styles.form}
        aria-label={title()}
        onSubmit={(e) => {
          e.preventDefault();
          void submit();
        }}
      >
        <h2 class={styles.title}>{title()}</h2>
        <Show when={s.gitHubAccount() !== null}>
          <fieldset class={styles.sources} aria-label="Source" disabled={busy()}>
            <For each={sources}>
              {(option) => (
                <label class={styles.source}>
                  <input
                    type="radio"
                    name="source"
                    value={option.value}
                    checked={source() === option.value}
                    onChange={() => selectSource(option.value)}
                  />
                  {option.label}
                </label>
              )}
            </For>
          </fieldset>
        </Show>
        <Show
          when={creating()}
          fallback={
            <>
              <Field
                label="URL"
                value={url()}
                onValue={setURL}
                placeholder="https://github.com/org/repo.git"
                disabled={busy()}
                data-testid="clone-url"
                autofocus
              />
              <Field
                label="Path"
                optional
                value={path()}
                onValue={setPath}
                placeholder="Derived from URL if empty"
                disabled={busy()}
              />
            </>
          }
        >
          <div class={styles.row}>
            <Field
              label="Name"
              value={name()}
              onValue={setName}
              normalize={normalizeName}
              maxLength={100}
              placeholder="my-project"
              autocomplete="off"
              autocapitalize="none"
              spellcheck={false}
              disabled={busy()}
            />
            <label class={styles.label}>
              Owner
              <ControlSelect value={owner()} onChange={(e) => setOwner(e.currentTarget.value)} disabled={busy()}>
                <option value="">{s.gitHubAccount()}</option>
                <For each={orgs()}>
                  {(org) => (
                    <option value={org} selected={org === owner()}>
                      {org}
                    </option>
                  )}
                </For>
                <Show when={orgsLoading()}>
                  <option disabled>Loading organizations…</option>
                </Show>
              </ControlSelect>
            </label>
          </div>
          <Show when={orgsError()}>
            {(e) => (
              <Show
                when={lacksScope(e().cause)}
                fallback={<Alert error={errorMessage(e().cause, "list your organizations")} />}
              >
                <a class={styles.signIn} href="/auth/github/start?next=%2F" rel="external">
                  Sign in with GitHub again to list your organizations
                </a>
              </Show>
            )}
          </Show>
          <Field
            label="Description"
            optional
            value={description()}
            onValue={setDescription}
            placeholder="Also shown in the README"
            disabled={busy()}
          />
          <fieldset class={styles.visibility} disabled={busy()}>
            <legend class={styles.legend}>Visibility</legend>
            <For each={visibilities}>
              {(option) => (
                <label class={styles.option}>
                  <input
                    type="radio"
                    name="visibility"
                    value={option.value}
                    checked={visibility() === option.value}
                    onChange={() => setVisibility(option.value)}
                  />
                  {option.label}
                </label>
              )}
            </For>
          </fieldset>
        </Show>
        <Show when={error()}>{(message) => <Alert error={message()} />}</Show>
        <div class={styles.actions}>
          <button type="button" class={styles.cancelBtn} onClick={() => s.setAddRepoOpen(false)} disabled={busy()}>
            Cancel
          </button>
          <Button type="submit" disabled={!canSubmit()} loading={busy()}>
            {creating() ? "Create" : "Clone"}
          </Button>
        </div>
      </form>
    </ModalDialog>
  );
}

type FieldProps = Omit<JSX.InputHTMLAttributes<HTMLInputElement>, "onInput" | "class" | "type"> & {
  label: string;
  optional?: boolean;
  onValue: (value: string) => void;
  /** Rewrites the text as the user types. */
  normalize?: (value: string) => string;
  "data-testid"?: string;
};

function Field(props: FieldProps) {
  const [local, input] = splitProps(props, ["label", "optional", "onValue", "normalize"]);
  function handleInput(el: HTMLInputElement) {
    const normalize = local.normalize;
    const value = normalize ? normalize(el.value) : el.value;
    // Write the element directly: when the normalized text equals the signal's value, no update reaches it.
    if (normalize && value !== el.value) {
      const caret = normalize(el.value.slice(0, el.selectionStart ?? el.value.length)).length;
      el.value = value;
      el.setSelectionRange(caret, caret);
    }
    local.onValue(value);
  }
  return (
    <label class={styles.label}>
      <span>
        {local.label}
        <Show when={local.optional}>
          {" "}
          <span class={styles.optional}>(optional)</span>
        </Show>
      </span>
      <input {...input} type="text" class={styles.input} onInput={(e) => handleInput(e.currentTarget)} />
    </label>
  );
}
