// Lays work out on a wall-clock axis that shortens long pauses, so an overnight wait does not flatten the work around it.

// WorkSpan is in epoch milliseconds.
export interface WorkSpan {
  start: number;
  end: number;
}

// AxisPiece places a period of the axis at from, over length, as shares of its width.
export interface AxisPiece extends WorkSpan {
  from: number;
  length: number;
}

export interface WorkAxis extends WorkSpan {
  // work holds the periods drawn to one scale, and pauses the shortened ones between them.
  work: readonly AxisPiece[];
  pauses: readonly AxisPiece[];
  // share is a time's position on the axis from 0 to 1. Times outside the axis clamp to its ends.
  share: (time: number) => number;
}

// A pause takes at most this share of the axis, and all pauses together at most
// maxPauses. One that would take less to scale keeps its length.
const maxPause = 0.03;
const maxPauses = 0.3;

// workAxis spans the first start to the last end. It is null without spans.
export function workAxis(spans: readonly WorkSpan[]): WorkAxis | null {
  const work: WorkSpan[] = [];
  for (const span of spans.toSorted((a, b) => a.start - b.start)) {
    const previous = work.at(-1);
    if (previous && span.start <= previous.end) previous.end = Math.max(previous.end, span.end);
    else work.push({ start: span.start, end: span.end });
  }
  const first = work[0];
  const last = work.at(-1);
  if (!first || !last) return null;

  // Keeping a short pause to scale lengthens the scaled time that the next
  // shortest is compared with, so decide from the shortest up.
  const between = work.slice(1).map((span, i) => ({ start: work[i]?.end ?? span.start, end: span.start }));
  const pauseShare = Math.min(maxPause, maxPauses / Math.max(1, between.length));
  let scaled = work.reduce((sum, span) => sum + span.end - span.start, 0);
  const shortened = new Set<WorkSpan>();
  for (const pause of between.toSorted((a, b) => a.end - a.start - (b.end - b.start))) {
    const length = pause.end - pause.start;
    if (length > (scaled + length) * pauseShare) shortened.add(pause);
    else scaled += length;
  }

  const perMs = (1 - shortened.size * pauseShare) / Math.max(1, scaled);
  const pieces: AxisPiece[] = [];
  const pauses: AxisPiece[] = [];
  let from = 0;
  let start = first.start;
  const push = (end: number) => {
    const length = (end - start) * perMs;
    pieces.push({ start, end, from, length });
    from += length;
  };
  for (const pause of between) {
    if (!shortened.has(pause)) continue;
    push(pause.start);
    pauses.push({ ...pause, from, length: pauseShare });
    from += pauseShare;
    start = pause.end;
  }
  push(last.end);
  const all = [...pieces, ...pauses].sort((a, b) => a.start - b.start || a.end - b.end);
  return {
    start: first.start,
    end: last.end,
    work: pieces,
    pauses,
    share: (time) => {
      if (time <= first.start) return 0;
      const piece = all.find((candidate) => time <= candidate.end);
      if (!piece) return Math.min(1, from);
      return piece.from + (piece.length * (time - piece.start)) / Math.max(1, piece.end - piece.start);
    },
  };
}

// axisTicks places multiples of step from the axis start that fall in its work,
// as shares of the width. label is the width of one label, which starts at its
// tick; the axis end keeps room for its own.
export function axisTicks(axis: WorkAxis, step: number, label: number): { elapsed: number; share: number }[] {
  const ticks: { elapsed: number; share: number }[] = [];
  for (const piece of axis.work) {
    const firstTick = Math.ceil((piece.start - axis.start) / step);
    for (let i = firstTick; axis.start + i * step <= piece.end; i++) {
      const share = axis.share(axis.start + i * step);
      const last = ticks.at(-1);
      if (share <= 1 - 2 * label && (!last || share - last.share >= label)) ticks.push({ elapsed: i * step, share });
    }
  }
  return ticks;
}
