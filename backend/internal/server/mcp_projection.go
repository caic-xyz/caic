// Shared MCP task/repository projections, structured details, caller-local notification times, pagination, and field budgets.

package server

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json/v2"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/caic-xyz/caic/backend/internal/server/mcpschema"

	repodomain "github.com/caic-xyz/caic/backend/internal/repo"
	"github.com/caic-xyz/caic/backend/internal/runtime"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/server/apiconv"
	"github.com/caic-xyz/caic/backend/internal/task/taskmgr"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun"
	"github.com/caic-xyz/md"
	"github.com/caic-xyz/md/git"
	"github.com/gomodedev/gomode/mcp"
	"github.com/maruel/ksid"
)

// visibleTaskEntry resolves a task only when ordinary task access permits it.
func visibleTaskEntry(ctx context.Context, svc *taskService, id ksid.ID) (*taskmgr.Entry, bool) {
	entry, ok := svc.taskMgr.GetEntry(id)
	if !ok {
		return nil, false
	}
	if !taskAccessFromContext(ctx).canAccess(entry.Task()) {
		return nil, false
	}
	return entry, true
}

// inspectableTaskEntry resolves a task when its stable ID can be inspected.
func inspectableTaskEntry(ctx context.Context, svc *taskService, id ksid.ID) (*taskmgr.Entry, bool) {
	entry, ok := svc.taskMgr.GetEntry(id)
	if !ok {
		return nil, false
	}
	if !taskAccessFromContext(ctx).canInspect(entry.Task()) {
		return nil, false
	}
	return entry, true
}

// taskKeys returns visible task IDs in active-first, then ascending-ID order.
// The revision fingerprints membership and active status to invalidate stale task
// cursors; task fields that do not affect ordering do not change it.
func taskKeys(ctx context.Context, svc *taskService) (keys []mcpTaskKey, revision string) {
	access := taskAccessFromContext(ctx)
	keys = make([]mcpTaskKey, 0)
	for _, entry := range svc.taskMgr.Entries() {
		task := entry.Task()
		if !access.canAccess(task) {
			continue
		}
		state, err := apiconv.TaskState(task.GetState())
		if err != nil {
			svc.log.ErrorContext(ctx, "convert task state for MCP listing", "task", task.ID, "err", err)
			continue
		}
		keys = append(keys, mcpTaskKey{ID: task.ID, Active: taskAttentionOf(state).active()})
	}
	slices.SortFunc(keys, func(a, b mcpTaskKey) int {
		if a.Active != b.Active {
			if a.Active {
				return -1
			}
			return 1
		}
		return a.ID.Compare(b.ID)
	})
	hash := sha256.New()
	var idBytes [8]byte
	for _, key := range keys {
		if key.Active {
			_, _ = hash.Write([]byte{1})
		} else {
			_, _ = hash.Write([]byte{0})
		}
		binary.BigEndian.PutUint64(idBytes[:], uint64(key.ID))
		_, _ = hash.Write(idBytes[:])
	}
	return keys, base64.RawURLEncoding.EncodeToString(hash.Sum(nil))
}

// taskSummaries projects a page of visible tasks using one-based numbers offset
// by start. It rejects disappeared tasks or a changed ordering revision so a page
// cannot silently mix incompatible task-number assignments.
func taskSummaries(ctx context.Context, svc *taskService, keys []mcpTaskKey, start int, revision string) ([]mcpschema.TaskSummary, error) {
	summaries := make([]mcpschema.TaskSummary, len(keys))
	for i, key := range keys {
		entry, ok := visibleTaskEntry(ctx, svc, key.ID)
		if !ok {
			return nil, errors.New("task ordering changed while listing")
		}
		task, err := taskDTO(ctx, entry, svc.taskMgr, svc.checkouts, svc.authStore)
		if err != nil {
			return nil, err
		}
		summaries[i] = taskMCPSummary(start+i+1, &task)
	}
	_, currentRevision := taskKeys(ctx, svc)
	if currentRevision != revision {
		return nil, errors.New("task ordering changed while listing")
	}
	return summaries, nil
}

