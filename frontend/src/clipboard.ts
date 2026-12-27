// Writes text to the clipboard and words the cause when the browser has none.

/** copyText copies text. A browser offers no clipboard over plain HTTP, except on localhost. */
export async function copyText(text: string): Promise<void> {
  if (!navigator.clipboard) throw new Error("The browser offers no clipboard on this page.");
  await navigator.clipboard.writeText(text);
}
