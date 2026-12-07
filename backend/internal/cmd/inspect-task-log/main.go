// Command inspect-task-log folds one task log the way adoption does and prints the resulting task state, quota block, and last messages.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/maruel/ksid"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/backends"
	"github.com/caic-xyz/caic/backend/internal/task"
	"github.com/caic-xyz/caic/backend/internal/task/history"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun"
	"github.com/caic-xyz/caic/backend/internal/taskslog"
)

type config struct {
	dir  string
	tail int
	log  string // Task ID or log path.
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	cfg, err := parseFlags(args, out)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return err
	}
	path, err := resolveLog(cfg.dir, cfg.log)
	if err != nil {
		return err
	}
	store := history.NewStore(slog.New(slog.DiscardHandler), taskslog.NewStore(filepath.Dir(path)), backends.Default("", nil))
	lt, err := store.LoadSource(path)
	if err == nil {
		err = lt.LoadMessages()
	}
	if err != nil {
		return fmt.Errorf("load %s: %w", path, err)
	}
	tk, err := taskrun.NewTask(ksid.NewID(), agent.Prompt{Text: "replay"}, lt.Harness, "", "", "", "", "")
	if err != nil {
		return err
	}
	// Adoption restores the task as starting before it seeds the history.
	tk.Restore(task.StateStarting, lt.StartedAt)
	tk.SeedTimelineParts(lt.Timeline, nil, lt.Settlements)
	return report(out, path, lt, tk, cfg.tail)
}

func parseFlags(args []string, out io.Writer) (config, error) {
	var cfg config
	fs := flag.NewFlagSet("inspect-task-log", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {
		fs.SetOutput(out)
		_, _ = fmt.Fprintln(out, "usage: inspect-task-log [flags] <task-id|path>\n\nFlags go before the task ID or path. A task ID selects the log <id>-*.jsonl[.zst] in -dir.\n\nFlags:")
		fs.PrintDefaults()
	}
	fs.Func("dir", "task-log directory (default ~/.cache/caic/tasks)", func(dir string) error {
		if dir == "" {
			return errors.New("-dir must not be empty")
		}
		cfg.dir = dir
		return nil
	})
	fs.IntVar(&cfg.tail, "tail", 20, "print the last N root messages, without text deltas")
	if err := fs.Parse(args); err != nil {
		return config{}, err
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return config{}, errors.New("want exactly one task ID or log path")
	}
	if cfg.tail < 0 {
		return config{}, errors.New("-tail must not be negative")
	}
	cfg.log = fs.Arg(0)
	if cfg.dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return config{}, fmt.Errorf("resolve default task-log directory: %w", err)
		}
		cfg.dir = filepath.Join(home, ".cache", "caic", "tasks")
	}
	return cfg, nil
}

// resolveLog returns arg when it names a file, else the single log of the
// task ID arg in dir.
func resolveLog(dir, arg string) (string, error) {
	if info, err := os.Stat(arg); err == nil && !info.IsDir() {
		return arg, nil
	}
	if strings.ContainsAny(arg, `/\*?[`) {
		return "", fmt.Errorf("%s: not a log file", arg)
	}
	var matches []string
	for _, ext := range []string{".jsonl", ".jsonl.zst"} {
		m, err := filepath.Glob(filepath.Join(dir, arg+"-*"+ext))
		if err != nil {
			return "", err
		}
		matches = append(matches, m...)
	}
	switch len(matches) {
	case 0:
		return "", fmt.Errorf("no log for task %s in %s", arg, dir)
	case 1:
		return matches[0], nil
	default:
		return "", fmt.Errorf("task %s has %d logs in %s: %s", arg, len(matches), dir, strings.Join(matches, ", "))
	}
}

func report(out io.Writer, path string, lt *history.LoadedTask, tk *taskrun.Task, tail int) error {
	w := &errWriter{w: out}
	s := tk.Snapshot()
	w.printf("log\t%s\n", path)
	w.printf("harness\t%s\n", lt.Harness)
	w.printf("trailer\t%s\n", orDash(string(lt.State)))
	w.printf("messages\t%d (settlements %d)\n", len(lt.Timeline), len(lt.Settlements))
	w.printf("state\t%s since %s\n", s.State, stamp(s.StateUpdatedAt))
	w.printf("turns\t%d\n", s.NumTurns)
	w.printf("cost\t$%.4f\n", s.CostUSD)
	w.printf("turnError\t%s\n", orDash(s.TurnError))
	w.printf("exitError\t%s\n", orDash(tk.LastExitError()))
	w.printf("background\tcommands=%d watches=%d agents=%d\n", s.Background.Commands, s.Background.Watches, s.Background.Agents)
	// The fold drops quota blocks whose reset already passed.
	if rl := s.RateLimit; rl.Status != "" {
		w.printf("rateLimit\t%s %s/%s resets %s observed %s\n", rl.Status, orDash(string(rl.QuotaProvider)), orDash(rl.QuotaWindow), stamp(rl.ResetsAt), stamp(rl.ObservedAt))
	}
	if tail > 0 {
		w.printf("\n")
		for _, m := range tailMessages(lt.Timeline, tail) {
			w.printf("%s\t%s\n", stamp(m.ProducerTime), describe(m.Message))
		}
	}
	return w.err
}

// tailMessages returns the last n root messages, skipping raw records and
// text deltas.
func tailMessages(timeline []agent.TimedMessage, n int) []agent.TimedMessage {
	var tail []agent.TimedMessage
	for i := len(timeline) - 1; i >= 0 && len(tail) < n; i-- {
		switch timeline[i].Message.(type) {
		case *agent.RawMessage, *agent.TextDeltaMessage:
			continue
		}
		if timeline[i].Message.Provenance().IsChild() {
			continue
		}
		tail = append(tail, timeline[i])
	}
	for i, j := 0, len(tail)-1; i < j; i, j = i+1, j-1 {
		tail[i], tail[j] = tail[j], tail[i]
	}
	return tail
}

func describe(m agent.Message) string {
	name := strings.TrimPrefix(fmt.Sprintf("%T", m), "*agent.")
	switch m := m.(type) {
	case *agent.RateLimitMessage:
		return fmt.Sprintf("%s %s resets %s overage=%t", name, m.Status, stamp(m.ResetsAt), m.IsUsingOverage)
	case *agent.ResultMessage:
		return fmt.Sprintf("%s isError=%t %s", name, m.IsError, oneLine(m.Result))
	case *agent.SystemMessage:
		return fmt.Sprintf("%s %s", name, m.Subtype)
	default:
		return name
	}
}

// oneLine bounds harness text to one short line.
func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 100 {
		return string(r[:100]) + "…"
	}
	return s
}

func stamp(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.UTC().Format(time.RFC3339)
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// errWriter keeps the first write error so report reads linearly.
type errWriter struct {
	w   io.Writer
	err error
}

func (e *errWriter) printf(format string, args ...any) {
	if e.err == nil {
		_, e.err = fmt.Fprintf(e.w, format, args...)
	}
}
