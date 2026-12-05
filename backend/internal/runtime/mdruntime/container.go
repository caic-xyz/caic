// Package mdruntime adapts md containers to caic runtime interfaces.

package mdruntime

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"sync"

	"github.com/caic-xyz/md"
	"github.com/caic-xyz/md/containers"

	"github.com/caic-xyz/caic/backend/internal/runtime"
)

// New creates an [md.Client] for the md runtime adapter.
// A nil runtime lets md discover the preferred runtime.
func New(ctx context.Context, log *slog.Logger, githubToken, controlPath string, rt containers.Runtime) (*md.Client, error) {
	if log == nil {
		return nil, errors.New("logger is required")
	}
	logger := log.With("cmp", "md")
	c, err := md.New(ctx, logger, rt, &SlogWriter{Context: ctx, Logger: logger, Phase: "init"})
	if err != nil {
		return nil, err
	}
	// TODO: github.com/caic-xyz/md's internal sshControlArgs (client.go) does not
	// set ServerAliveInterval/ServerAliveCountMax. Because OpenSSH runs keepalives
	// only in the ControlMaster process, a caic one-shot command that reuses a
	// master started by md within its 5s ControlPersist window inherits no
	// keepalive. Follow up in md to align internal SSH keepalives or accept
	// caller-supplied SSH options on md.Client.
	c.ControlPath = controlPath
	c.GithubToken = githubToken
	return c, nil
}

// InstancesFromMD converts md container handles to runtime-neutral instances.
func InstancesFromMD(ctx context.Context, mdContainers []*md.Container) []runtime.Instance {
	if len(mdContainers) == 0 {
		return nil
	}
	out := make([]runtime.Instance, len(mdContainers))
	for i, c := range mdContainers {
		out[i] = runtime.Instance{
			ID:            runtime.ID(c.Name),
			AgentTarget:   runtime.ConnectionTarget{SSHHost: c.Name, SSHControlPath: c.ControlPath},
			State:         c.State,
			Repos:         fromMDRepos(c.Repos),
			Tailscale:     c.Tailscale,
			TailscaleFQDN: c.TailscaleNode(ctx).FQDN,
			USB:           c.USB,
			Display:       c.Display,
			Sudo:          c.Sudo,
			VNCPort:       int(c.VNCPort),
		}
	}
	return out
}

// SlogWriter is an [io.Writer] that logs each complete line via [slog.Logger].
// Use it instead of [io.Discard] so md output is captured in structured logs.
type SlogWriter struct {
	Context context.Context
	Logger  *slog.Logger
	// Phase labels the log entries (e.g. "launch", "warmup").
	Phase string

	mu  sync.Mutex
	buf []byte
}

// Write logs complete non-empty lines from p and buffers incomplete tails.
func (w *SlogWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 {
			break
		}
		line := string(bytes.TrimSpace(w.buf[:i]))
		w.buf = w.buf[i+1:]
		if line != "" {
			w.Logger.InfoContext(w.Context, "md", "phase", w.Phase, "msg", line)
		}
	}
	return len(p), nil
}
