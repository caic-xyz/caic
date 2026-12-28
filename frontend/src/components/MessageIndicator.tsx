// Navbar icon for failures and notices with no control on screen; it opens the list of them.

import { createSignal, For, Show } from "solid-js";
import CloseIcon from "@material-symbols/svg-400/outlined/close.svg?solid";
import { ErrorDetails } from "@gomodedev/gomode/web/ErrorDetails";
import { defaultErrorMessages } from "@gomodedev/gomode/web/ErrorMessages";
import WarningIcon from "@material-symbols/svg-400/outlined/warning.svg?solid";

import { useAppState } from "../AppState";
import { countLabel } from "../formatting";
import ActionButton from "./ActionButton";
import Dropdown from "./Dropdown";
import styles from "./MessageIndicator.module.css";

export default function MessageIndicator(props: {
  // onEmptied runs when the user dismisses the last message, which removes the
  // indicator and the focus with it.
  onEmptied: () => void;
}) {
  const s = useAppState();
  const [open, setOpen] = createSignal(false);
  let toggle: HTMLButtonElement | undefined;
  const label = () => countLabel(s.warnings().length, "message");

  function dismiss(id: string) {
    s.dismissWarning(id);
    // The pressed button is gone.
    if (s.warnings().length > 0) toggle?.focus();
    else props.onEmptied();
  }

  return (
    <Dropdown
      open={open()}
      onOpenChange={setOpen}
      content={
        <section id="app-messages" class={styles.list} aria-label="Messages">
          <For each={s.warnings()}>
            {(w) => (
              <div class={styles.message} data-kind={w.notice ? "notice" : "failure"}>
                <div class={styles.text}>
                  <span>{w.message}</span>
                  <Show when={w.details.length > 0}>
                    {/* TODO: Render this list through Go Mode's ErrorDetails once it accepts structured children, so
                        its label meets the 24 px minimum target; the native summary here is about 18 px tall. */}
                    <details>
                      <summary>{defaultErrorMessages.errorDetails}</summary>
                      <ul>
                        <For each={w.details}>
                          {(d) => (
                            <li>
                              <strong>{d.repo}</strong>: {d.error}
                            </li>
                          )}
                        </For>
                      </ul>
                    </details>
                  </Show>
                  <ErrorDetails details={w.technical} messages={defaultErrorMessages} />
                </div>
                <ActionButton label="Dismiss message" onClick={() => dismiss(w.id)}>
                  <CloseIcon width={16} height={16} />
                </ActionButton>
              </div>
            )}
          </For>
        </section>
      }
    >
      <button
        ref={toggle}
        type="button"
        class={styles.toggle}
        data-kind={s.warnings().every((w) => w.notice) ? "notice" : "failure"}
        aria-label={label()}
        title={label()}
        aria-expanded={open()}
        aria-controls="app-messages"
        onClick={() => setOpen((v) => !v)}
      >
        <WarningIcon width="1.3em" height="1.3em" aria-hidden="true" />
      </button>
    </Dropdown>
  );
}
