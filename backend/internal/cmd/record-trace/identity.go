// Removal of the recording host's identity from recordings, including text that a harness streamed in chunks.

package main

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"regexp"
	"slices"
	"strings"
)

// hostIdentity lists what differs between recording hosts, with replacements.
// An earlier entry wins at the same position.
type hostIdentity []identityValue

// newHostIdentity collects the host work directory, which a local recording
// exposes and a container mounts at containerWorkDir, the harness's home, and
// the host's identity: the Git user email and name, and the OS user and host
// names. Harnesses echo them in workspace roots, prompts and skill catalogs.
func newHostIdentity(ctx context.Context, workDir, harnessHome string) hostIdentity {
	var osUser, host string
	if u, err := user.Current(); err == nil {
		osUser = u.Username
	}
	if h, err := os.Hostname(); err == nil {
		host = h
	}
	home, _ := os.UserHomeDir()
	return buildHostIdentity(workDir, []string{harnessHome, home}, gitConfig(ctx, "user.email"), gitConfig(ctx, "user.name"), osUser, host)
}

// match returns the entry that s starts with, or nil.
func (h hostIdentity) match(s string) *identityValue {
	for i := range h {
		if strings.HasPrefix(s, h[i].old) {
			return &h[i]
		}
	}
	return nil
}

// replace replaces every value in text.
func (h hostIdentity) replace(text string) string {
	pairs := make([]string, 0, 2*len(h))
	for _, v := range h {
		pairs = append(pairs, v.old, v.repl)
	}
	return strings.NewReplacer(pairs...).Replace(text)
}

// replaceSplit replaces the values in the text that chunks form together. A
// replacement goes to the chunk where its value starts.
func (h hostIdentity) replaceSplit(chunks []string) []string {
	joined := strings.Join(chunks, "")
	out := make([]string, len(chunks))
	pos, skip := 0, 0
	for i, chunk := range chunks {
		var b strings.Builder
		for range len(chunk) {
			if pos >= skip {
				if v := h.match(joined[pos:]); v != nil {
					b.WriteString(v.repl)
					skip = pos + len(v.old)
				} else {
					b.WriteByte(joined[pos])
				}
			}
			pos++
		}
		out[i] = b.String()
	}
	return out
}

// check fails when a decoded string of text, or the streamed text at one
// location of successive records, still holds a value. Joining by location
// alone does not depend on replaceStreamed recognizing a stream.
func (h hostIdentity) check(text string) error {
	streams := map[string][]string{}
	err := eachString(text, func(s jsonString) {
		key := "\x00" + s.value
		if s.streamed() {
			key = s.pointer
		}
		streams[key] = append(streams[key], s.value)
	})
	if err != nil {
		return err
	}
	for _, values := range streams {
		joined := strings.Join(values, "")
		for i := range len(joined) {
			if v := h.match(joined[i:]); v != nil {
				return fmt.Errorf("the sanitized recording still holds this host's %s", v.kind)
			}
		}
	}
	return nil
}

// replaceStreamed replaces the values that a harness split across the chunks
// of streamed text, which no single record holds.
func (h hostIdentity) replaceStreamed(text string) (string, error) {
	var order []string
	streams := map[string][]jsonString{}
	offset := 0
	for line := range strings.Lines(text) {
		var chunks []jsonString
		if err := eachString(line, func(s jsonString) {
			if s.streamed() {
				chunks = append(chunks, s)
			}
		}); err != nil {
			return "", err
		}
		if len(chunks) != 0 {
			record, err := streamKey(line, chunks)
			if err != nil {
				return "", err
			}
			for _, c := range chunks {
				key := c.pointer + "\x00" + record
				if _, ok := streams[key]; !ok {
					order = append(order, key)
				}
				c.start += offset
				c.end += offset
				streams[key] = append(streams[key], c)
			}
		}
		offset += len(line)
	}
	var edits []jsonString
	for _, key := range order {
		stream := streams[key]
		values := make([]string, len(stream))
		for i, c := range stream {
			values[i] = c.value
		}
		for i, v := range h.replaceSplit(values) {
			if v != values[i] {
				stream[i].value = v
				edits = append(edits, stream[i])
			}
		}
	}
	slices.SortFunc(edits, func(a, b jsonString) int { return a.start - b.start })
	var out []byte
	copied := 0
	for _, e := range edits {
		out = append(out, text[copied:e.start]...)
		var err error
		if out, err = jsontext.AppendQuote(out, e.value); err != nil {
			return "", fmt.Errorf("quote streamed text: %w", err)
		}
		copied = e.end
	}
	return string(append(out, text[copied:]...)), nil
}

