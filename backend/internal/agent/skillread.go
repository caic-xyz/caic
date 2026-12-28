// Skill-read inference, confirmation, and presentation distinguish native machinery from loaded skills.

package agent

import (
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

const (
	// skillRootDir matches a directory a harness scans for installed skills.
	// OpenCode reads ~/.claude and ~/.agents like Claude Code, and adds its
	// own config directories: ~/.config/opencode, ~/.opencode, and any
	// .opencode between the working directory and the worktree root. agy
	// reads ~/.gemini/antigravity-cli/skills.
	skillRootDir = `(?:\.(?:agents|claude|codex|gemini|opencode|pi)|\.config/opencode)`
	// pathChar accepts literal file paths, including spaces. Shell operands
	// are unquoted before matching.
	pathChar = "[^\"'`]"
	// nameChar additionally excludes the separator, so a capture is one
	// directory name.
	nameChar = "[^\"'`/]"
)

// installedSkillPath matches one SKILL.md under an installed skill root and
// captures the directory holding it.
//
// A skill nests: OpenCode globs {skill,skills}/**/SKILL.md and the external
// roots use skills/**/SKILL.md, so ~/.agents/skills/synced/<id>/SKILL.md is
// one skill. The directory holding SKILL.md names it here. A harness reads the
// real name from the file's frontmatter, which a path cannot see.
//
// The root anchor keeps repository sources out. caic ships
// internal/server/skills/tasks/SKILL.md and the widget plugin's own skill, and
// a bare skills/ path also appears in a URL and in a git revision argument.
var installedSkillPath = regexp.MustCompile(
	`(?:^|[^\w.@-])` + skillRootDir + `/(?:` + pathChar + `*/)?skills?/(?:` + pathChar + `*/)?(` + nameChar + `+)/SKILL\.md$`)

// SkillFile identifies an installed skill and the SKILL.md path that loads it.
type SkillFile struct {
	// Name is the directory holding SKILL.md.
	Name string
	// Path is the literal file-tool path or a resolved shell operand. A `~/`
	// operand stays home-relative; the task runtime resolves it. Shell
	// inference omits it when expansion makes it unknown, or when a relative
	// operand lacks an absolute cwd or follows a directory-changing command.
	Path string
}

// SkillFromPath returns the skill a file path belongs to. It returns the zero
// value when the path names no installed skill.
func SkillFromPath(p string) SkillFile {
	if p == "" {
		return SkillFile{}
	}
	loc := installedSkillPath.FindStringSubmatchIndex(p)
	if loc == nil {
		return SkillFile{}
	}
	if strings.ContainsAny(p[loc[0]:loc[1]], "*?[]{}$") {
		return SkillFile{}
	}
	return SkillFile{Name: p[loc[2]:loc[3]], Path: p}
}

// inferred appends the read and the pending load that opening f implies.
func (f *SkillFile) inferred(msgs []Message, sourceID string) []Message {
	msgs = append(msgs, &SkillReadMessage{Skill: f.Name, Inferred: true, SourceToolUseID: sourceID})
	if sourceID != "" {
		msgs = append(msgs, &SkillLoadMessage{Skill: f.Name, Path: f.Path, SourceToolUseID: sourceID})
	}
	return msgs
}

// SkillsFromCommand returns the skills a shell command opens, in the order
// they appear. One command can open several: Codex bundles its reads into a
// single bash invocation.
//
// The caller must pass a command, not a whole tool input. Only simple
// file-reading commands are considered; shell listings, searches, and globs
// are not evidence that the skill file was opened. Brace expansion, simple
// variable assignments, and static `for ... in` loops can supply operands.
// Relative operands resolve against cwd and a literal cd target; unresolved
// paths retain only the skill name.
//
// A read counts when its statement certainly ran before the result: a `;` list,
// a newline, an `&&` chain, every pipeline stage, and the left side of `||`
// all count. The right side of `||` may be skipped and a background statement
// outlives the result, so those contribute nothing. A failing read inside the accepted forms still
// counts, because neither a list nor a pipeline reports per-statement status
// and the confirming tool result gates the credit.
func SkillsFromCommand(cmd, cwd string) []SkillFile {
	if !strings.Contains(cmd, "SKILL.md") {
		return nil // most commands open no skill, and a parse cannot change that
	}
	file, err := syntax.NewParser().Parse(strings.NewReader(cmd), "")
	if err != nil {
		return nil
	}
	s := commandScanner{cwd: cwd, cwdKnown: true}
	s.statements(file.Stmts)
	return s.files
}

// maxLoopIterations bounds total `for` iterations scanned in one command.
const maxLoopIterations = 256

// varValue holds a tracked shell variable's resolved text and expansion state.
type varValue struct {
	text    string
	dynamic bool
	tilde   bool
}

// commandScanner collects the listed skills of the statements that certainly
// ran, tracking the cwd a literal cd establishes and simple shell variables.
type commandScanner struct {
	cwd       string
	cwdKnown  bool
	vars      map[string]varValue
	loopSteps int
	files     []SkillFile
}

// statements visits statements that certainly run: semicolons and newlines.
func (s *commandScanner) statements(stmts []*syntax.Stmt) {
	for _, st := range stmts {
		s.statement(st)
	}
}

func (s *commandScanner) statement(st *syntax.Stmt) {
	if st.Background || st.Coprocess {
		return
	}
	switch cmd := st.Cmd.(type) {
	case *syntax.CallExpr:
		s.call(cmd)
	case *syntax.BinaryCmd:
		// `&&` proves both sides ran once the tool result succeeds, and every
		// pipeline stage runs. An `||` left side always runs; its right side
		// may be skipped.
		s.statement(cmd.X)
		switch cmd.Op {
		case syntax.AndStmt, syntax.Pipe, syntax.PipeAll:
			s.statement(cmd.Y)
		case syntax.OrStmt:
		}
	case *syntax.Subshell:
		cwd := s.cwd
		cwdKnown := s.cwdKnown
		vars := maps.Clone(s.vars)
		s.statements(cmd.Stmts)
		s.cwd = cwd
		s.cwdKnown = cwdKnown
		s.vars = vars
	case *syntax.Block:
		s.statements(cmd.Stmts)
	case *syntax.ForClause:
		s.forLoop(cmd)
	}
}

func (s *commandScanner) call(call *syntax.CallExpr) {
	if len(call.Args) == 0 {
		s.assigns(call.Assigns)
		return
	}
	verb, ok := s.literal(call.Args[0])
	if !ok {
		return
	}
	if verb == "cd" || verb == "pushd" || verb == "popd" {
		s.changeDir(verb, call.Args[1:])
		return
	}
	if verb == "bash" || verb == "/bin/bash" {
		s.wrapper(call.Args[1:])
		return
	}
	switch verb {
	case "cat", "head", "tail", "less", "more", "bat", "nl", "sed":
		s.reads(verb, call.Args[1:])
	}
}

// assigns updates tracked shell variables for a bare assignment statement.
func (s *commandScanner) assigns(assigns []*syntax.Assign) {
	for _, a := range assigns {
		if a.Name == nil || a.Naked {
			continue
		}
		name := a.Name.Value
		if a.Index != nil || a.Array != nil {
			delete(s.vars, name)
			continue
		}
		var rhs varValue
		if a.Value != nil {
			rhs = s.wordValue(a.Value)
		}
		if a.Append {
			prev, ok := s.vars[name]
			if !ok {
				delete(s.vars, name)
				continue
			}
			rhs = varValue{
				text:    prev.text + rhs.text,
				dynamic: prev.dynamic || rhs.dynamic,
				tilde:   prev.tilde,
			}
		}
		s.setVar(name, rhs)
	}
}

func (s *commandScanner) setVar(name string, v varValue) {
	if s.vars == nil {
		s.vars = make(map[string]varValue)
	}
	s.vars[name] = v
}

// forLoop walks a static `for name in ...; do ...; done` loop.
func (s *commandScanner) forLoop(fc *syntax.ForClause) {
	if fc.Select {
		return
	}
	iter, ok := fc.Loop.(*syntax.WordIter)
	if !ok || iter.Name == nil || len(iter.Items) == 0 {
		return
	}
	items := expandBraces(iter.Items)
	if len(items) == 0 {
		return
	}
	// Evaluate loop items once before running the body, matching shell semantics.
	vals := make([]varValue, len(items))
	for i, item := range items {
		vals[i] = s.wordValue(item)
	}
	name := iter.Name.Value
	for _, v := range vals {
		if s.loopSteps >= maxLoopIterations {
			return
		}
		s.loopSteps++
		s.setVar(name, v)
		s.statements(fc.Do)
	}
}

// wrapper follows a bash -lc script argument to the reads it runs.
func (s *commandScanner) wrapper(args []*syntax.Word) {
	if len(args) != 2 {
		return
	}
	flag, ok := s.literal(args[0])
	if !ok || !strings.HasPrefix(flag, "-") || !strings.Contains(flag, "c") {
		return
	}
	script, ok := s.literal(args[1])
	if !ok {
		return
	}
	file, err := syntax.NewParser().Parse(strings.NewReader(script), "")
	if err != nil {
		return
	}
	cwd := s.cwd
	cwdKnown := s.cwdKnown
	vars := s.vars
	s.vars = nil
	s.statements(file.Stmts)
	s.cwd = cwd
	s.cwdKnown = cwdKnown
	s.vars = vars
}

// changeDir resolves a literal cd target. Every other form leaves the cwd
// unknown, so a relative read after it keeps only its skill name.
func (s *commandScanner) changeDir(verb string, args []*syntax.Word) {
	prevKnown := s.cwdKnown
	s.cwdKnown = false
	if verb != "cd" || len(args) != 1 {
		return
	}
	target, ok := s.literal(args[0])
	if !ok || strings.HasPrefix(target, "~") {
		return
	}
	switch {
	case path.IsAbs(target):
		s.cwd = path.Clean(target)
	case prevKnown && path.IsAbs(s.cwd):
		s.cwd = path.Join(s.cwd, target)
	default:
		return
	}
	s.cwdKnown = true
}

// reads appends the skills named by a read command's operands. A redirection
// target is never an operand here, so a write to a skill path stays uncounted.
func (s *commandScanner) reads(verb string, args []*syntax.Word) {
	args = expandBraces(args)
	scriptSeen := verb != "sed"
	for i := 0; i < len(args); i++ {
		v := s.wordValue(args[i])
		if strings.HasPrefix(v.text, "-") && !v.dynamic {
			if verb == "sed" && (v.text == "-e" || v.text == "-f") {
				i++
				scriptSeen = true
			}
			continue
		}
		if !scriptSeen {
			scriptSeen = true // sed's first positional operand is its script
			continue
		}
		if v.text == "" {
			continue
		}
		// Resolve before matching so a cd into a skills root reveals a relative
		// name/SKILL.md operand. Only an unquoted leading ~ expands; `~/` keeps
		// its home-relative path for the runtime to resolve. Any other
		// unresolved or expanded operand names the skill without a path.
		operand := v.text
		if s.cwdKnown && !v.dynamic && !v.tilde && !path.IsAbs(v.text) {
			if path.IsAbs(s.cwd) {
				operand = path.Join(s.cwd, v.text)
			}
		}
		f := SkillFromPath(operand)
		if f.Name == "" {
			continue
		}
		if v.dynamic || (!path.IsAbs(f.Path) && (!v.tilde || !strings.HasPrefix(f.Path, "~/"))) {
			f.Path = ""
		}
		s.files = append(s.files, f)
	}
}

// hasBraces ensures brace expressions in word are split and reports whether any
// exist. syntax.SplitBraces mutates word in place, so a second pass over a loop
// body sees existing BraceExp parts rather than unsplit literals.
func hasBraces(word *syntax.Word) bool {
	if syntax.SplitBraces(word) {
		return true
	}
	return slices.ContainsFunc(word.Parts, func(part syntax.WordPart) bool {
		_, ok := part.(*syntax.BraceExp)
		return ok
	})
}

// expandBraces resolves Bash braces in args when any word contains a brace
// expression. Bound the work per list because the product of brace lists can be
// much larger than the logged command. Returns nil if it exceeds the cap.
func expandBraces(args []*syntax.Word) []*syntax.Word {
	for i, arg := range args {
		if hasBraces(arg) {
			return expandReadArgs(args, i)
		}
	}
	return args
}

// expandReadArgs resolves Bash braces starting at the first split argument.
func expandReadArgs(args []*syntax.Word, start int) []*syntax.Word {
	const maxExpandedArgs = 256
	expanded := make([]*syntax.Word, 0, len(args))
	expanded = append(expanded, args[:start]...)
	n := 0
	for i, arg := range args[start:] {
		if i != 0 && !hasBraces(arg) {
			expanded = append(expanded, arg)
			continue
		}
		for word, err := range expand.BracesSeq(nil, arg) {
			if err != nil || n == maxExpandedArgs {
				return nil
			}
			n++
			// Bash drops empty unquoted words before assigning argument slots.
			if slices.ContainsFunc(word.Parts, func(part syntax.WordPart) bool {
				lit, ok := part.(*syntax.Lit)
				return !ok || lit.Value != ""
			}) {
				expanded = append(expanded, word)
			}
		}
	}
	return expanded
}

// wordValue returns a word's resolved text, whether any part of it expands
// dynamically at run time, and whether it starts with an unquoted tilde. An
// unknown expansion contributes no text, so a skill name after it stays visible
// while its path stays unknown.
func (s *commandScanner) wordValue(word *syntax.Word) varValue {
	var b strings.Builder
	dynamic := false
	tilde := false
	atStart := true
	var walk func(parts []syntax.WordPart, quoted bool)
	walk = func(parts []syntax.WordPart, quoted bool) {
		for _, part := range parts {
			switch part := part.(type) {
			case *syntax.Lit:
				text := unescape(part.Value, quoted)
				if atStart && !quoted && strings.HasPrefix(part.Value, "~") {
					tilde = true
				}
				if text != "" {
					atStart = false
				}
				b.WriteString(text)
			case *syntax.SglQuoted:
				atStart = false
				b.WriteString(part.Value)
			case *syntax.DblQuoted:
				walk(part.Parts, true)
			case *syntax.ParamExp:
				if name := simpleParamName(part); name != "" {
					if v, ok := s.vars[name]; ok {
						if atStart && v.tilde {
							tilde = true
						}
						if v.text != "" || v.dynamic {
							atStart = false
						}
						b.WriteString(v.text)
						if v.dynamic {
							dynamic = true
						}
						continue
					}
				}
				dynamic = true
				atStart = false
			default:
				dynamic = true
				atStart = false
			}
		}
	}
	walk(word.Parts, false)
	return varValue{text: b.String(), dynamic: dynamic, tilde: tilde}
}

// simpleParamName returns the variable name for a plain $var or ${var}
// expansion, or "" for any operator or subscript form.
func simpleParamName(pe *syntax.ParamExp) string {
	if pe.Param == nil || pe.Excl || pe.Length || pe.Width || pe.IsSet ||
		pe.NestedParam != nil || pe.Index != nil || len(pe.Subscripts) > 0 ||
		len(pe.Modifiers) > 0 || pe.Slice != nil || pe.Repl != nil ||
		pe.Names != 0 || pe.Exp != nil || pe.Flags != nil {
		return ""
	}
	return pe.Param.Value
}

// unescape resolves a literal's backslash escapes. Inside double quotes the
// shell only escapes $, `, ", backslash, and a newline.
func unescape(s string, quoted bool) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\\' && i+1 < len(s) {
			next := s[i+1]
			if !quoted || next == '$' || next == '`' || next == '"' || next == '\\' || next == '\n' {
				i++
				if next != '\n' {
					b.WriteByte(next)
				}
				continue
			}
		}
		b.WriteByte(c)
	}
	return b.String()
}

