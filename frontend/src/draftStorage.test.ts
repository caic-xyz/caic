// Tests that stored drafts return once, and only to the account that wrote them.
import { beforeEach, describe, it } from "node:test";
import { expect } from "@tests/expect";
import { saveDrafts, takeDrafts } from "./draftStorage";

const drafts = { prompt: "new task", inputs: [["task1", "follow-up"]] as [string, string][] };
const none = { prompt: "", inputs: [] };

describe("draftStorage", () => {
  beforeEach(() => sessionStorage.clear());

  it("returns the drafts to their account once", () => {
    saveDrafts("github:1", drafts);
    expect(takeDrafts("github:1")).toMatchObject(drafts);
    expect(takeDrafts("github:1")).toEqual(none);
  });

  it("withholds and forgets the drafts of another account", () => {
    saveDrafts("github:1", drafts);
    expect(takeDrafts("github:2")).toEqual(none);
    expect(takeDrafts("github:1")).toEqual(none);
  });

  it("starts empty from damaged content", () => {
    saveDrafts("github:1", drafts);
    const key = sessionStorage.key(0);
    if (key === null) throw new Error("drafts were not stored");
    sessionStorage.setItem(key, "{");
    expect(takeDrafts("github:1")).toEqual(none);
  });
});
