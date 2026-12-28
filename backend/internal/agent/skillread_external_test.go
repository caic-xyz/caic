// Tests and benchmarks skill inference, confirmation, and native tool presentation correlation.

package agent_test

import (
	"slices"
	"testing"

	taskslogv4 "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"

	"github.com/caic-xyz/caic/backend/internal/agent"
)

func TestSkillFromPath(t *testing.T) {
	t.Parallel()

	// Every path below is taken from the retained task-log cache, except the
	// OpenCode config roots, which come from the upstream skill discovery.
	t.Run("installed", func(t *testing.T) {
		t.Parallel()
		data := []struct {
			name string
			in   string
			want string
		}{
			{name: "spaced absolute path", in: "/home/user/My Skills/.agents/skills/code-quality/SKILL.md", want: "code-quality"},
			{name: "agents root", in: "/home/user/.agents/skills/code-quality/SKILL.md", want: "code-quality"},
			{name: "tilde", in: "~/.agents/skills/go-code-quality/SKILL.md", want: "go-code-quality"},
			{name: "claude root", in: "/home/user/.claude/skills/review/SKILL.md", want: "review"},
			{name: "agy root", in: "/home/user/.gemini/antigravity-cli/skills/code-quality/SKILL.md", want: "code-quality"},
			{name: "codex plugin cache", in: "/home/user/.codex/plugins/cache/openai-curated-remote/data-analytics/0.2.35-13ceeea1f599/skills/index/SKILL.md", want: "index"},
			{name: "pi extension", in: "/home/user/.pi/agent/npm/node_modules/pi-subagents/skills/pi-subagents/SKILL.md", want: "pi-subagents"},
			{name: "opencode home config", in: "/home/user/.config/opencode/skills/customize-opencode/SKILL.md", want: "customize-opencode"},
			{name: "opencode singular skill dir", in: "/home/user/.config/opencode/skill/customize-opencode/SKILL.md", want: "customize-opencode"},
			{name: "opencode home dir", in: "/home/user/.opencode/skill/deploy/SKILL.md", want: "deploy"},
			{name: "opencode project dir", in: "/home/user/src/caic/.opencode/skills/deploy/SKILL.md", want: "deploy"},
			{name: "project claude dir", in: "/home/user/src/caic/.claude/skills/widget/SKILL.md", want: "widget"},
			// OpenCode globs {skill,skills}/**/SKILL.md, so a skill nests.
			{name: "nested skill", in: "/home/user/.agents/skills/synced/86ba362e-f617_bef8887a/SKILL.md", want: "86ba362e-f617_bef8887a"},
		}
		for _, line := range data {
			t.Run(line.name, func(t *testing.T) {
				t.Parallel()
				want := agent.SkillFile{Name: line.want, Path: line.in}
				if got := agent.SkillFromPath(line.in); got != want {
					t.Errorf("SkillFromPath(%q) = %+v, want %+v", line.in, got, want)
				}
			})
		}
	})

	t.Run("not installed", func(t *testing.T) {
		t.Parallel()
		data := []struct {
			name string
			in   string
		}{
			{name: "empty", in: ""},
			{name: "caic ships its own skill as source", in: "backend/internal/server/skills/tasks/SKILL.md"},
			{name: "widget plugin skill is repository source", in: "backend/internal/agent/claudecode/widget-plugin/skills/widget/SKILL.md"},
			{name: "relative path in the skills checkout", in: "skills/code-quality/SKILL.md"},
			{name: "a URL names no local skill", in: "https://github.com/trailofbits/skills/blob/main/plugins/ask/SKILL.md"},
			{name: "a sibling file is not the skill body", in: "/home/user/.agents/skills/go-code-quality/scripts/commentcheck.py"},
			{name: "a longer name is a different file", in: "/home/user/.agents/skills/review/SKILL.md.bak"},
			{name: "an unrelated dot directory", in: "/home/user/.cache/skills/review/SKILL.md"},
			{name: "glob is not a concrete skill", in: "~/.agents/skills/*/SKILL.md"},
		}
		for _, line := range data {
			t.Run(line.name, func(t *testing.T) {
				t.Parallel()
				if got := agent.SkillFromPath(line.in); got != (agent.SkillFile{}) {
					t.Errorf("SkillFromPath(%q) = %+v, want zero", line.in, got)
				}
			})
		}
	})
}