// literal returns a word's text when nothing in it expands dynamically.
func (s *commandScanner) literal(word *syntax.Word) (string, bool) {
	v := s.wordValue(word)
	return v.text, !v.dynamic
}

// InferredSkillReadFromPath returns the messages for a path a harness opened,
// or nil when the path names no installed skill: an analytics read and, when
// sourceID can confirm it, a load carrying the opened SKILL.md.
//
// Native skill tools report skill identity directly. File-reading tools
// instead identify a skill through its installed SKILL.md path.
func InferredSkillReadFromPath(p, sourceID string) []Message {
	f := SkillFromPath(p)
	if f.Name == "" {
		return nil
	}
	return f.inferred(nil, sourceID)
}

// InferredSkillReadsFromCommand returns the messages for each skill a shell
// command opens, as [InferredSkillReadFromPath] does for one path. Relative
// operands resolve against cwd; unresolved paths retain only the skill name.
func InferredSkillReadsFromCommand(cmd, cwd, sourceID string) []Message {
	files := SkillsFromCommand(cmd, cwd)
	if len(files) == 0 {
		return nil
	}
	msgs := make([]Message, 0, 2*len(files))
	for _, f := range files {
		msgs = f.inferred(msgs, sourceID)
	}
	return msgs
}

// SkillReadTracker releases inferred reads and loads only after the opening
// tool succeeds. A turn boundary discards those whose result never arrived.
type SkillReadTracker struct {
	pending map[ToolKey][]Message
}

