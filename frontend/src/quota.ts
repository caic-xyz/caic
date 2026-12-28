// Task quota countdown shared by task cards and details.

export function formatQuotaCountdown(resetsAt: Date | undefined, now: number): string {
  const diffMs = (resetsAt?.getTime() ?? Number.NaN) - now;
  if (!Number.isFinite(diffMs) || diffMs <= 0) return "now";

  const totalMinutes = Math.ceil(diffMs / 60_000);
  if (totalMinutes < 60) return `${totalMinutes}m`;

  const hours = Math.floor(totalMinutes / 60);
  const minutes = totalMinutes % 60;
  if (hours < 24) return `${hours}h ${minutes}m`;

  const days = Math.floor(hours / 24);
  return `${days}d ${hours % 24}h`;
}