// taskMCPSummary builds the bounded task-list view, preferring reported model
// and effort over requested values and aggregating diff counts without paths.
func taskMCPSummary(number int, task *v2.Task) mcpschema.TaskSummary {
	var additions int
	var deletions int
	for _, file := range task.DiffStat {
		additions += file.LinesAdded
		deletions += file.LinesDeleted
	}
	message := ""
	switch task.State {
	case v2.TaskStatePurged:
		message = task.Result
	case v2.TaskStateStopped:
		message = "container stopped"
	case v2.TaskStateCrashed, v2.TaskStateFailed:
		message = task.Error
	default:
	}
	model, effort := taskMCPModelAndEffort(task)
	return mcpschema.TaskSummary{
		HasPendingInput: task.PendingInput != nil,
		TaskNumber:      number,
		TaskID:          task.ID.String(),
		Title:           truncateUTF8(taskTitle(task), maxMCPTaskTitle),
		State:           mcpschema.TaskState(task.State),
		Harness:         mcpschema.Harness(task.Harness),
		Model:           truncateUTF8(model, maxTaskSummaryModel),
		Effort:          truncateUTF8(effort, maxTaskSummaryEffort),
		RuntimeName:     truncateUTF8(task.Runtime.RuntimeName, maxTaskSummaryRuntime),
		StatusMessage:   truncateUTF8(message, maxTaskSummaryMessage),
		ChangedFiles:    len(task.DiffStat),
		Additions:       additions,
		Deletions:       deletions,
		ForgePR:         task.ForgePR,
		CIStatus:        mcpschema.CIStatus(task.CIStatus),
		DurationSeconds: task.Duration,
		CostUSD:         task.CostUSD,
		CostKnown:       task.CostKnown,
		CostComplete:    task.CostComplete,
	}
}

// mcpTaskRuntime holds task details read from the task runtime, outside the task DTO.
type mcpTaskRuntime struct {
	background       taskrun.BackgroundActivity
	logPath          string // Raw task log path on the server host.
	containerLogPath string // logPath inside the calling task's container; empty when no mount exposes it.
}

// mountedPath returns the container path of hostPath through the most specific
// mount that contains it, or "" when none does. hostHome expands "~" in mount
// host paths.
func mountedPath(mounts []runtime.Mount, hostHome, hostPath string) string {
	best, out := -1, ""
	for _, m := range mounts {
		root := md.ResolveHostPath(m.HostPath, hostHome)
		rel, err := filepath.Rel(root, hostPath)
		if err != nil || !filepath.IsLocal(rel) || len(root) <= best {
			continue
		}
		best = len(root)
		out = md.ResolveContainerPath(m.ContainerPath)
		if rel != "." {
			out = strings.TrimSuffix(out, "/") + "/" + filepath.ToSlash(rel)
		}
	}
	return out
}