// Confirm reports whether the input is already countable and returns the
// inferred reads and loads confirmed by a successful tool result, in arrival
// order. Ordinary messages allocate nothing.
func (t *SkillReadTracker) Confirm(m Message) (bool, []Message) {
	var source ToolKey
	switch m := m.(type) {
	case *SkillReadMessage:
		if !m.Inferred {
			return true, nil
		}
		if m.SourceToolUseID == "" {
			return false, nil
		}
		source = ToolKeyForSource(m.Provenance(), m.SourceToolUseID)
	case *SkillLoadMessage:
		if m.SourceToolUseID == "" {
			return true, nil
		}
		source = ToolKeyForSource(m.Provenance(), m.SourceToolUseID)
	case *ToolResultMessage:
		key := ToolKeyForSource(m.Provenance(), m.ToolUseID)
		confirmed := t.pending[key]
		delete(t.pending, key)
		if m.Error != "" {
			return true, nil
		}
		return true, confirmed
	case *ResultMessage:
		scope := ToolKeyForSource(m.Provenance(), "")
		for pending := range t.pending {
			key := pending
			key.ToolUseID = ""
			if key == scope && !slices.Contains(m.PendingToolUseIDs, pending.ToolUseID) {
				delete(t.pending, pending)
			}
		}
		return true, nil
	default:
		return true, nil
	}
	if t.pending == nil {
		t.pending = make(map[ToolKey][]Message)
	}
	t.pending[source] = append(t.pending[source], m)
	return false, nil
}

