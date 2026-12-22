// relay embed: relay_v2.py, persistent agent relay across SSH disconnects and backend restarts

// Package relay embeds the maintained Python relay used for writable task logs inside containers.
//
// The relay is a persistent process relay that keeps coding agents alive
// inside containers across SSH disconnections and backend restarts.
// [github.com/caic-xyz/caic/backend/internal/agent] deploys and drives it.
package relay

import _ "embed"

// ScriptV2 is the maintained Python relay with canonical agent framing.
// V2 identifies the relay implementation, not the physical task-log format.
// Relay and task-log versions are independent. The records this relay writes
// are the same in task-log formats v3 and v4. Implementation size does not define a version boundary.
//
// Compatibility has three independent boundaries:
//   - Physical task logs: preserve supported record bytes, field meanings, and
//     replay semantics. An incompatible format needs a new log version and
//     independent data types. Remove unsupported historical readers.
//     This version belongs to the persisted metadata header,
//     not to the Python implementation.
//   - Live relay protocol: preserve framing, control messages, byte offsets,
//     attach, MCP routing, and shutdown across backend restarts. A backend must
//     adopt supported existing daemons without replacing them. An incompatible
//     change increments [Protocol] and needs an adapter for the previous version
//     or a declared unsupported boundary.
//   - Launch CLI: caic deploys the embedded script before starting a new daemon.
//     Update CLI arguments and callers together. Such coordinated changes need
//     no protocol or log version bump when live adoption and replay stay valid.
//     Existing daemons attach through their deployed script, not a new launch.
//
// Freeze another implementation only when a supported historical contract
// requires it. Test historical log reading and backend adoption of an existing
// daemon, not only fresh startup. Preserve supported harness configuration
// formats and task isolation regardless of which boundary changes.
//
//go:embed relay_v2.py
var ScriptV2 []byte

// Protocol is the live relay protocol version this backend can attach to. The
// daemon reports its own version in relay_start, the first record it writes,
// which the backend reads before attachment. A daemon that reports none predates
// that record and has version 1. PROTOCOL in relay_v2.py must match.
const Protocol = 1
