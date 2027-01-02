// Packs stretches of time that overlap into the rows of a timeline lane.

// A shorter mark still draws at a visible width, so packing keeps marks this share of the axis apart.
const minShare = 0.004;

// packRows places each item in the first row that is free when it starts, on an axis as long as total.
export function packRows<T>(
  items: readonly T[],
  total: number,
  start: (item: T) => number,
  end: (item: T) => number,
): T[][] {
  const gap = total * minShare;
  const rows: { free: number; items: T[] }[] = [];
  for (const item of items.toSorted((a, b) => start(a) - start(b))) {
    const from = start(item);
    const free = Math.max(end(item), from + gap);
    const row = rows.find((candidate) => candidate.free <= from);
    if (row) {
      row.items.push(item);
      row.free = free;
    } else rows.push({ free, items: [item] });
  }
  return rows.map((row) => row.items);
}
