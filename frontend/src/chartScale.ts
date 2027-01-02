// Picks round steps and ticks for the axes of tokens, money, and durations.

// Scale is an axis from zero to top, with a tick at each step.
export interface Scale {
  top: number;
  step: number;
}

// Absorbs the rounding of decimal steps below one, such as three times 0.1.
const epsilon = 1e-9;

// decimalStep is the 1, 2, or 5 power-of-ten step that divides an axis into at
// most parts intervals.
export function decimalStep(max: number, parts: number): number {
  const rough = max / parts;
  if (!(rough > 0)) return 1;
  const magnitude = 10 ** Math.floor(Math.log10(rough));
  return [1, 2, 5].map((factor) => factor * magnitude).find((step) => step >= rough - epsilon) ?? 10 * magnitude;
}

// roundScale tops out at the first step at or above max, and is never empty.
export function roundScale(max: number, step: number): Scale {
  return { step, top: Math.max(1, Math.ceil(max / step - epsilon)) * step };
}

// axisTicks lists zero and each step up to max.
export function axisTicks(max: number, step: number): number[] {
  return Array.from({ length: Math.floor(max / step + epsilon) + 1 }, (_, i) => i * step);
}
