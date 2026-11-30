// Parses and formats settings durations, which the API holds as seconds with millisecond precision.

const msPerSecond = 1000;
const secondsPerMinute = 60;
const secondsPerHour = 60 * secondsPerMinute;

// parseDuration returns the positive duration in value, such as "1m31s", in
// seconds rounded to the millisecond, or null when value is malformed.
export function parseDuration(value: string): number | null {
  const input = value.trim();
  if (!input) return null;

  const part = /(\d+(?:\.\d+)?)(h|m|s)/gy;
  const unitSeconds = { h: secondsPerHour, m: secondsPerMinute, s: 1 } as const;
  let seconds = 0;
  let offset = 0;
  let count = 0;
  while (offset < input.length) {
    part.lastIndex = offset;
    const match = part.exec(input);
    if (!match) return null;
    seconds += Number(match[1]) * unitSeconds[match[2] as keyof typeof unitSeconds];
    offset = part.lastIndex;
    count++;
  }

  const ms = Math.round(seconds * msPerSecond);
  return count > 0 && Number.isSafeInteger(ms) && ms > 0 ? ms / msPerSecond : null;
}

// formatDuration writes seconds in the compact syntax parseDuration reads.
export function formatDuration(seconds: number): string {
  const ms = Math.round(seconds * msPerSecond);
  if (!Number.isSafeInteger(ms) || ms <= 0) return "0s";

  let wholeSeconds = Math.floor(ms / msPerSecond);
  const fractionalMs = ms % msPerSecond;
  const hours = Math.floor(wholeSeconds / secondsPerHour);
  wholeSeconds %= secondsPerHour;
  const minutes = Math.floor(wholeSeconds / secondsPerMinute);
  const secs = wholeSeconds % secondsPerMinute;
  const parts: string[] = [];
  if (hours > 0) parts.push(`${hours}h`);
  if (minutes > 0) parts.push(`${minutes}m`);
  if (secs > 0 || fractionalMs > 0 || parts.length === 0) {
    const fraction = fractionalMs > 0 ? `.${String(fractionalMs).padStart(3, "0").replace(/0+$/, "")}` : "";
    parts.push(`${secs}${fraction}s`);
  }
  return parts.join("");
}
