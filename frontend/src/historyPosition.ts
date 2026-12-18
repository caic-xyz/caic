// Compares canonical output positions and builds position lookup keys.
import type { HistoryPosition } from "@sdk/types.gen";

export function compareHistoryPosition(a: HistoryPosition, b: HistoryPosition): number {
  return a.recordID - b.recordID || a.index - b.index;
}

export function historyPositionKey(position: HistoryPosition): string {
  return `${position.recordID}:${position.index}`;
}
