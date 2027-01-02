// Lays work out on a clock that stops while nothing works, so that waits take no width.

// WorkSpan is in epoch milliseconds.
export interface WorkSpan {
  start: number;
  end: number;
}

// WorkCut is where the clock stopped for long.
export interface WorkCut {
  // at is the position on the clock, and ms how long it stopped there.
  at: number;
  ms: number;
  // asking marks a stop during which a question waited for its answer.
  asking: boolean;
}

export interface WorkClock {
  // total is the length of the clock, in milliseconds of work.
  total: number;
  // at is the position of a time: the work done until then, from zero to total.
  at: (time: number) => number;
  cuts: readonly WorkCut[];
}

// A shorter stop is not worth a mark.
const minCutMs = 3_600_000;

function union(spans: readonly WorkSpan[]): WorkSpan[] {
  const merged: WorkSpan[] = [];
  for (const span of spans.filter(({ start, end }) => end > start).sort((a, b) => a.start - b.start)) {
    const last = merged.at(-1);
    if (last && span.start <= last.end) last.end = Math.max(last.end, span.end);
    else merged.push({ start: span.start, end: span.end });
  }
  return merged;
}

// subtract removes waits from work. Both are unions.
function subtract(work: readonly WorkSpan[], waits: readonly WorkSpan[]): WorkSpan[] {
  return work.flatMap(({ start, end }) => {
    const rest: WorkSpan[] = [];
    for (const wait of waits) {
      if (wait.end <= start || wait.start >= end) continue;
      if (wait.start > start) rest.push({ start, end: wait.start });
      start = wait.end;
    }
    if (start < end) rest.push({ start, end });
    return rest;
  });
}

// workClock runs while any work does, except during asks, when only an answer
// was awaited. It is null without work.
export function workClock(work: readonly WorkSpan[], asks: readonly WorkSpan[]): WorkClock | null {
  const waits = union(asks);
  let total = 0;
  const pieces = subtract(union(work), waits).map((span) => {
    const piece = { ...span, at: total };
    total += span.end - span.start;
    return piece;
  });
  if (pieces.length === 0) return null;
  const cuts = pieces.slice(1).flatMap((piece, i) => {
    const stopped = pieces[i]?.end ?? piece.start;
    if (piece.start - stopped < minCutMs) return [];
    const asking = waits.some((wait) => wait.start < piece.start && wait.end > stopped);
    return [{ at: piece.at, ms: piece.start - stopped, asking }];
  });
  return {
    total,
    cuts,
    at: (time) => {
      // The last piece that started by then.
      let low = 0;
      let high = pieces.length;
      while (low < high) {
        const middle = (low + high) >> 1;
        if ((pieces[middle]?.start ?? Infinity) <= time) low = middle + 1;
        else high = middle;
      }
      const piece = pieces[low - 1];
      return piece ? piece.at + Math.min(time, piece.end) - piece.start : 0;
    },
  };
}
