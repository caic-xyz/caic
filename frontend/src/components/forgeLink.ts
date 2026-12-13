// Forge browse URLs for a repository remote, limited to forges with a known URL layout.

import type { Forge } from "@sdk/types.gen";

// forgeCommitURL builds a commit page URL from the task's normalized forge remote.
export function forgeCommitURL(forge: Forge | undefined, remoteURL: string | undefined, sha: string): string | null {
  if (!remoteURL) return null;
  if (forge === "github") return `${remoteURL}/commit/${sha}`;
  if (forge === "gitlab") return `${remoteURL}/-/commit/${sha}`;
  return null;
}