func TestSkillsFromCommand(t *testing.T) {
	t.Parallel()
	codeQuality := agent.SkillFile{Name: "code-quality", Path: "~/.agents/skills/code-quality/SKILL.md"}
	review := agent.SkillFile{Name: "review", Path: "~/.agents/skills/review/SKILL.md"}

	data := []struct {
		name string
		in   string
		want []agent.SkillFile
	}{
		{
			name: "codex bundles reads in one command",
			in:   `/bin/bash -lc "sed -n '1,240p' /home/user/.agents/skills/code-quality/SKILL.md && sed -n '1,220p' /home/user/.agents/skills/go-code-quality/SKILL.md"`,
			want: []agent.SkillFile{
				{Name: "code-quality", Path: "/home/user/.agents/skills/code-quality/SKILL.md"},
				{Name: "go-code-quality", Path: "/home/user/.agents/skills/go-code-quality/SKILL.md"},
			},
		},
		{
			name: "recorded codex brace expansion",
			in:   `/bin/bash -lc 'cat /home/user/.agents/skills/{code-quality,ux-ui-design,review,owner-requests}/SKILL.md'`,
			want: []agent.SkillFile{
				{Name: "code-quality", Path: "/home/user/.agents/skills/code-quality/SKILL.md"},
				{Name: "ux-ui-design", Path: "/home/user/.agents/skills/ux-ui-design/SKILL.md"},
				{Name: "review", Path: "/home/user/.agents/skills/review/SKILL.md"},
				{Name: "owner-requests", Path: "/home/user/.agents/skills/owner-requests/SKILL.md"},
			},
		},
		{name: "nested home-relative brace expansion", in: `cat ~/.agents/skills/{{code-,}quality,review}/SKILL.md`, want: []agent.SkillFile{codeQuality, {Name: "quality", Path: "~/.agents/skills/quality/SKILL.md"}, review}},
		{name: "quoted braces stay literal", in: `cat ~/.agents/skills/'{code-quality,review}'/SKILL.md`, want: nil},
		{name: "escaped braces stay literal", in: `cat ~/.agents/skills/\{code-quality,review\}/SKILL.md`, want: nil},
		{name: "brace expansion supplies sed options and operands", in: `sed {-n,-e,p,~/.agents/skills/review/SKILL.md}`, want: []agent.SkillFile{review}},
		{name: "empty unquoted expansions leave sed script slot open", in: `sed {,} ~/.agents/skills/review/SKILL.md`, want: nil},
		{name: "empty quoted expansion fills sed script slot", in: `sed {"",} ~/.agents/skills/review/SKILL.md`, want: []agent.SkillFile{review}},
		{name: "brace expansion at the command limit", in: `cat ~/.agents/skills/{1..128}/notes ~/.agents/skills/{129..256}/notes ~/.agents/skills/review/SKILL.md`, want: []agent.SkillFile{review}},
		{name: "overlong expansion leaves later reads intact", in: `cat ~/.agents/skills/{1..128}/SKILL.md ~/.agents/skills/{129..257}/SKILL.md; cat ~/.agents/skills/review/SKILL.md`, want: []agent.SkillFile{review}},
		{name: "escaped spaced absolute path", in: `cat /home/user/My\ Skills/.agents/skills/review/SKILL.md`, want: []agent.SkillFile{{Name: "review", Path: "/home/user/My Skills/.agents/skills/review/SKILL.md"}}},
		{name: "quoted spaced absolute path", in: `cat "/home/user/My Skills/.agents/skills/review/SKILL.md"`, want: []agent.SkillFile{{Name: "review", Path: "/home/user/My Skills/.agents/skills/review/SKILL.md"}}},
		{
			name: "repeated reads count raw",
			in:   "cat ~/.agents/skills/code-quality/SKILL.md && cat ~/.agents/skills/code-quality/SKILL.md",
			want: []agent.SkillFile{codeQuality, codeQuality},
		},
		{
			name: "a read beside an unrelated search",
			in:   `sed -n '1,240p' /home/user/.agents/skills/code-quality/SKILL.md && rg -n -i "voice gateway" .`,
			want: []agent.SkillFile{{Name: "code-quality", Path: "/home/user/.agents/skills/code-quality/SKILL.md"}},
		},
		{
			name: "git names a revision, not a working file",
			in:   "git -C /home/user/.agents show HEAD:skills/go-code-quality/SKILL.md",
			want: nil,
		},
		{
			name: "no skill",
			in:   "make verify",
			want: nil,
		},
		{name: "listing skill files", in: "ls ~/.agents/skills/*/SKILL.md", want: nil},
		{name: "grep pattern names a path", in: "rg '~/.agents/skills/review/SKILL.md' .", want: nil},
		{name: "output redirection writes a skill", in: "cat /tmp/notes > ~/.agents/skills/review/SKILL.md", want: nil},
		{name: "shell comment mentions a skill", in: "cat /tmp/notes # ~/.agents/skills/review/SKILL.md", want: nil},
		{name: "shell comment covers later operators", in: "cat /tmp/notes # ignored && cat ~/.agents/skills/review/SKILL.md", want: nil},
		{name: "OR branch may be skipped", in: "true || cat ~/.agents/skills/review/SKILL.md", want: nil},
		{name: "OR left side always runs", in: "cat ~/.agents/skills/review/SKILL.md || true", want: []agent.SkillFile{review}},
		{name: "semicolon list runs every read", in: "cat ~/.agents/skills/review/SKILL.md; true", want: []agent.SkillFile{review}},
		{name: "semicolon list keeps a later read", in: "cat /tmp/notes; cat ~/.agents/skills/review/SKILL.md", want: []agent.SkillFile{review}},
		{
			name: "semicolon list with echo separators",
			in:   "cat /home/user/.agents/skills/code-quality/SKILL.md; echo '=== TS ref ==='; cat /home/user/.agents/skills/web-frontend-quality/SKILL.md",
			want: []agent.SkillFile{
				{Name: "code-quality", Path: "/home/user/.agents/skills/code-quality/SKILL.md"},
				{Name: "web-frontend-quality", Path: "/home/user/.agents/skills/web-frontend-quality/SKILL.md"},
			},
		},
		{name: "pipeline runs every stage", in: "cat ~/.agents/skills/review/SKILL.md | head", want: []agent.SkillFile{review}},
		{name: "pipeline stage reads a file", in: "true |& sed -n 1,20p ~/.agents/skills/review/SKILL.md", want: []agent.SkillFile{review}},
		{
			name: "pipeline in a semicolon list",
			in:   "cat ~/.claude/skills/phased-implementation-planning/SKILL.md | sed -n 1,20p; cd ~/src/gomode && cat docs/PLAN.md",
			want: []agent.SkillFile{{Name: "phased-implementation-planning", Path: "~/.claude/skills/phased-implementation-planning/SKILL.md"}},
		},
		// The next four inputs are recorded from real harness sessions: Codex,
		// Claude Code, and Pi batch reads into one command, and OpenCode reads a
		// skill directory outside the installed roots.
		{
			name: "recorded codex semicolon list",
			in:   `/bin/bash -lc 'pwd; git status --short; cat docs/PLAN_SIMPLE_HISTORY.md; cat /home/user/.agents/skills/code-quality/references/typescript.md; cat /home/user/.agents/skills/web-frontend-quality/SKILL.md'`,
			want: []agent.SkillFile{{Name: "web-frontend-quality", Path: "/home/user/.agents/skills/web-frontend-quality/SKILL.md"}},
		},
		{
			name: "recorded claude code semicolon list",
			in:   "cat ~/.claude/skills/web-frontend-quality/SKILL.md; ls ~/.claude/skills/web-frontend-quality ~/.claude/skills/procedural-music-generation; cat ~/.claude/skills/procedural-music-generation/SKILL.md",
			want: []agent.SkillFile{
				{Name: "web-frontend-quality", Path: "~/.claude/skills/web-frontend-quality/SKILL.md"},
				{Name: "procedural-music-generation", Path: "~/.claude/skills/procedural-music-generation/SKILL.md"},
			},
		},
		{
			name: "recorded claude code cd",
			in:   "cd /home/user/.agents/skills; grep -rn 'make verify' code-quality/SKILL.md; cat code-quality/SKILL.md",
			want: []agent.SkillFile{{Name: "code-quality", Path: "/home/user/.agents/skills/code-quality/SKILL.md"}},
		},
		{
			name: "recorded opencode skill dir outside the roots",
			in:   "cat /tmp/go-skill/go-code-quality/SKILL.md",
			want: nil,
		},
		{name: "quoted hash is not a comment", in: "cat '/tmp/#notes' && cat ~/.agents/skills/review/SKILL.md", want: []agent.SkillFile{review}},
		{name: "quoted tilde is relative", in: `cat "~/.agents/skills/review/SKILL.md"`, want: []agent.SkillFile{{Name: "review"}}},
		{name: "named home has no path", in: "cat ~bob/.agents/skills/review/SKILL.md", want: []agent.SkillFile{{Name: "review"}}},
		{name: "sed script mentions a skill", in: "sed -n '/~/.agents/skills/review/SKILL.md/p' /tmp/notes", want: nil},
		{name: "read before output redirection", in: "cat ~/.agents/skills/review/SKILL.md > /tmp/notes", want: []agent.SkillFile{review}},
		{name: "subshell home-relative", in: "(cat ~/.agents/skills/review/SKILL.md)", want: []agent.SkillFile{review}},
		{name: "quoted parenthesis in path", in: `cat "/home/notes)/.agents/skills/review/SKILL.md"`, want: []agent.SkillFile{{Name: "review", Path: "/home/notes)/.agents/skills/review/SKILL.md"}}},
		{name: "subshell absolute", in: "(cat /home/u/.agents/skills/review/SKILL.md)", want: []agent.SkillFile{{Name: "review", Path: "/home/u/.agents/skills/review/SKILL.md"}}},
		{name: "subshell cd", in: "(cd /other && cat .agents/skills/review/SKILL.md)", want: []agent.SkillFile{{Name: "review", Path: "/other/.agents/skills/review/SKILL.md"}}},
		{name: "escaped wrapper", in: `bash -lc "cat \"/a b/.agents/skills/review/SKILL.md\""`, want: []agent.SkillFile{{Name: "review", Path: "/a b/.agents/skills/review/SKILL.md"}}},
		{name: "split substitution", in: "cat $(dirname /repo/file)/.agents/skills/review/SKILL.md", want: []agent.SkillFile{{Name: "review"}}},
		{
			name: "recorded codex for loop with variable assignment",
			in:   `/bin/bash -lc 'for skill in code-quality web-frontend-quality ux-ui-design; do file="/home/user/.agents/skills/$skill/SKILL.md"; wc -l "$file"; cat "$file"; done'`,
			want: []agent.SkillFile{
				{Name: "code-quality", Path: "/home/user/.agents/skills/code-quality/SKILL.md"},
				{Name: "web-frontend-quality", Path: "/home/user/.agents/skills/web-frontend-quality/SKILL.md"},
				{Name: "ux-ui-design", Path: "/home/user/.agents/skills/ux-ui-design/SKILL.md"},
			},
		},
		{
			name: "for loop over brace-expanded home-relative skill paths",
			in:   `for f in ~/.agents/skills/{code-quality,review}/SKILL.md; do cat "$f"; done`,
			want: []agent.SkillFile{codeQuality, review},
		},
		{
			name: "for loop with non-read command ignores skills",
			in:   `for f in ~/.agents/skills/{code-quality,review}/SKILL.md; do grep '^#' "$f" | head -14; done`,
			want: nil,
		},
		{
			name: "for loop over glob stays uncounted",
			in:   `for f in ~/.agents/skills/*/SKILL.md; do cat "$f"; done`,
			want: nil,
		},
		{
			name: "for loop with braced variable reference and dynamic prefix",
			in:   `for s in code-quality review; do cat "$ROOT/.agents/skills/${s}/SKILL.md"; done`,
			want: []agent.SkillFile{{Name: "code-quality"}, {Name: "review"}},
		},
		{
			name: "variable assignment with tilde and append",
			in:   `dir=~/.agents/skills; p="$dir/review"; p+="/SKILL.md"; cat "$p"`,
			want: []agent.SkillFile{review},
		},
		{
			name: "variable overwritten by command substitution loses path",
			in:   `file=/home/user/.agents/skills/review/SKILL.md; file=$(echo nope); cat "$file"`,
			want: nil,
		},
		{
			name: "subshell does not leak variable or cd",
			in:   `(file=/home/user/.agents/skills/review/SKILL.md; cd /home/user/.agents/skills); cat "$file" review/SKILL.md`,
			want: nil,
		},
		{
			name: "for loop with brace expansion inside body",
			in:   `for dir in ~/.agents/skills ~/.claude/skills; do cat "$dir"/{code-quality,review}/SKILL.md; done`,
			want: []agent.SkillFile{
				codeQuality,
				review,
				{Name: "code-quality", Path: "~/.claude/skills/code-quality/SKILL.md"},
				{Name: "review", Path: "~/.claude/skills/review/SKILL.md"},
			},
		},
		{
			name: "nested for loops stop at iteration budget",
			in:   `for a in {1..30}; do for b in {1..30}; do cat ~/.agents/skills/review/SKILL.md; done; done`,
			want: slices.Repeat([]agent.SkillFile{review}, 247),
		},
		{name: "empty", in: "", want: nil},
	}
	for _, line := range data {
		t.Run(line.name, func(t *testing.T) {
			t.Parallel()
			got := agent.SkillsFromCommand(line.in, "")
			if !slices.Equal(got, line.want) {
				t.Errorf("SkillsFromCommand(%q) = %v, want %v", line.in, got, line.want)
			}
		})
	}
}

