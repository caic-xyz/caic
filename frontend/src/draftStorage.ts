// Session storage for unsent prompt text, so a page reload keeps it.

const storageKey = "caic.drafts.v1";

/** Unsent prompt text of one account. */
export interface Drafts {
  /** The new-task prompt. */
  prompt: string;
  /** Message drafts as task ID and text. */
  inputs: [string, string][];
}

type StoredDrafts = Drafts & { account: string };

/** Stores the drafts for the page that replaces this one in the same tab. */
export function saveDrafts(account: string, drafts: Drafts): void {
  try {
    sessionStorage.setItem(storageKey, JSON.stringify({ account, ...drafts } satisfies StoredDrafts));
  } catch {
    // Storage is full or blocked, and the page is leaving: nothing can recover the text.
  }
}

/** Returns the drafts that the previous page stored for account, and forgets them. */
export function takeDrafts(account: string): Drafts {
  let stored: StoredDrafts | null = null;
  try {
    stored = JSON.parse(sessionStorage.getItem(storageKey) ?? "null") as StoredDrafts | null;
  } catch {
    // Storage is blocked or its content is damaged.
  }
  clearDrafts();
  return stored?.account === account ? stored : { prompt: "", inputs: [] };
}

/** Forgets the stored drafts. */
export function clearDrafts(): void {
  try {
    sessionStorage.removeItem(storageKey);
  } catch {
    // Storage is blocked, so it holds nothing.
  }
}