// SkillToolTracker identifies generic reported-skill tool messages hidden by
// presentation. It leaves the messages available to accounting and analytics.
// The zero value is ready to observe an ordered stream.
type SkillToolTracker struct {
	pending map[ToolKey]struct{}
}

// Observe reports whether a generic tool message belongs to reported skill
// machinery. A [SkillReadMessage] must precede the generic invocation. Results
// release that identity, and turn boundaries discard uncompleted invocations.
func (t *SkillToolTracker) Observe(msg Message) bool {
	var id string
	switch m := msg.(type) {
	case *SkillReadMessage:
		if m.ToolUseID == "" {
			return false
		}
		key := ToolKeyForSource(m.Provenance(), m.ToolUseID)
		_, exists := t.pending[key]
		if t.pending == nil || (!exists && len(t.pending) == maxPendingSkillTools) {
			t.pending = make(map[ToolKey]struct{})
		}
		t.pending[key] = struct{}{}
		return false
	case *ToolUseMessage:
		id = m.ToolUseID
	case *ToolResultMessage:
		id = m.ToolUseID
	case *ToolOutputDeltaMessage:
		id = m.ToolUseID
	case *ResultMessage:
		scope := ToolKeyForSource(m.Provenance(), "")
		for key := range t.pending {
			owner := key
			owner.ToolUseID = ""
			if owner == scope {
				delete(t.pending, key)
			}
		}
		return false
	default:
		return false
	}
	if id == "" {
		return false
	}
	key := ToolKeyForSource(msg.Provenance(), id)
	_, hidden := t.pending[key]
	if _, terminal := msg.(*ToolResultMessage); terminal {
		delete(t.pending, key)
	}
	return hidden
}

// maxPendingSkillTools bounds unmatched native skill invocations in a stream.
const maxPendingSkillTools = 1024