func TestSkillReadTracker(t *testing.T) {
	t.Run("detached tool confirms a skill after the prompt returns", func(t *testing.T) {
		t.Parallel()
		var tracker agent.SkillReadTracker
		src := taskslogv4.MessageSource{ThreadID: "session"}
		read := &agent.SkillReadMessage{Source: src, Skill: "review", Inferred: true, SourceToolUseID: "command"}
		tracker.Confirm(read)
		tracker.Confirm(&agent.ResultMessage{Source: src, PendingToolUseIDs: []string{"command"}})
		if _, confirmed := tracker.Confirm(&agent.ToolResultMessage{Source: src, ToolUseID: "command"}); !slices.Equal(confirmed, []agent.Message{read}) {
			t.Fatalf("confirmed reads = %v, want the detached command's read", confirmed)
		}
	})
	t.Run("child completion and parent turn boundary", func(t *testing.T) {
		t.Parallel()
		var tracker agent.SkillReadTracker
		parent := taskslogv4.MessageSource{ThreadID: "root", TurnID: "turn"}
		child := taskslogv4.MessageSource{ThreadID: "child", DelegationToolUseID: "delegate"}
		read := &agent.SkillReadMessage{Source: child, Skill: "review", Inferred: true, SourceToolUseID: "same"}
		tracker.Confirm(read)
		tracker.Confirm(&agent.ResultMessage{Source: parent})
		if _, got := tracker.Confirm(&agent.ToolResultMessage{Source: parent, ToolUseID: "same"}); len(got) != 0 {
			t.Fatal("parent tool confirmed a child skill read")
		}
		child.AgentID = "resolved-child"
		if _, got := tracker.Confirm(&agent.ToolResultMessage{Source: child, ToolUseID: "same"}); len(got) != 1 || got[0] != read {
			t.Fatalf("child read lost across parent turn/correlation: %v", got)
		}
	})
	t.Parallel()
	var tracker agent.SkillReadTracker
	read := &agent.SkillReadMessage{Skill: "review", Inferred: true, SourceToolUseID: "call-1"}
	if count, got := tracker.Confirm(read); count || len(got) != 0 {
		t.Fatalf("unconfirmed read = %v, %v", count, got)
	}
	if count, got := tracker.Confirm(&agent.ToolResultMessage{ToolUseID: "call-1", Error: "missing file"}); !count || len(got) != 0 {
		t.Errorf("failed read = %v, %v, want result only", count, got)
	}
	msgs := agent.InferredSkillReadFromPath("/home/user/.agents/skills/review/SKILL.md", "call-1")
	for _, m := range msgs {
		if count, got := tracker.Confirm(m); count || len(got) != 0 {
			t.Fatalf("unconfirmed %T = %v, %v", m, count, got)
		}
	}
	count, got := tracker.Confirm(&agent.ToolResultMessage{ToolUseID: "call-1"})
	if !count || !slices.Equal(got, msgs) {
		t.Errorf("successful read = %v, %v, want result, read, and load", count, got)
	}
	if load, ok := got[1].(*agent.SkillLoadMessage); !ok || load.Path != "/home/user/.agents/skills/review/SKILL.md" {
		t.Errorf("load = %#v, want the opened path", got[1])
	}
	if count, got := tracker.Confirm(&agent.SkillLoadMessage{Skill: "review"}); !count || len(got) != 0 {
		t.Errorf("reported load = %v, %v, want countable", count, got)
	}
	if msgs := agent.InferredSkillReadFromPath("/home/user/.agents/skills/review/SKILL.md", ""); len(msgs) != 1 {
		t.Errorf("sourceless inference = %#v, want only the read", msgs)
	}
	tracker.Confirm(read)
	tracker.Confirm(&agent.ResultMessage{})
	if count, got := tracker.Confirm(&agent.ToolResultMessage{ToolUseID: "call-1"}); !count || len(got) != 0 {
		t.Errorf("turn boundary retained %v, %v, want only result", count, got)
	}
}

