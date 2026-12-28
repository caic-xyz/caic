// Tests loadedSkills merging of repeated, pathless, and home-relative loads.
import assert from "node:assert/strict";
import { describe, it } from "node:test";
import type { EventSkillLoad } from "@sdk/types.gen";
import { loadedSkills } from "./loadedSkills";

const load = (skill: string, path?: string) => ({
  kind: "skillLoad" as const,
  ts: 0,
  skillLoad: { skill, ...(path ? { path } : {}) } satisfies EventSkillLoad,
});

describe("loadedSkills", () => {
  it("lists a skill once however its loads name the file", () => {
    const path = "/home/user/.agents/skills/review/SKILL.md";
    assert.deepEqual(
      loadedSkills([
        load("review"),
        load("review", path),
        load("review", "~/.agents/skills/review/SKILL.md"),
        load("review"),
      ]),
      [{ skill: "review", path }],
    );
  });
  it("keeps skills that share a name but not a file, in order of first load", () => {
    const skills = [load("b", "/b/SKILL.md"), load("a", "/x/a/SKILL.md"), load("a", "/y/a/SKILL.md")];
    assert.deepEqual(
      loadedSkills(skills),
      skills.map((event) => event.skillLoad),
    );
  });
});
