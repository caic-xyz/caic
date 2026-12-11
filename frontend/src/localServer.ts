// Loopback origin detection: navigator.onLine describes network interfaces,
// not loopback, so a local caic server must not gate on the browser's
// network state. Only remote origins do.

export const localServer = /^(localhost|127\.0\.0\.1|\[::1\])$/i.test(window.location.hostname);
