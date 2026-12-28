// Writes text to the clipboard and words the cause when the browser has none.

import { CauseError } from "@gomodedev/gomode/web/Errors";

/** copyText copies text. A browser offers no clipboard over plain HTTP, except on localhost. */
export async function copyText(text: string): Promise<void> {
  if (!navigator.clipboard) throw new CauseError("The browser offers no clipboard on this page.");
  await navigator.clipboard.writeText(text);
}