// taskMCPDetail projects independently bounded fields without sharing mutable
// task data, with times in loc.
func taskMCPDetail(number int, task *v2.Task, rt *mcpTaskRuntime, loc *time.Location) (mcpschema.TaskDetail, error) {
	model, effort := taskMCPModelAndEffort(task)
	out := mcpschema.TaskDetail{
		TaskNumber: number, TaskID: task.ID.String(), State: mcpschema.TaskState(task.State),
		Harness: mcpschema.Harness(task.Harness), NumTurns: task.NumTurns, DurationSeconds: task.Duration, CostUSD: task.CostUSD,
		CostKnown:    task.CostKnown,
		CostComplete: task.CostComplete,
		ChangedFiles: len(task.DiffStat), ChangedPaths: []string{},
		BackgroundItems: []mcpschema.BackgroundItem{},
		Background: mcpschema.TaskBackground{
			Commands: rt.background.Counts.Commands, Watches: rt.background.Counts.Watches, Agents: rt.background.Counts.Agents,
		},
	}
	for _, field := range []mcpDetailTextField{
		{"title", taskTitle(task), &out.Title, maxMCPTaskTitle},
		{"model", model, &out.Model, maxTaskSummaryModel},
		{"effort", effort, &out.Effort, maxTaskSummaryEffort},
		{"runtimeName", task.Runtime.RuntimeName, &out.RuntimeName, maxTaskSummaryRuntime},
		{"taskResult", task.Result, &out.TaskResult, mcpTextOutputMaxBytes},
		{"error", task.Error, &out.Error, mcpTextOutputMaxBytes},
		{"turnError", task.TurnError, &out.TurnError, mcpTextOutputMaxBytes},
		{"logPath", rt.logPath, &out.LogPath, maxMCPLogPath},
		{"containerLogPath", rt.containerLogPath, &out.ContainerLogPath, maxMCPLogPath},
	} {
		value, cut, err := boundedMCPDetailText(field.src, field.limit)
		if err != nil {
			return mcpschema.TaskDetail{}, err
		}
		*field.dst = value
		if cut {
			out.TruncatedFields = append(out.TruncatedFields, field.name)
		}
	}
	budget := mcpJSONFieldBudget{remaining: mcpTextOutputMaxBytes - 2} // Empty array brackets.
	for _, file := range task.DiffStat {
		if len(out.ChangedPaths) == maxTaskDetailPaths || len(file.Path) > budget.remaining {
			out.ChangedPathsTruncated = true
			break
		}
		// git paths from arbitrary repositories may hold invalid UTF-8.
		path := strings.ToValidUTF8(file.Path, "\ufffd")
		ok, err := budget.take(path, len(out.ChangedPaths), len(path))
		if err != nil {
			return mcpschema.TaskDetail{}, err
		}
		if !ok {
			out.ChangedPathsTruncated = true
			break
		}
		out.ChangedPaths = append(out.ChangedPaths, path)
	}
	for i := range rt.background.Items {
		item := &rt.background.Items[i]
		if len(out.BackgroundItems) == maxMCPBackgroundItems {
			out.BackgroundItemsTruncated = true
			break
		}
		label, cut, err := boundedMCPDetailText(item.Label, maxMCPBackgroundLabel)
		if err != nil {
			return mcpschema.TaskDetail{}, err
		}
		out.BackgroundItemsTruncated = out.BackgroundItemsTruncated || cut
		kind, err := mcpBackgroundKind(item.Kind)
		if err != nil {
			return mcpschema.TaskDetail{}, err
		}
		out.BackgroundItems = append(out.BackgroundItems, mcpschema.BackgroundItem{Kind: kind, Label: label, StartedAt: item.StartedAt})
	}
	if p := task.PendingInput; p != nil {
		pending := &mcpschema.PendingInput{
			ID: p.ID.String(), State: mcpschema.PendingInputQueued,
			OriginalTextBytes: len(p.Prompt.Text), ImageCount: len(p.Prompt.Images),
		}
		if p.Delivered {
			pending.State = mcpschema.PendingInputDelivered
		} else if p.Delivering {
			pending.State = mcpschema.PendingInputDelivering
		}
		var err error
		pending.Text, pending.TextTruncated, err = boundedMCPDetailText(p.Prompt.Text, mcpTextOutputMaxBytes)
		if err != nil {
			return mcpschema.TaskDetail{}, err
		}
		pending.Error, pending.ErrorTruncated, err = boundedMCPDetailText(p.Error, 4<<10)
		if err != nil {
			return mcpschema.TaskDetail{}, err
		}
		out.PendingInput = pending
	}
	out.Summary = fmt.Sprintf("Task %s: %s\nState: %s", out.TaskID, out.Title, out.State)
	if number > 0 {
		out.Summary = fmt.Sprintf("Task #%d: %s\nState: %s", number, out.Title, out.State)
	}
	if rl := task.RateLimit; rl.Blocked {
		out.RateLimit = &mcpschema.RateLimit{Provider: string(rl.QuotaGroup), Window: rl.Window, ResetsAt: mcpTimeInLocation(rl.ResetsAt.AsTime(), loc)}
		out.Summary += "\nQuota resets at " + out.RateLimit.ResetsAt.Format(time.RFC3339)
	}
	if out.TurnError != "" {
		out.Summary += "\nLast turn failed; see turnError"
	}
	// Only work that wakes the agent keeps the task running after its turn.
	if bg := rt.background; task.State == v2.TaskStateRunning && bg.TurnEnded && bg.WakingCommands+bg.Counts.Agents > 0 {
		var running []string
		if bg.WakingCommands > 0 {
			running = append(running, countNoun(bg.WakingCommands, "command"))
		}
		if bg.Counts.Agents > 0 {
			running = append(running, countNoun(bg.Counts.Agents, "agent"))
		}
		out.Summary += "\nTurn ended; still running in background: " + strings.Join(running, " and ")
	}
	if out.PendingInput != nil {
		out.Summary += "\nPending input: " + string(out.PendingInput.State)
	}
	slices.Sort(out.TruncatedFields)
	return out, nil
}

// mcpBackgroundKind converts a background item kind to its MCP DTO value.
func mcpBackgroundKind(k taskrun.BackgroundKind) (mcpschema.BackgroundKind, error) {
	switch k {
	case taskrun.BackgroundKindAgent:
		return mcpschema.BackgroundKindAgent, nil
	case taskrun.BackgroundKindCommand:
		return mcpschema.BackgroundKindCommand, nil
	case taskrun.BackgroundKindWatch:
		return mcpschema.BackgroundKindWatch, nil
	default:
		return "", fmt.Errorf("unknown background kind %q", k)
	}
}

// countNoun formats a count with its noun, adding "s" for a plural.
func countNoun(n int, noun string) string {
	if n != 1 {
		noun += "s"
	}
	return fmt.Sprintf("%d %s", n, noun)
}

type mcpDetailTextField struct {
	name  string
	src   string
	dst   *string
	limit int
}

func taskMCPModelAndEffort(task *v2.Task) (model, effort string) {
	model, effort = task.ReportedModel, task.ReportedEffort
	if model == "" {
		model = task.RequestedModel
	}
	if effort == "" {
		effort = task.RequestedEffort
	}
	return model, effort
}

