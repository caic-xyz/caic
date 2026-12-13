// Tests for forge commit browse URL construction.

import assert from "node:assert/strict";
import { describe, it } from "node:test";

import { forgeCommitURL } from "./forgeLink";

const sha = "1fac855b1234567890abcdef1234567890abcdef";

describe("forgeCommitURL", () => {
  it("links a GitHub remote commit", () => {
    assert.equal(
      forgeCommitURL("github", "https://github.com/caic-xyz/caic", sha),
      `https://github.com/caic-xyz/caic/commit/${sha}`,
    );
  });

  it("links a GitLab remote commit", () => {
    assert.equal(
      forgeCommitURL("gitlab", "https://gitlab.com/group/project", sha),
      `https://gitlab.com/group/project/-/commit/${sha}`,
    );
  });

  it("returns no link without a forge or remote", () => {
    assert.equal(forgeCommitURL(undefined, "https://example.org/o/r", sha), null);
    assert.equal(forgeCommitURL("github", undefined, sha), null);
  });
});
