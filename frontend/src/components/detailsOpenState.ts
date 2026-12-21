// Module-level store for <details> open/closed state that survives remounts on task switching.

// Keys: "<taskId>:tool:<toolIdentity>", "<taskId>:group:<id>", "thinking:<messageIdentity, or first event ts>", "progress".
export const detailsOpenState = new Map<string, boolean>();
