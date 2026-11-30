// Applies a task-list patch, whose members are raw wire JSON, to a decoded Task.

import type { Task } from "@sdk/types.gen";
import { validateTask } from "@sdk/validate.gen";

/** Encode every Date in value as Unix seconds, the wire form of a time. */
function toWire(value: unknown): unknown {
  if (value instanceof Date) return value.getTime() / 1000;
  if (Array.isArray(value)) return value.map(toWire);
  if (value !== null && typeof value === "object") {
    return Object.fromEntries(Object.entries(value).map(([k, v]) => [k, toWire(v)]));
  }
  return value;
}

/** Task members whose type admits null; the others are omitted when unset. */
type NullableKey = { [K in keyof Task]-?: null extends Task[K] ? K : never }[keyof Task];

/** Every nullable Task member. The type requires a new one to be listed. */
const nullableKeys: Record<NullableKey, true> = { pendingInput: true };

/**
 * Return task with patch applied. A patch carries wire members, so times are
 * numbers; the merged task is validated again, which decodes them to Date.
 * A null member stays null on a nullable member and clears any other.
 * Members the patch does not name keep their identity, so keyed lists such as
 * the repository links keep their elements, and the focus they hold.
 */
export function applyWirePatch(task: Task, patch: Record<string, unknown>): Task {
  const merged = { ...(toWire(task) as Record<string, unknown>), ...patch };
  for (const [k, v] of Object.entries(patch)) {
    if (v === null && !Object.hasOwn(nullableKeys, k)) delete merged[k];
  }
  const decoded = validateTask(merged) as unknown as Record<string, unknown>;
  const next: Record<string, unknown> = { ...task };
  for (const k of Object.keys(patch)) {
    if (Object.hasOwn(decoded, k)) next[k] = decoded[k];
    else delete next[k];
  }
  return next as unknown as Task;
}