func TestInferredSkillReadsFromCommand(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, cmd, cwd, path string }{
		{name: "relative with cwd", cmd: "cat .agents/skills/review/SKILL.md", cwd: "/repo", path: "/repo/.agents/skills/review/SKILL.md"},
		{name: "relative without cwd", cmd: "cat .agents/skills/review/SKILL.md"},
		{name: "dynamic prefix", cmd: "cat $ROOT/.agents/skills/review/SKILL.md", cwd: "/repo"},
		{name: "cd dependent", cmd: "cd /other && cat .agents/skills/review/SKILL.md", cwd: "/repo", path: "/other/.agents/skills/review/SKILL.md"},
		{name: "cd into a skills root", cmd: "cd /home/user/.agents/skills && cat review/SKILL.md", cwd: "/repo", path: "/home/user/.agents/skills/review/SKILL.md"},
		{name: "absolute after cd", cmd: "cd /other && cat /home/user/.agents/skills/review/SKILL.md", cwd: "/repo", path: "/home/user/.agents/skills/review/SKILL.md"},
		{name: "home-relative", cmd: "cat ~/.agents/skills/review/SKILL.md", cwd: "/repo", path: "~/.agents/skills/review/SKILL.md"},
		{name: "quoted tilde with cwd", cmd: `cat "~/.agents/skills/review/SKILL.md"`, cwd: "/repo", path: "/repo/~/.agents/skills/review/SKILL.md"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			msgs := agent.InferredSkillReadsFromCommand(tc.cmd, tc.cwd, "call-1")
			if len(msgs) != 2 {
				t.Fatalf("messages = %v, want read and load", msgs)
			}
			if read, ok := msgs[0].(*agent.SkillReadMessage); !ok || read.Skill != "review" {
				t.Errorf("read = %#v", msgs[0])
			}
			if load, ok := msgs[1].(*agent.SkillLoadMessage); !ok || load.Skill != "review" || load.Path != tc.path {
				t.Errorf("load = %#v, want review with path %q", msgs[1], tc.path)
			}
		})
	}
}