type identityValue struct {
	// kind names the value in errors, which must not print the value itself.
	kind      string
	old, repl string
}

var reNotSlug = regexp.MustCompile(`[^a-zA-Z0-9]`)

// buildHostIdentity maps homes to the container's home so host and container
// recordings agree. It also replaces the email's local part, which is often
// the account name in home paths. Empty, short and generic values are skipped:
// they would replace unrelated text.
func buildHostIdentity(workDir string, homes []string, email, name, osUser, host string) hostIdentity {
	const generic = "/root /home/user user@example.com Test User host"
	var id hostIdentity
	add := func(kind, s, repl string) {
		if len(s) >= 3 && !strings.Contains(generic, s) {
			id = append(id, identityValue{kind, s, repl})
		}
	}
	// The paths and email go before the names they contain. A retained home
	// extends its work directory's path, so it goes first.
	for _, home := range homes {
		if home != "" {
			// sanitize maps the container's home to its work directory too.
			add("home directory", home+"/", containerWorkDir+"/")
		}
		add("home directory", home, "/home/user")
	}
	add("work directory", workDir, containerWorkDir)
	// OpenCode titles a tool call with the path less its leading slash.
	add("work directory", strings.TrimPrefix(workDir, "/"), strings.TrimPrefix(containerWorkDir, "/"))
	// Claude Code and Pi name a project's session directory after its path.
	add("work directory", reNotSlug.ReplaceAllString(workDir, "-"), "-workspace")
	add("Git email", email, "user@example.com")
	add("Git name", name, "Test User")
	if local, _, ok := strings.Cut(email, "@"); ok {
		add("Git email account", local, "user")
	}
	add("OS user", osUser, "user")
	add("host name", host, "host")
	return id
}

// jsonString is a string value of a record. Its quoted form is at [start:end).
type jsonString struct {
	pointer    string
	value      string
	start, end int
}

// streamed reports whether the harnesses stream text in chunks under this
// member name.
func (s *jsonString) streamed() bool {
	switch s.pointer[strings.LastIndexByte(s.pointer, '/')+1:] {
	case "delta", "partial_json", "text", "thinking":
		return true
	}
	return false
}

// eachString calls visit with each string value and member name of text's JSON
// records.
func eachString(text string, visit func(jsonString)) error {
	dec := jsontext.NewDecoder(strings.NewReader(text), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	for {
		tok, err := dec.ReadToken()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("find strings: %w", err)
		}
		if tok.Kind() != jsontext.KindString {
			continue
		}
		s := jsonString{value: tok.String(), end: int(dec.InputOffset())}
		// An odd length follows a member name, which is not a value to join.
		if kind, n := dec.StackIndex(dec.StackDepth()); kind != jsontext.KindBeginObject || n%2 == 0 {
			s.pointer = string(dec.StackPointer())
		}
		if s.streamed() {
			// The token starts at the last quote that opens a value.
			quoted, err := rawStringStart(text[:s.end])
			if err != nil {
				return err
			}
			s.start = quoted
		}
		visit(s)
	}
}

// rawStringStart returns the offset of the quoted string that ends text.
func rawStringStart(text string) (int, error) {
	for i := len(text) - 2; i >= 0; i-- {
		if text[i] != '"' {
			continue
		}
		escapes := 0
		for i-escapes > 0 && text[i-escapes-1] == '\\' {
			escapes++
		}
		if escapes%2 == 0 {
			return i, nil
		}
	}
	return 0, errors.New("find strings: no opening quote")
}

// streamKey identifies the stream that a record extends: the record itself,
// less its chunks and what changes from one chunk to the next.
func streamKey(line string, chunks []jsonString) (string, error) {
	var b strings.Builder
	copied := 0
	for _, c := range chunks {
		b.WriteString(line[copied:c.start])
		b.WriteString(`""`)
		copied = c.end
	}
	b.WriteString(line[copied:])
	var record any
	if err := json.Unmarshal([]byte(b.String()), &record, jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true)); err != nil {
		return "", fmt.Errorf("identify streamed text: %w", err)
	}
	dropVolatile(record)
	key, err := json.Marshal(record, json.Deterministic(true), jsontext.AllowInvalidUTF8(true))
	return string(key), err
}

func dropVolatile(v any) {
	switch v := v.(type) {
	case map[string]any:
		for _, name := range []string{"emittedAtMs", "estimated_tokens", "ts", "usage", "uuid"} {
			delete(v, name)
		}
		for _, child := range v {
			dropVolatile(child)
		}
	case []any:
		for _, child := range v {
			dropVolatile(child)
		}
	}
}