// boundedMCPDetailText limits the JSON-encoded string, including escaping and quotes.
func boundedMCPDetailText(text string, limit int) (value string, truncated bool, err error) {
	// Task errors and results can quote git output from arbitrary repositories,
	// which may hold invalid UTF-8.
	valid := strings.ToValidUTF8(truncateUTF8(text, limit-2), "\ufffd")
	candidate := truncateUTF8(valid, limit-2)
	encoded, err := json.Marshal(candidate)
	if err != nil {
		return "", false, err
	}
	if len(encoded) <= limit {
		return candidate, candidate != text, nil
	}
	lo, hi := 0, len(candidate)
	for lo < hi {
		mid := lo + (hi-lo+1)/2
		end := mid
		for end > 0 && end < len(candidate) && !utf8.RuneStart(candidate[end]) {
			end--
		}
		encoded, err = json.Marshal(candidate[:end] + "…")
		if err != nil {
			return "", false, err
		}
		if len(encoded) <= limit {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	for lo > 0 && lo < len(candidate) && !utf8.RuneStart(candidate[lo]) {
		lo--
	}
	return candidate[:lo] + "…", true, nil
}

// mcpJSONFieldBudget counts additions to JSON arrays, including separator bytes.
type mcpJSONFieldBudget struct {
	remaining int
}

func (b *mcpJSONFieldBudget) take(value any, count, textBytes int) (bool, error) {
	// JSON cannot encode strings in fewer bytes than their raw contents.
	if textBytes > b.remaining {
		return false, nil
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return false, err
	}
	size := len(encoded)
	if count > 0 {
		size++
	}
	if size > b.remaining {
		return false, nil
	}
	b.remaining -= size
	return true, nil
}

// taskMCPDiffstat limits serialized diff detail independently from other task fields.
// Complete totals are computed before any rows are omitted.
func taskMCPDiffstat(idx *v2.TaskDiffIndexResp) (*mcpschema.TaskDiffstat, error) {
	out := &mcpschema.TaskDiffstat{Repositories: []mcpschema.DiffRepository{}}
	for i := range idx.Repositories {
		repo := &idx.Repositories[i]
		for _, commit := range repo.Commits {
			for _, file := range commit.Stat {
				out.Totals.FileChanges++
				out.Totals.Additions += file.LinesAdded
				out.Totals.Deletions += file.LinesDeleted
				if file.OldSize >= 0 || file.NewSize >= 0 {
					out.Totals.BinaryFiles++
				}
			}
		}
		for _, file := range repo.Uncommitted {
			out.Totals.FileChanges++
			out.Totals.Additions += file.LinesAdded
			out.Totals.Deletions += file.LinesDeleted
			if file.OldSize >= 0 || file.NewSize >= 0 {
				out.Totals.BinaryFiles++
			}
		}
	}
	base, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	budget := mcpJSONFieldBudget{remaining: mcpTextOutputMaxBytes - len(base)}
repositories:
	for i := range idx.Repositories {
		repo := &idx.Repositories[i]
		r := mcpschema.DiffRepository{
			Repository: repo.Repository, Submodule: repo.Submodule, Name: repo.Name, Branch: repo.Branch,
			Upstream: repo.Upstream, Ahead: repo.Ahead, Behind: repo.Behind,
			Commits: []mcpschema.DiffCommit{}, Uncommitted: []mcpschema.DiffFileStatus{},
		}
		ok, err := budget.take(r, len(out.Repositories), len(r.Submodule)+len(r.Name)+len(r.Branch)+len(r.Upstream))
		if err != nil {
			return nil, err
		}
		if !ok {
			out.Truncated = true
			break
		}
		out.Repositories = append(out.Repositories, r)
		dst := &out.Repositories[len(out.Repositories)-1]
		for _, commit := range repo.Commits {
			c := mcpschema.DiffCommit{
				SHA: commit.SHA, Subject: commit.Subject, Decorations: commit.Decorations,
				AuthoredDate: commit.AuthoredDate, Behind: commit.Behind, Stat: []mcpschema.DiffFileStat{},
			}
			ok, err := budget.take(c, len(dst.Commits), len(c.SHA)+len(c.Subject)+len(c.Decorations)+len(c.AuthoredDate))
			if err != nil {
				return nil, err
			}
			if !ok {
				out.Truncated = true
				break repositories
			}
			dst.Commits = append(dst.Commits, c)
			for _, apiFile := range commit.Stat {
				file := mcpschema.DiffFileStat{Path: apiFile.Path, LinesAdded: apiFile.LinesAdded, LinesDeleted: apiFile.LinesDeleted, OldSize: apiFile.OldSize, NewSize: apiFile.NewSize}
				stat := &dst.Commits[len(dst.Commits)-1].Stat
				ok, err := budget.take(file, len(*stat), len(file.Path))
				if err != nil {
					return nil, err
				}
				if !ok {
					out.Truncated = true
					break repositories
				}
				*stat = append(*stat, file)
			}
		}
		for _, apiFile := range repo.Uncommitted {
			file := mcpschema.DiffFileStatus{
				Path: apiFile.Path, OriginalPath: apiFile.OriginalPath, IndexStatus: apiFile.IndexStatus, WorktreeStatus: apiFile.WorktreeStatus,
				LinesAdded: apiFile.LinesAdded, LinesDeleted: apiFile.LinesDeleted, OldSize: apiFile.OldSize, NewSize: apiFile.NewSize,
			}
			ok, err := budget.take(file, len(dst.Uncommitted), len(file.Path)+len(file.OriginalPath)+len(file.IndexStatus)+len(file.WorktreeStatus))
			if err != nil {
				return nil, err
			}
			if !ok {
				out.Truncated = true
				break repositories
			}
			dst.Uncommitted = append(dst.Uncommitted, file)
		}
	}
	return out, nil
}

// taskTitle returns the display title, falling back to the stable task ID.
func taskTitle(t *v2.Task) string {
	if t.Title != "" {
		return t.Title
	}
	return t.ID.String()
}

// taskNumberForID returns the one-based position of id in the supplied snapshot,
// or zero when the task is absent.
func taskNumberForID(taskList []v2.Task, id string) int {
	for i := range taskList {
		if taskList[i].ID.String() == id {
			return i + 1
		}
	}
	return 0
}

var (
	// errMCPRepositoryListChanged reports a checkout removed during page projection.
	errMCPRepositoryListChanged = errors.New("repository list changed while paging")
	// errMCPRepositoryPathTooLong rejects paths that cannot fit the MCP path budget.
	errMCPRepositoryPathTooLong = errors.New("repository path exceeds the 512-byte MCP limit; shorten the configured path")
	// errMCPRepositoryPathInvalidUTF8 rejects paths that JSON cannot preserve exactly.
	errMCPRepositoryPathInvalidUTF8 = errors.New("repository path is not valid UTF-8; rename the configured path")
)

// repositoryPaths returns configured checkout paths in ascending lexical order.
func repositoryPaths(config *serverHandlers) []string {
	var paths []string
	for checkout := range config.checkouts.Checkouts() {
		paths = append(paths, checkout.RelPath)
	}
	slices.Sort(paths)
	return paths
}

// repositorySummaries projects paths in their supplied order, reporting whether
// any display fields were shortened. Missing checkouts invalidate the page.
func repositorySummaries(config *serverHandlers, paths []string) (summaries []mcpschema.RepoSummary, fieldsTruncated bool, err error) {
	summaries = make([]mcpschema.RepoSummary, len(paths))
	for i, path := range paths {
		checkout, ok := config.checkouts.Checkout(path)
		if !ok {
			return nil, false, errMCPRepositoryListChanged
		}
		summary, truncated, summaryErr := repositorySummary(config, checkout)
		if summaryErr != nil {
			return nil, false, summaryErr
		}
		summaries[i] = summary
		fieldsTruncated = fieldsTruncated || truncated
	}
	return summaries, fieldsTruncated, nil
}

// repositorySummary validates the identifying path and bounds display fields.
// Its boolean reports repaired UTF-8 or truncated branch/remote text.
func repositorySummary(config *serverHandlers, checkout *repodomain.Checkout) (mcpschema.RepoSummary, bool, error) {
	if err := validateMCPRepositoryPath(checkout.RelPath); err != nil {
		return mcpschema.RepoSummary{}, false, err
	}
	var remote string
	var forgeKind v2.Forge
	if checkout.Repository != nil {
		remote = checkout.Repository.Remote
		var err error
		forgeKind, err = apiconv.RepoForge(checkout.Repository.ForgeKind)
		if err != nil {
			config.log.Error("convert repository forge for MCP", "repo", checkout.RelPath, "err", err)
		}
	}
	var ciStatus v2.CIStatus
	if config.repoStatus != nil {
		if status, ok := config.repoStatus.StatusFor(checkout.RelPath); ok {
			var err error
			ciStatus, err = apiconv.CIStatus(status)
			if err != nil {
				config.log.Error("convert repository CI status for MCP", "repo", checkout.RelPath, "err", err)
			}
		}
	}
	baseBranch, baseBranchTruncated := truncateMCPRepoField(checkout.BaseBranch)
	baseBranchRemote, baseBranchRemoteTruncated := truncateMCPRepoField(checkout.BaseBranchRemote)
	remoteURL, remoteURLTruncated := truncateMCPRepoField(git.RemoteToHTTPS(remote))
	return mcpschema.RepoSummary{
		Path:       checkout.RelPath,
		BaseBranch: mcpschema.BranchInfo{Name: baseBranch, Remote: baseBranchRemote},
		Forge:      mcpschema.Forge(forgeKind),
		RemoteURL:  remoteURL,
		CI:         mcpschema.CIStatus(ciStatus),
	}, baseBranchTruncated || baseBranchRemoteTruncated || remoteURLTruncated, nil
}

// validateMCPRepositoryPath requires an identifying path that fits the byte
// budget and survives JSON encoding unchanged; paths are never truncated.
func validateMCPRepositoryPath(path string) error {
	if len(path) > maxMCPRepoField {
		return errMCPRepositoryPathTooLong
	}
	if !utf8.ValidString(path) {
		return errMCPRepositoryPathInvalidUTF8
	}
	return nil
}

// mcpKeyCursor encodes a fixed-size SHA-256 anchor for a repository path or
// resource URI, keeping cursor size independent of key length.
func mcpKeyCursor(key string) string {
	digest := sha256.Sum256([]byte(key))
	return base64.RawURLEncoding.EncodeToString(digest[:])
}

// decodeMCPKeyCursor accepts only a strict, unpadded base64url SHA-256 digest.
func decodeMCPKeyCursor(cursor string) ([sha256.Size]byte, bool) {
	var digest [sha256.Size]byte
	if len(cursor) != base64.RawURLEncoding.EncodedLen(sha256.Size) {
		return digest, false
	}
	n, err := base64.RawURLEncoding.Strict().Decode(digest[:], []byte(cursor))
	return digest, err == nil && n == sha256.Size
}

// paginateMCPRepositories resumes after the hashed anchor in sorted paths.
// Insertions before the anchor are tolerated; malformed or missing anchors fail.
// pageSize must be positive, and an absent next cursor marks the final page.
func paginateMCPRepositories(paths []string, cursor string, pageSize int) (page []string, next string, err error) {
	start := 0
	if cursor != "" {
		anchor, ok := decodeMCPKeyCursor(cursor)
		if !ok {
			return nil, "", errors.New("invalid cursor")
		}
		found := false
		for i := range paths {
			if sha256.Sum256([]byte(paths[i])) != anchor {
				continue
			}
			start = i + 1
			found = true
			break
		}
		if !found {
			return nil, "", errors.New("invalid cursor")
		}
	}
	if start >= len(paths) {
		return []string{}, "", nil
	}
	end := min(start+pageSize, len(paths))
	if end < len(paths) {
		next = mcpKeyCursor(paths[end-1])
	}
	return paths[start:end], next, nil
}

// mcpResourceKind selects the descriptor projection used for a resource key.
type mcpResourceKind uint8

const (
	mcpResourceStatic mcpResourceKind = iota
	mcpResourceRepo
	mcpResourceTask
)

// mcpResourceKey identifies a resource without retaining its full descriptor.
type mcpResourceKey struct {
	URI    string
	Value  string
	TaskID ksid.ID
	Kind   mcpResourceKind
}

// paginateMCPResourceKeys pages URI-sorted keys after a hashed URI anchor.
// Earlier insertions are tolerated; a removed anchor requires restarting the
// listing without a cursor. An absent next cursor marks the final page.
func paginateMCPResourceKeys(keys []mcpResourceKey, cursor string) (page []mcpResourceKey, next string, err error) {
	start := 0
	if cursor != "" {
		anchor, ok := decodeMCPKeyCursor(cursor)
		if !ok {
			return nil, "", errors.New("invalid cursor")
		}
		found := false
		for i := range keys {
			if sha256.Sum256([]byte(keys[i].URI)) != anchor {
				continue
			}
			start = i + 1
			found = true
			break
		}
		if !found {
			return nil, "", errors.New("resource list changed while paging; restart without a cursor")
		}
	}
	if start >= len(keys) {
		return []mcpResourceKey{}, "", nil
	}
	end := min(start+mcpResourcePageSize, len(keys))
	if end < len(keys) {
		next = mcpKeyCursor(keys[end-1].URI)
	}
	return keys[start:end], next, nil
}

// mcpTaskKey contains the task identity and active status used for list ordering.
type mcpTaskKey struct {
	ID     ksid.ID
	Active bool
}

// paginateMCPTaskKeys validates a revision-bound cursor and returns the next
// page with its zero-based offset for task numbering. pageSize must be positive;
// changed ordering, invalid anchors, or oversized cursors fail.
func paginateMCPTaskKeys(keys []mcpTaskKey, revision, cursor string, pageSize int) (page []mcpTaskKey, next string, start int, err error) {
	if cursor != "" {
		if len(cursor) > mcpTaskCursorMaxBytes {
			return nil, "", 0, errors.New("invalid cursor")
		}
		data, decodeErr := base64.RawURLEncoding.DecodeString(cursor)
		if decodeErr != nil {
			return nil, "", 0, errors.New("invalid cursor")
		}
		var anchor mcpschema.TaskCursor
		if json.Unmarshal(data, &anchor) != nil || anchor.Revision != revision {
			return nil, "", 0, errors.New("invalid cursor")
		}
		anchorID, parseErr := ksid.Parse(anchor.TaskID)
		if parseErr != nil {
			return nil, "", 0, errors.New("invalid cursor")
		}
		found := false
		for i := range keys {
			if keys[i].ID != anchorID {
				continue
			}
			start = i + 1
			found = true
			break
		}
		if !found {
			return nil, "", 0, errors.New("invalid cursor")
		}
	}
	if start >= len(keys) {
		return []mcpTaskKey{}, "", start, nil
	}
	end := min(start+pageSize, len(keys))
	if end < len(keys) {
		next, err = encodeMCPTaskCursor(revision, keys[end-1].ID)
		if err != nil {
			return nil, "", 0, err
		}
	}
	return keys[start:end], next, start, nil
}

// encodeMCPTaskCursor encodes the ordering revision and last emitted task ID
// as unpadded base64url JSON.
func encodeMCPTaskCursor(revision string, id ksid.ID) (string, error) {
	data, err := json.Marshal(mcpschema.TaskCursor{Revision: revision, TaskID: id.String()})
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

// mcpModelResourceMaxBytes bounds a resource marked as model context. Go Mode
// drops a model resource text longer than its MODEL_RESOURCE_BUDGET of 6000
// UTF-16 code units whole, so an oversized catalog would leave the voice model
// without any task. UTF-8 never takes fewer bytes than UTF-16 code units, so
// this byte bound keeps the text within that budget.
const mcpModelResourceMaxBytes = 6000

const (
	// mcpListJSONMaxBytes bounds each compact structured list result. When a
	// count-based page would exceed it, the result ends at the last item that
	// fits and its cursor resumes at the following item.
	mcpListJSONMaxBytes     = 256 << 10
	mcpRepoPageSizeDefault  = 200
	mcpRepoPageSizeMax      = 200
	mcpResourceJSONMaxBytes = 256 << 10
	mcpResourcePageSize     = 100
	mcpServiceItemMaxCount  = 50
	mcpTextOutputMaxBytes   = 32 << 10
	mcpTaskPageSizeDefault  = 20
	mcpTaskPageSizeMax      = 50
	mcpTaskCursorMaxBytes   = 1024
	maxMCPSafetyIssues      = 50
	maxMCPBackgroundItems   = 20
	maxMCPBackgroundLabel   = 512
	maxMCPLogPath           = 4 << 10
	maxMCPRepoField         = 512
	maxTaskDetailPaths      = 50
	maxTaskSummaryEffort    = 64
	maxTaskSummaryMessage   = 512
	maxTaskSummaryModel     = 256
	maxTaskSummaryRuntime   = 128
	maxMCPTaskTitle         = 512
)

const mcpTruncatedMetaKey = "xyz.caic/truncated"

// truncateMCPRepoField repairs invalid UTF-8 and bounds a repository display
// field; the boolean reports any repair or truncation.
func truncateMCPRepoField(value string) (string, bool) {
	original := value
	// Branch names and remotes from arbitrary repositories may hold invalid UTF-8.
	value = strings.ToValidUTF8(value, "�")
	truncated := truncateUTF8(value, maxMCPRepoField)
	return truncated, truncated != original
}

// fitMCPJSONPage fits a leading item slice and its continuation cursor into the
// JSON byte budget. hasMore indicates later items beyond the supplied slice;
// cursorForCount must anchor the last retained item. outputForPage must satisfy
// fitMCPJSONPrefix's monotonic size contract. An unfit first item is an error.
func fitMCPJSONPage[T any](
	items []T,
	hasMore bool,
	maxBytes int,
	cursorForCount func(int) (string, error),
	outputForPage func([]T, string) any,
) (page []T, next string, err error) {
	if len(items) == 0 {
		return items, "", nil
	}
	pageFits := func(count int, includeCursor bool) (string, bool, error) {
		var cursor string
		var err error
		if includeCursor {
			cursor, err = cursorForCount(count)
			if err != nil {
				return "", false, err
			}
		}
		data, err := json.Marshal(outputForPage(items[:count], cursor))
		return cursor, len(data) <= maxBytes, err
	}

	if cursor, fits, err := pageFits(len(items), hasMore); err != nil || fits {
		return items, cursor, err
	}
	page, err = fitMCPJSONPrefix(items[:len(items)-1], maxBytes, func(page []T) (any, error) {
		if len(page) == 0 {
			return outputForPage(page, ""), nil
		}
		cursor, cursorErr := cursorForCount(len(page))
		return outputForPage(page, cursor), cursorErr
	})
	if err != nil {
		return nil, "", err
	}
	if len(page) == 0 {
		return nil, "", errors.New("first page item exceeds JSON response limit")
	}
	next, err = cursorForCount(len(page))
	return page, next, err
}

// fitMCPJSONPrefix returns the largest leading slice whose wrapped JSON fits.
// outputForPrefix must produce monotonically nondecreasing encoded sizes as the
// prefix grows so the binary search cannot skip a later, smaller representation.
func fitMCPJSONPrefix[T any](items []T, maxBytes int, outputForPrefix func([]T) (any, error)) ([]T, error) {
	best := -1
	low, high := 0, len(items)
	for low <= high {
		middle := low + (high-low)/2
		output, err := outputForPrefix(items[:middle])
		if err != nil {
			return nil, err
		}
		data, err := json.Marshal(output)
		if err != nil {
			return nil, err
		}
		if len(data) <= maxBytes {
			best = middle
			low = middle + 1
		} else {
			high = middle - 1
		}
	}
	if best < 0 {
		return nil, errors.New("empty MCP JSON response exceeds limit")
	}
	return items[:best], nil
}

// boundedTextToolResult caps tool text and marks shortened output in metadata.
func boundedTextToolResult(text string) mcp.ToolResult[mcp.TextOutput] {
	text, truncated := truncateMCPText(text)
	if !truncated {
		return mcp.TextToolResult(text)
	}
	result := mcp.TextToolResult(text)
	result.Meta = mcp.MetaObject{mcpTruncatedMetaKey: true}
	return result
}

// truncateMCPText caps tool text including a truncation notice, cutting only at
// a UTF-8 rune boundary when the byte budget is exceeded.
func truncateMCPText(text string) (string, bool) {
	if len(text) <= mcpTextOutputMaxBytes {
		return text, false
	}
	const suffix = "\n\n[Output truncated. Use a more specific tool or resource to inspect the omitted data.]"
	end := mcpTextOutputMaxBytes - len(suffix)
	for end > 0 && !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end] + suffix, true
}

// mcpResourceJSON is a resource payload encoded by encodeMCPResource.
type mcpResourceJSON struct {
	data []byte
	err  error
}

// encodeMCPResource encodes value, an MCP resource payload.
func encodeMCPResource[T mcpschema.ResourcePayload](value T, opts ...json.Options) mcpResourceJSON {
	data, err := json.Marshal(value, opts...)
	return mcpResourceJSON{data: data, err: err}
}

// boundedResourceJSON wraps JSON as a private, cacheable resource read.
// Values exceeding the byte budget are rejected rather than partially encoded.
func boundedResourceJSON(uri string, payload mcpResourceJSON) (mcp.ResourcesReadResult, error) {
	data, err := payload.data, payload.err
	if err != nil {
		return mcp.ResourcesReadResult{}, err
	}
	// TODO(observability): Record MCP resource response bytes and oversize
	// rejections by stable resource family here. Do not label metrics with full
	// resource URIs because task IDs and repository names are unbounded.
	if len(data) > mcpResourceJSONMaxBytes {
		return mcp.ResourcesReadResult{}, errors.New("resource exceeds the 256 KiB response limit; read a more specific resource URI")
	}
	return mcp.ResourcesReadResult{
		ResultType: mcp.ResultTypeComplete,
		Contents:   []mcp.ResourceContent{{URI: uri, MimeType: "application/json", Text: string(data)}},
		TTLMS:      mcp.DefaultTTLMS,
		CacheScope: mcp.CacheScopePrivate,
	}, nil
}

// truncateMCPTaskTitle bounds a title and reports whether it was shortened.
func truncateMCPTaskTitle(title string) (string, bool) {
	truncated := truncateUTF8(title, maxMCPTaskTitle)
	return truncated, truncated != title
}

// truncateUTF8 bounds valid UTF-8 text by bytes, appending an ellipsis when
// shortened without splitting a rune. maxBytes must fit the ellipsis itself.
func truncateUTF8(text string, maxBytes int) string {
	if len(text) <= maxBytes {
		return text
	}
	const suffix = "…"
	end := maxBytes - len(suffix)
	for end > 0 && !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end] + suffix
}

// mcpRequestLocation resolves the caller's named timezone, using UTC for an
// empty, invalid, or process-local timezone name.
func mcpRequestLocation(meta *mcp.RequestMeta) *time.Location {
	if zone := meta.UserLocation.Timezone; zone != "" && zone != "Local" {
		if loc, err := time.LoadLocation(zone); err == nil {
			return loc
		}
	}
	return time.UTC
}

// mcpNotificationsInLocation clones notification events before converting
// their timestamps, preserving the shared feed's timestamps.
func mcpNotificationsInLocation(events []mcpschema.ServiceNotification, loc *time.Location) mcpschema.ServiceNotifications {
	events = slices.Clone(events)
	for i := range events {
		events[i].ExpiresAt = mcpTimeInLocation(events[i].ExpiresAt, loc)
	}
	return events
}

// mcpTimeInLocation converts nonzero timestamps while preserving zero values.
func mcpTimeInLocation(t time.Time, loc *time.Location) time.Time {
	if t.IsZero() {
		return time.Time{}
	}
	return t.In(loc)
}

// systemStatsMCP converts the API snapshot to the tool result, whose times
// are RFC 3339 in the caller's location for the model.
func systemStatsMCP(in v2.SystemStatsResp, loc *time.Location) mcpschema.SystemStats {
	out := mcpschema.SystemStats{Samples: make([]mcpschema.SystemSample, len(in.Samples)), Error: in.Error}
	for i := range in.Samples {
		s := &in.Samples[i]
		cpus := make([]mcpschema.CPUUsage, len(s.CPUs))
		for j, c := range s.CPUs {
			cpus[j] = mcpschema.CPUUsage{ID: c.ID, UsagePerc: c.UsagePerc}
		}
		out.Samples[i] = mcpschema.SystemSample{
			Time: mcpTimeInLocation(s.Time.AsTime(), loc), CPUs: cpus, MemUsed: s.MemUsed, MemTotal: s.MemTotal, MemPerc: s.MemPerc,
			NetRx: s.NetRx, NetTx: s.NetTx, DiskUsed: s.DiskUsed, DiskTotal: s.DiskTotal,
		}
	}
	return out
}