func BenchmarkSkillsFromCommand(b *testing.B) {
	for _, tc := range []struct {
		name string
		cmd  string
		want int
	}{
		{name: "no skill", cmd: "make verify && go test ./... && git status --short"},
		{
			name: "two reads",
			cmd:  `sed -n '1,240p' /home/user/.agents/skills/code-quality/SKILL.md && sed -n '1,240p' /home/user/.agents/skills/go-code-quality/SKILL.md`,
			want: 2,
		},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				if len(agent.SkillsFromCommand(tc.cmd, "/repo")) != tc.want {
					b.Fatal("wrong skill reads")
				}
			}
		})
	}
}

func BenchmarkSkillReadTracker(b *testing.B) {
	b.Run("Confirm", func(b *testing.B) {
		var tracker agent.SkillReadTracker
		read := &agent.SkillReadMessage{Skill: "review", Inferred: true, SourceToolUseID: "call-1"}
		result := &agent.ToolResultMessage{ToolUseID: "call-1"}
		b.ReportAllocs()
		for range b.N {
			tracker.Confirm(read)
			if count, confirmed := tracker.Confirm(result); !count || len(confirmed) != 1 {
				b.Fatal("lost confirmed read")
			}
		}
	})
}

func TestSkillToolTracker(t *testing.T) {
	t.Parallel()
	t.Run("Observe", func(t *testing.T) {
		t.Parallel()
		var tracker agent.SkillToolTracker
		child := &agent.ToolUseMessage{ToolUseID: "shared", Name: "Read"}
		child.Source.AgentID = "child"
		for i, tc := range []struct {
			message agent.Message
			hidden  bool
		}{
			{&agent.SkillReadMessage{ToolUseID: "shared", Skill: "review"}, false},
			{child, false},
			{&agent.ToolUseMessage{ToolUseID: "shared", Name: "skill"}, true},
			{&agent.ToolOutputDeltaMessage{ToolUseID: "shared", Delta: "contents"}, true},
			{&agent.ToolResultMessage{ToolUseID: "shared", Error: "failed"}, true},
			{&agent.ToolUseMessage{ToolUseID: "shared", Name: "Read"}, false},
			{&agent.SkillReadMessage{ToolUseID: "pending", Skill: "review"}, false},
			{&agent.ResultMessage{}, false},
			{&agent.ToolUseMessage{ToolUseID: "pending", Name: "Read"}, false},
		} {
			if hidden := tracker.Observe(tc.message); hidden != tc.hidden {
				t.Fatalf("event %d (%T) hidden=%v; want %v", i, tc.message, hidden, tc.hidden)
			}
		}
		for _, msg := range agent.InferredSkillReadFromPath("/home/user/.agents/skills/review/SKILL.md", "file") {
			if tracker.Observe(msg) {
				t.Fatalf("inferred skill metadata hidden: %T", msg)
			}
		}
		if tracker.Observe(&agent.ToolUseMessage{ToolUseID: "file", Name: "Read"}) {
			t.Fatal("inferred skill file read was hidden")
		}
	})
}
