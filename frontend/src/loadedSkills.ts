// Lists the skills that a subagent run loaded, merging repeated loads of one skill.

import type { EventMessage, EventSkillLoad } from "@sdk/types.gen";

// loadedSkills returns each skill that the events load once, in order of first
// load. Codex reads a skill again on every turn, and a harness can omit the path
// or report it relative to the home directory. Skills that share a name but not
// a file stay apart.
export function loadedSkills(events: readonly EventMessage[]): EventSkillLoad[] {
  const out: EventSkillLoad[] = [];
  for (const { skillLoad: load } of events) {
    if (!load) continue;
    const i = out.findIndex((seen) => sameSkill(seen, load));
    if (i < 0) out.push(load);
    else if (!out[i]?.path) out[i] = load;
  }
  return out;
}

function sameSkill(a: EventSkillLoad, b: EventSkillLoad): boolean {
  if (a.skill !== b.skill) return false;
  if (!a.path || !b.path || a.path === b.path) return true;
  return homeRelative(a.path, b.path) || homeRelative(b.path, a.path);
}

// homeRelative reports whether rel is a `~/` path that can name the absolute
// path abs. The task's home is unknown here, so it compares what follows it.
function homeRelative(rel: string, abs: string): boolean {
  return rel.startsWith("~/") && abs.startsWith("/") && abs.endsWith(rel.slice(1));
}
