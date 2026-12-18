// Tests glasses cards, display selection, text wrapping, and MCP paging, and captures the documentation screenshots.

package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gomodedev/gomode"
	"github.com/gomodedev/gomode/mcp"
	"github.com/maruel/apisdkgen/apidto"
	"github.com/maruel/ksid"
	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/caic-xyz/caic/backend/internal/agent/agenttest"
	"github.com/caic-xyz/caic/backend/internal/agent/claudecode"
	"github.com/caic-xyz/caic/backend/internal/agent/harness"
	"github.com/caic-xyz/caic/backend/internal/auth"
	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/server/mcpschema"
	"github.com/caic-xyz/caic/backend/internal/task"
	"github.com/caic-xyz/caic/backend/internal/task/taskrun/taskruntest"
	logdata "github.com/caic-xyz/caic/backend/internal/taskslog/data/v4"
)

// The displays Go Mode declares for Halo and Even G2.
const (
	haloDisplayJSON = `{"width":256,"height":256,"shape":"circle","colorSpace":"rgb","bitsPerPixel":4,"imageTypes":["image/png"],"textSize":24}`
	g2DisplayJSON   = `{"width":576,"height":288,"shape":"rectangle","colorSpace":"luminance","bitsPerPixel":4}`
)

// glassesRequestMeta declares display, a JSON settings object, as the
// connected glasses, or no glasses when display is empty.
func glassesRequestMeta(t *testing.T, display string) *mcp.RequestMeta {
	capabilities := `{}`
	if display != "" {
		capabilities = `{"extensions":{"com.fghbuild.gomode/display":` + display + `}}`
	}
	var meta mcp.RequestMeta
	if err := json.Unmarshal([]byte(`{"io.modelcontextprotocol/clientCapabilities":`+capabilities+`}`), &meta); err != nil {
		t.Fatal(err)
	}
	return &meta
}

func TestTasksShowOnGlasses(t *testing.T) {
	t.Parallel()
	// newTools serves tasks in the given states, titled after their prompts.
	newTools := func(t *testing.T, states ...task.State) *mcpTools {
		s := newTestRouter(t, nil)
		for i, state := range states {
			id := ksid.NewID()
			tk := mustNewTask(t, id, agent.Prompt{Text: []string{"Fix the flaky login test", "Add dark mode"}[i%2]}, harness.Claude)
			taskruntest.SetState(tk, state)
			insertTestTask(s, id, tk)
		}
		return &mcpTools{taskSvc: testTaskHandlers(s).taskSvc}
	}
	call := func(t *testing.T, c *mcpTools, display string) mcp.ToolResult[mcp.TextOutput] {
		return c.handleTasksShowOnGlasses(localOperatorContext(t.Context()), &mcp.ToolRequest[struct{}]{Params: mcp.RequestParams{Meta: *glassesRequestMeta(t, display)}})
	}
	t.Run("Halo gets a card in the circle with a dot per state", func(t *testing.T) {
		t.Parallel()
		res := call(t, newTools(t, task.StateRunning, task.StateAsking), haloDisplayJSON)
		if res.IsError || res.Structured != (mcp.TextOutput{Result: "The glasses show all 2 tasks."}) {
			t.Fatalf("result = %+v", res)
		}
		if len(res.Content) != 1 {
			t.Fatalf("content = %+v, want one glasses block", res.Content)
		}
		block := res.Content[0]
		if block.Type != mcp.ContentTypeImage || block.MimeType != "image/png" || !slices.Equal(block.Annotations.Audience, []mcp.Role{mcp.RoleUser}) {
			t.Fatalf("block = %s %s %v, want a PNG for the user alone", block.Type, block.MimeType, block.Annotations.Audience)
		}
		data, err := base64.StdEncoding.DecodeString(block.Data)
		if err != nil {
			t.Fatal(err)
		}
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		if img.Bounds() != image.Rect(0, 0, 256, 256) {
			t.Fatalf("bounds = %v, want Halo's 256x256", img.Bounds())
		}
		var white, green, amber int
		for y := range 256 {
			for x := range 256 {
				r, g, b, _ := img.At(x, y).RGBA()
				r, g, b = r>>8, g>>8, b>>8
				if r+g+b == 0 {
					continue
				}
				if dx, dy := 2*x+1-256, 2*y+1-256; dx*dx+dy*dy > 256*256 {
					t.Fatalf("(%d, %d) is lit outside Halo's circle", x, y)
				}
				switch {
				case r > 200 && g > 200 && b > 200:
					white++
				case g > 2*r && g > 2*b:
					green++
				case r > g && g > 2*b && r > 200:
					amber++
				}
			}
		}
		if white == 0 || green == 0 || amber == 0 {
			t.Fatalf("white text %d, green running dot %d, amber asking dot %d pixels; want each", white, green, amber)
		}
	})
	t.Run("Even G2 gets text, a line per task", func(t *testing.T) {
		t.Parallel()
		res := call(t, newTools(t, task.StateRunning, task.StateStopped), g2DisplayJSON)
		want := mcp.GlassesText("1 running: Fix the flaky login test\n2 stopped: Add dark mode")
		if res.IsError || len(res.Content) != 1 || res.Content[0].Text != want.Text || !slices.Equal(res.Content[0].Annotations.Audience, want.Annotations.Audience) {
			t.Fatalf("result = %+v, want %+v", res, want)
		}
	})
	t.Run("a text card holds the tasks that fit Even G2's rows", func(t *testing.T) {
		t.Parallel()
		states := slices.Repeat([]task.State{task.StateRunning}, 20)
		res := call(t, newTools(t, states...), g2DisplayJSON)
		var shown int
		if _, err := fmt.Sscanf(fmt.Sprint(res.Structured), "{The glasses show tasks 1 to %d of 20.}", &shown); err != nil || res.IsError || len(res.Content) != 1 {
			t.Fatalf("result = %+v: %v", res, err)
		}
		if lines := strings.Count(res.Content[0].Text, "\n") + 1; shown < 2 || shown >= 20 || lines != shown {
			t.Fatalf("summary says %d tasks, the card has %d lines; want a page of the rows that fit", shown, lines)
		}
	})
	t.Run("a huge declared display gets a bounded card", func(t *testing.T) {
		t.Parallel()
		res := call(t, newTools(t, task.StateRunning), `{"width":2000000000,"height":1000000000,"shape":"rectangle","colorSpace":"rgb","bitsPerPixel":24,"imageTypes":["image/png"]}`)
		if res.IsError || len(res.Content) != 1 || res.Content[0].Type != mcp.ContentTypeImage {
			t.Fatalf("result = %+v, want an image", res)
		}
		data, err := base64.StdEncoding.DecodeString(res.Content[0].Data)
		if err != nil {
			t.Fatal(err)
		}
		config, err := png.DecodeConfig(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		if config.Width != 1024 || config.Height != 512 {
			t.Fatalf("card is %dx%d, want 1024x512: bounded, with the display's aspect ratio", config.Width, config.Height)
		}
	})
	t.Run("a display too thin for legible rows gets text", func(t *testing.T) {
		t.Parallel()
		res := call(t, newTools(t, task.StateRunning), `{"width":2000000000,"height":10,"shape":"rectangle","colorSpace":"rgb","bitsPerPixel":24,"imageTypes":["image/png"]}`)
		if res.IsError || len(res.Content) != 1 || res.Content[0].Type != mcp.ContentTypeText {
			t.Fatalf("result = %+v, want text", res)
		}
	})
	t.Run("no tasks", func(t *testing.T) {
		t.Parallel()
		res := call(t, newTools(t), haloDisplayJSON)
		if res.IsError || res.Structured != (mcp.TextOutput{Result: "The glasses show that there are no tasks."}) || len(res.Content) != 1 {
			t.Fatalf("result = %+v", res)
		}
	})
	for name, display := range map[string]string{"no glasses": "", "a malformed display": `{"width":0}`} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res := call(t, newTools(t, task.StateRunning), display)
			if !res.IsError || res.Structured != (mcp.ErrorOutput{Error: "No glasses are connected."}) || len(res.Content) != 0 {
				t.Fatalf("result = %+v, want an error", res)
			}
		})
	}
}

func TestTaskShowOnGlasses(t *testing.T) {
	t.Parallel()
	call := func(t *testing.T, s *testRouter, display, task string) mcp.ToolResult[mcp.TextOutput] {
		c := &mcpTools{serverConfig: s.serverHandlers, taskSvc: testTaskHandlers(s).taskSvc}
		return c.handleTaskShowOnGlasses(localOperatorContext(t.Context()), &mcp.ToolRequest[mcpschema.TaskNumberArgs]{
			Params:    mcp.RequestParams{Meta: *glassesRequestMeta(t, display)},
			Arguments: mcpschema.TaskNumberArgs{TaskNumber: mcpschema.TaskReference(task)},
		})
	}
	// running serves one running task without history.
	running := func(t *testing.T) *testRouter {
		s := newTestRouter(t, nil)
		id := ksid.NewID()
		tk := mustNewTask(t, id, agent.Prompt{Text: "Fix the flaky login test"}, harness.Claude)
		taskruntest.SetState(tk, task.StateRunning)
		insertTestTask(s, id, tk)
		return s
	}
	t.Run("Halo gets a card in the circle with the state dot", func(t *testing.T) {
		t.Parallel()
		res := call(t, running(t), haloDisplayJSON, "1")
		if res.IsError || res.Structured != (mcp.TextOutput{Result: "The glasses show the status of task #1."}) || len(res.Content) != 1 {
			t.Fatalf("result = %+v", res)
		}
		block := res.Content[0]
		if block.Type != mcp.ContentTypeImage || !slices.Equal(block.Annotations.Audience, []mcp.Role{mcp.RoleUser}) {
			t.Fatalf("block = %s %v, want an image for the user alone", block.Type, block.Annotations.Audience)
		}
		data, err := base64.StdEncoding.DecodeString(block.Data)
		if err != nil {
			t.Fatal(err)
		}
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		var white, green int
		for y := range 256 {
			for x := range 256 {
				r, g, b, _ := img.At(x, y).RGBA()
				r, g, b = r>>8, g>>8, b>>8
				if r+g+b == 0 {
					continue
				}
				if dx, dy := 2*x+1-256, 2*y+1-256; dx*dx+dy*dy > 256*256 {
					t.Fatalf("(%d, %d) is lit outside Halo's circle", x, y)
				}
				switch {
				case r > 200 && g > 200 && b > 200:
					white++
				case g > 2*r && g > 2*b:
					green++
				}
			}
		}
		if white == 0 || green == 0 {
			t.Fatalf("white text %d, green running dot %d pixels; want each", white, green)
		}
	})
	t.Run("Even G2 gets text ending with the recorded result", func(t *testing.T) {
		t.Parallel()
		logDir := t.TempDir()
		id := ksid.NewID()
		meta := mustJSON(t, logdata.MetaMessage{
			MessageType: "caic_meta", Version: 4, Prompt: "Add dark mode", Harness: string(harness.Claude),
			StartedAt: apidto.FromTime(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)),
		})
		trailer := mustJSON(t, logdata.MetaResultMessage{MessageType: "result", State: "purged", AgentResult: "Dark mode ships behind a toggle."})
		writeLogFile(t, logDir, id.String()+".jsonl", meta, trailer)
		s := newTestRouter(t, map[harness.Name]agent.Backend{
			harness.Claude: &agenttest.FakeBackend{WireFactory: claudecode.New().NewWire},
		})
		if err := loadPurgedTasksForTest(t, s, logDir); err != nil {
			t.Fatal(err)
		}
		res := call(t, s, g2DisplayJSON, id.String())
		if res.IsError || len(res.Content) != 1 || res.Content[0].Type != mcp.ContentTypeText {
			t.Fatalf("result = %+v, want text", res)
		}
		lines := strings.Split(res.Content[0].Text, "\n")
		if !strings.HasPrefix(lines[0], "#1 ") || !strings.HasPrefix(lines[1], "purged · ") || lines[len(lines)-1] != "Result: Dark mode ships behind a toggle." {
			t.Fatalf("card = %q", lines)
		}
	})
	t.Run("error", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct{ name, display, task, want string }{
			{"no glasses", "", "1", "No glasses are connected."},
			{"a malformed display", `{"width":0}`, "1", "No glasses are connected."},
			{"unknown task", g2DisplayJSON, "2", ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				res := call(t, running(t), tc.display, tc.task)
				if !res.IsError || len(res.Content) != 0 || (tc.want != "" && res.Structured != (mcp.ErrorOutput{Error: tc.want})) {
					t.Fatalf("result = %+v, want an error", res)
				}
			})
		}
	})
}

func TestGlassesTaskStatus(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	tk := v2.Task{
		Title:          "Fix login",
		State:          v2.TaskStateAsking,
		StateUpdatedAt: apidto.FromTime(now.Add(-3*time.Minute - 20*time.Second)),
		Repos:          []v2.TaskRepo{{Name: "caic", Branch: "caic-7"}, {Name: "md", Branch: "caic-7"}},
		DiffStat:       v2.DiffStat{{Path: "a.go", LinesAdded: 10, LinesDeleted: 2}, {Path: "b.go", LinesAdded: 5}},
		ForgePR:        42,
		ForgePRState:   v2.ForgePRStateOpen,
		CIStatus:       v2.CIStatusFailure,
		Duration:       2 * 3600,
		CostUSD:        1.5,
		CostKnown:      true,
	}
	s := newGlassesTaskStatus(3, &tk, now)
	s.setMessage(&taskMessage{kind: taskMessageQuestion, text: "Rename the flag?", options: []string{"Yes", "No"}})
	want := strings.Join([]string{
		"#3 Fix login",
		"asking · 3m",
		"caic · caic-7 +1",
		"+15 −2 in 2 files",
		"PR #42 open · CI failure",
		"worked 2h · $1.50",
		"Asks: Rename the flag? (Yes / No)",
	}, "\n")
	// A large card fits every line.
	big, err := newGlassesLayout(pngDisplay(1024, 1024, gomode.DisplayShapeRectangle))
	if err != nil {
		t.Fatal(err)
	}
	if got := s.text(big); got != want {
		t.Fatalf("text = %q, want %q", got, want)
	}
	t.Run("a failure takes the note", func(t *testing.T) {
		t.Parallel()
		failed := v2.Task{Title: "Fix login", State: v2.TaskStateFailed, Error: "container exited"}
		s := newGlassesTaskStatus(0, &failed, now)
		if got := s.text(big); got != "Fix login\nfailed\nError: container exited" {
			t.Fatalf("text = %q", got)
		}
	})
	t.Run("rows", func(t *testing.T) {
		t.Parallel()
		halo, err := newGlassesLayout(pngDisplay(256, 256, gomode.DisplayShapeCircle))
		if err != nil {
			t.Fatal(err)
		}
		long := s
		long.note = strings.Repeat("Rename the flag before the release? ", 10)
		details, note := long.rows(halo)
		if !slices.Equal(details, s.details[:2]) || len(note) != 3 || !strings.HasSuffix(note[2], "…") {
			t.Fatalf("details %q, note %q; want the first two details and the note over half of the 5 rows below the heading", details, note)
		}
		short := s
		short.note = "Done"
		details, note = short.rows(halo)
		if !slices.Equal(details, s.details[:4]) || !slices.Equal(note, []string{"Done"}) {
			t.Fatalf("details %q, note %q; want a short note to leave its rows to details", details, note)
		}
	})
}

// pngDisplay is a display of shape that draws PNG images.
func pngDisplay(width, height int, shape gomode.DisplayShape) *gomode.Display {
	return &gomode.Display{Width: width, Height: height, Shape: shape, ColorSpace: gomode.DisplayColorSpaceRGB, BitsPerPixel: 24, ImageTypes: []string{"image/png"}}
}

func TestGlassesLayout(t *testing.T) {
	t.Parallel()
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		layout := func(t *testing.T, d *gomode.Display) *glassesLayout {
			l, err := newGlassesLayout(d)
			if err != nil || l == nil {
				t.Fatalf("layout = %v, %v; want an image card", l, err)
			}
			if l.rows*l.row > l.area.Dy() || (l.rows+1)*l.row <= l.area.Dy() {
				t.Fatalf("%d rows of %d px in %d px; want as many rows as fit", l.rows, l.row, l.area.Dy())
			}
			return l
		}
		halo := layout(t, pngDisplay(256, 256, gomode.DisplayShapeCircle))
		if halo.rows != 6 {
			t.Fatalf("Halo rows = %d, want 6 rows of Go Mode's 24 px text in the inscribed square", halo.rows)
		}
		vga := layout(t, pngDisplay(640, 480, gomode.DisplayShapeRectangle))
		if vga.row <= halo.row || vga.rows <= halo.rows {
			t.Fatalf("640x480 has %d rows of %d px; want larger text and more rows than Halo's %d of %d px", vga.rows, vga.row, halo.rows, halo.row)
		}
		hd := layout(t, pngDisplay(1920, 1080, gomode.DisplayShapeRectangle))
		if hd.width != 1024 || hd.height != 576 {
			t.Fatalf("1920x1080 card is %dx%d, want 1024x576", hd.width, hd.height)
		}
	})
	t.Run("declared text size", func(t *testing.T) {
		t.Parallel()
		sized := func(t *testing.T, side, textSize int) *glassesLayout {
			d := pngDisplay(side, side, gomode.DisplayShapeRectangle)
			d.TextSize = textSize
			l, err := newGlassesLayout(d)
			if err != nil {
				t.Fatal(err)
			}
			return l
		}
		small, large := sized(t, 640, 20), sized(t, 640, 40)
		if large.row <= small.row || large.rows >= small.rows {
			t.Fatalf("40 px text has %d rows of %d px, 20 px text %d rows of %d px; want taller, fewer rows", large.rows, large.row, small.rows, small.row)
		}
		// A 2048 px display draws a 1024 px card, so its 64 px text halves too.
		if shrunk, same := sized(t, 2048, 64), sized(t, 1024, 32); shrunk.row != same.row || shrunk.rows != same.rows {
			t.Fatalf("2048 px display at 64 px text has %d rows of %d px; want the 1024 px card's %d rows of %d px", shrunk.rows, shrunk.row, same.rows, same.row)
		}
	})
	t.Run("text", func(t *testing.T) {
		t.Parallel()
		for name, d := range map[string]*gomode.Display{
			"no PNG":                  {Width: 576, Height: 288, Shape: gomode.DisplayShapeRectangle, ColorSpace: gomode.DisplayColorSpaceLuminance, BitsPerPixel: 4},
			"fewer rows than minimum": pngDisplay(64, 64, gomode.DisplayShapeCircle),
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				if l, err := newGlassesLayout(d); err != nil || l.images || l.rows < 1 {
					t.Fatalf("layout = %+v, %v; want text of at least one row", l, err)
				}
			})
		}
	})
	t.Run("colours follow the colour space and bit depth", func(t *testing.T) {
		t.Parallel()
		white := color.RGBA{R: 0xff, G: 0xff, B: 0xff, A: 0xff}
		layout := func(t *testing.T, d *gomode.Display) *glassesLayout {
			l, err := newGlassesLayout(d)
			if err != nil {
				t.Fatal(err)
			}
			return l
		}
		mono := pngDisplay(256, 256, gomode.DisplayShapeCircle)
		mono.ColorSpace, mono.BitsPerPixel = gomode.DisplayColorSpaceLuminance, 1
		if l := layout(t, mono); l.markColour(v2.TaskStateStopped) != white || l.dim != image.White {
			t.Fatalf("1-bit mark %v, dim %v; want white, which quantization keeps", l.markColour(v2.TaskStateStopped), l.dim)
		}
		g2 := pngDisplay(640, 480, gomode.DisplayShapeRectangle)
		g2.ColorSpace, g2.BitsPerPixel = gomode.DisplayColorSpaceLuminance, 4
		l := layout(t, g2)
		asking, failed := l.markColour(v2.TaskStateAsking), l.markColour(v2.TaskStateFailed)
		running, stopped := l.markColour(v2.TaskStateRunning), l.markColour(v2.TaskStateStopped)
		if asking != white || failed != white || running.G >= white.G || stopped.G >= running.G || l.dim == image.White {
			t.Fatalf("grey marks asking %v, failed %v, running %v, stopped %v, dim %v; want urgency as falling brightness and dim details", asking, failed, running, stopped, l.dim)
		}
		if halo := layout(t, pngDisplay(256, 256, gomode.DisplayShapeCircle)); halo.markColour(v2.TaskStateFailed) == halo.markColour(v2.TaskStateRunning) || halo.dim == image.White {
			t.Fatal("a colour display lost its state colours or dim details")
		}
	})
}

func TestDrawGlassesMark(t *testing.T) {
	t.Parallel()
	const side = 20
	// lit reports which of the centre, the top centre, and the top-left
	// corner, outside the inscribed circle, the mark lights in a side by side
	// square.
	lit := func(a taskAttention) (centre, top, corner bool) {
		img := image.NewRGBA(image.Rect(0, 0, side, side))
		drawGlassesMark(img, img.Bounds(), a, color.RGBA{R: 0xff, G: 0xff, B: 0xff, A: 0xff})
		on := func(x, y int) bool { return img.RGBAAt(x, y).A != 0 }
		return on(side/2, side/2), on(side/2, 0), on(2, 2)
	}
	for _, tc := range []struct {
		name                string
		attention           taskAttention
		centre, top, corner bool
	}{
		{"dot", taskAttentionInput, true, true, false},
		{"ring", taskAttentionWorking, false, true, false},
		{"cross", taskAttentionFailed, true, false, true},
		{"bar", taskAttentionStopped, true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if centre, top, corner := lit(tc.attention); centre != tc.centre || top != tc.top || corner != tc.corner {
				t.Fatalf("lit centre %t, top %t, corner %t; want %t, %t, %t", centre, top, corner, tc.centre, tc.top, tc.corner)
			}
		})
	}
}

func TestGlassesTaskPage(t *testing.T) {
	t.Parallel()
	keys := make([]mcpTaskKey, 9)
	page := func(t *testing.T, start int) glassesTaskPage {
		p, err := newGlassesTaskPage(pngDisplay(256, 256, gomode.DisplayShapeCircle), keys, mcpschema.TaskGlassesCursor{Start: start}, []gomode.Input{gomode.InputUp, gomode.InputDown})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	t.Run("step", func(t *testing.T) {
		t.Parallel()
		if p := page(t, 0); p.shown() != 6 || p.step(gomode.InputDown) != 6 || p.step(gomode.InputUp) != 0 {
			t.Fatalf("first page shows %d, steps down %d, up %d; want a page per 6 Halo rows", p.shown(), p.step(gomode.InputDown), p.step(gomode.InputUp))
		}
		// A page reached with another display's page size goes back to the
		// first task.
		if p := page(t, 4); p.shown() != 5 || p.step(gomode.InputUp) != -4 || p.step(gomode.InputDown) != 0 {
			t.Fatalf("page at 4 shows %d, steps up %d, down %d", p.shown(), p.step(gomode.InputUp), p.step(gomode.InputDown))
		}
	})
}

// TestGlassesScreenshots draws the task list and status cards on Halo and on
// Even G2 with Faceclaw and stock firmware, through the production card
// path, into CAIC_GLASSES_SCREENSHOTS, or into a temporary directory when it
// is unset. make screenshots-update runs it twice, requires equal bytes, and
// publishes e2e/screenshots/glasses.
//
// Halo shows the card as caic sends it. Even G2 shows the panel as Go Mode
// drives it: each pixel's BT.601 luma rounded to one of 16 grey levels
// (EvenG2Glasses.kt), each level a step from black to G2 green. Stock firmware
// takes text, which the firmware lays out in its own font; the capture
// draws it at the 20 px size Go Mode uses for it, in caic's font, wrapped at
// the panel's width. GlassesAnimationCaptureTest.kt in Go Mode draws its own
// glasses captures the same way.
func TestGlassesScreenshots(t *testing.T) {
	t.Parallel()
	dir := os.Getenv("CAIC_GLASSES_SCREENSHOTS")
	if dir == "" {
		dir = t.TempDir()
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	tk := v2.Task{
		Title: "Fix the flaky login test", State: v2.TaskStateAsking, StateUpdatedAt: apidto.FromTime(now.Add(-3 * time.Minute)),
		Repos:    []v2.TaskRepo{{Name: "caic", Branch: "fix-login"}},
		DiffStat: v2.DiffStat{{Path: "login_test.go", LinesAdded: 120, LinesDeleted: 34}},
		ForgePR:  412, ForgePRState: v2.ForgePRStateOpen, CIStatus: v2.CIStatusFailure,
		Duration: 760, CostUSD: 1.23, CostKnown: true,
	}
	status := newGlassesTaskStatus(3, &tk, now)
	status.setMessage(&taskMessage{kind: taskMessageQuestion, text: "Should I retry the login test with a longer timeout or mark it as flaky?", options: []string{"Retry", "Mark flaky"}})
	entries := []struct {
		title string
		state v2.TaskState
	}{
		{"Fix the flaky login test", v2.TaskStateAsking}, {"Add dark mode", v2.TaskStateRunning},
		{"Speed up the CI cache", v2.TaskStateFailed}, {"Rename config keys", v2.TaskStateWaiting},
		{"Glasses status card", v2.TaskStateRunning}, {"Bump dependencies", v2.TaskStateStopped},
		{"Repack repositories nightly", v2.TaskStateRunning}, {"Trim task logs", v2.TaskStateHasPlan},
		{"Document the voice gateway", v2.TaskStateCrashed}, {"Fix the e2e flake", v2.TaskStateRunning},
		{"Audit OAuth grants", v2.TaskStateWaiting}, {"Shrink the bundle", v2.TaskStateRunning},
		{"Cache model inventories", v2.TaskStatePending}, {"Retire the v1 cache", v2.TaskStatePurged},
	}
	tasks := make([]mcpschema.TaskSummary, len(entries))
	for i, e := range entries {
		tasks[i] = mcpschema.TaskSummary{TaskNumber: i + 1, Title: e.title, State: mcpschema.TaskState(e.state)}
	}
	// The displays as the Go Mode Android client declares them.
	halo := pngDisplay(256, 256, gomode.DisplayShapeCircle)
	halo.BitsPerPixel, halo.TextSize = 4, 24
	faceclaw := &gomode.Display{Width: 640, Height: 480, Shape: gomode.DisplayShapeRectangle, ColorSpace: gomode.DisplayColorSpaceLuminance, BitsPerPixel: 4, ImageTypes: []string{"image/png"}, TextSize: 30}
	stock := &gomode.Display{Width: 576, Height: 288, Shape: gomode.DisplayShapeRectangle, ColorSpace: gomode.DisplayColorSpaceLuminance, BitsPerPixel: 4, TextSize: 20}
	for _, sc := range []struct {
		name    string
		display *gomode.Display
		g2      bool
	}{{"halo", halo, false}, {"g2-faceclaw", faceclaw, true}, {"g2-stock", stock, true}} {
		page, err := newGlassesTaskPage(sc.display, make([]mcpTaskKey, len(tasks)), mcpschema.TaskGlassesCursor{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		list, err := page.card(tasks[:page.shown()])
		if err != nil {
			t.Fatal(err)
		}
		card, err := status.card(sc.display)
		if err != nil {
			t.Fatal(err)
		}
		for name, block := range map[string]mcp.ContentBlock{sc.name + "-list.png": list, sc.name + "-status.png": card} {
			img := glassesScreenshot(t, sc.display, &block)
			if sc.g2 {
				img = g2Panel(img)
			}
			f, err := root.Create(name)
			if err != nil {
				t.Fatal(err)
			}
			if err := png.Encode(f, img); err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// glassesScreenshot is block on d: its image, or its text in white at d's
// declared text size, wrapped at d's width.
func glassesScreenshot(t *testing.T, d *gomode.Display, block *mcp.ContentBlock) image.Image {
	if block.Type == mcp.ContentTypeImage {
		data, err := base64.StdEncoding.DecodeString(block.Data)
		if err != nil {
			t.Fatal(err)
		}
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		return img
	}
	f, err := glassesFont()
	if err != nil {
		t.Fatal(err)
	}
	face, err := opentype.NewFace(f, &opentype.FaceOptions{Size: float64(d.TextSize), DPI: 72, Hinting: font.HintingFull})
	if err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, d.Width, d.Height))
	draw.Draw(img, img.Bounds(), image.Black, image.Point{}, draw.Src)
	m := face.Metrics()
	y := m.Ascent.Ceil()
	for paragraph := range strings.SplitSeq(block.Text, "\n") {
		for _, line := range wrapGlassesText(face, paragraph, d.Width, d.Height/m.Height.Ceil()) {
			if y > d.Height {
				return img
			}
			(&font.Drawer{Dst: img, Src: image.White, Face: face, Dot: fixed.P(0, y)}).DrawString(line)
			y += m.Height.Ceil()
		}
	}
	return img
}

// g2Panel is img as the Even G2 lenses show it: each pixel's BT.601 luma
// rounded to one of 16 grey levels, each level a step from black to the
// green that Go Mode's captures give the lenses at full level.
func g2Panel(img image.Image) *image.RGBA {
	const top = 15
	b := img.Bounds()
	out := image.NewRGBA(b)
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl, _ := img.At(x, y).RGBA()
			luma := 299*(r>>8) + 587*(g>>8) + 114*(bl>>8)
			level := (luma*top + 1000*255/2) / (1000 * 255)
			//nolint:gosec // level is at most top, so each channel is at most its full-level value.
			out.SetRGBA(x, y, color.RGBA{R: uint8(0x33 * level / top), G: uint8(0xff * level / top), B: uint8(0x66 * level / top), A: 0xff})
		}
	}
	return out
}

func TestWrapGlassesText(t *testing.T) {
	t.Parallel()
	c, err := newGlassesLayout(pngDisplay(576, 288, gomode.DisplayShapeRectangle))
	if err != nil {
		t.Fatal(err)
	}
	width := c.area.Dx()
	t.Run("short text stays on one line", func(t *testing.T) {
		t.Parallel()
		if got := wrapGlassesText(c.face, "  all  good ", width, 3); !slices.Equal(got, []string{"all good"}) {
			t.Fatalf("lines = %q", got)
		}
	})
	t.Run("long text fills the rows and ends with an ellipsis", func(t *testing.T) {
		t.Parallel()
		text := strings.Repeat("word ", 200) + strings.Repeat("x", 300)
		got := wrapGlassesText(c.face, text, width, 3)
		if len(got) != 3 || !strings.HasSuffix(got[2], "…") {
			t.Fatalf("lines = %q", got)
		}
		for _, line := range got {
			if w := font.MeasureString(c.face, line).Round(); w > width {
				t.Fatalf("line %q is %d pixels wide, more than %d", line, w, width)
			}
		}
	})
	t.Run("a word wider than a line breaks at a rune", func(t *testing.T) {
		t.Parallel()
		word := strings.Repeat("é", 300)
		got := wrapGlassesText(c.face, word, width, 10)
		if len(got) < 2 || strings.Join(got, "") != word {
			t.Fatalf("lines = %q, want the word split whole", got)
		}
	})
}

type glassesRPCResponse struct {
	Result jsontext.Value    `json:"result"`
	Error  *mcp.JSONRPCError `json:"error"`
}

func TestTasksGlassesInput(t *testing.T) {
	t.Parallel()
	store := openTestAuthStore(t)
	accounts := map[string]*auth.User{}
	for _, name := range []string{"reader", "other", "stale-reader"} {
		u, err := store.UpsertUser(&auth.User{Provider: auth.ProviderGitHub, ProviderID: name})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SetRole(u.ID, auth.RoleAdmin); err != nil {
			t.Fatal(err)
		}
		u, _ = store.ActiveUser(u.ID)
		accounts[name] = &u
	}
	s := newTestRouterWithAuthHost(t, store, "", nil)
	endpoint := s.mcpHandlers.endpointRoutes()
	for i := 1; i <= 9; i++ {
		id := ksid.NewID()
		tk := mustNewTask(t, id, agent.Prompt{Text: fmt.Sprintf("Task %d", i)}, harness.Claude)
		taskruntest.SetState(tk, task.StateRunning)
		insertTestTask(s, id, tk)
	}
	// The seeded legacy tasks are visible to both readers. Each follow-up
	// request must still have task-read scope and use its own visible ordering.
	reader := func(ctx context.Context, name string, scopes ...string) context.Context {
		return newMCPPrincipalContext(auth.NewContext(ctx, accounts[name]), &mcpPrincipal{Remote: true, Scopes: scopes})
	}
	ctx := reader(t.Context(), "reader", mcpScopeTasksRead)
	meta := func(display string, inputs string) mcp.RequestMeta {
		ext := map[string]jsontext.Value{gomode.DisplayExtension: jsontext.Value(display)}
		if inputs != "" {
			ext[gomode.InputExtension] = jsontext.Value(inputs)
		}
		return mcp.RequestMeta{
			ProtocolVersion:    mcp.ProtocolVersion,
			ClientInfo:         mcp.Implementation{Name: "glasses-test", Version: "1"},
			ClientCapabilities: mcp.ClientCapabilities{Extensions: ext},
		}
	}
	post := func(t *testing.T, ctx context.Context, method mcp.Method, name string, params any) glassesRPCResponse {
		b, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(mcp.JSONRPCRequest{JSONRPC: "2.0", ID: jsontext.Value(`1`), Method: method, Params: b})
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/caic/v1/mcp", bytes.NewReader(body))
		r.Header.Set("Mcp-Protocol-Version", mcp.ProtocolVersion)
		r.Header.Set("Mcp-Method", string(method))
		if name != "" {
			r.Header.Set("Mcp-Name", name)
		}
		w := httptest.NewRecorder()
		endpoint.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("%s HTTP status = %d: %s", method, w.Code, w.Body.String())
		}
		var response glassesRPCResponse
		if err := json.UnmarshalRead(w.Body, &response); err != nil {
			t.Fatal(err)
		}
		return response
	}
	result := func(t *testing.T, response glassesRPCResponse, out any) {
		if response.Error != nil {
			t.Fatalf("JSON-RPC error: %+v", response.Error)
		}
		if err := json.Unmarshal(response.Result, out); err != nil {
			t.Fatal(err)
		}
	}
	show := func(t *testing.T, ctx context.Context, m *mcp.RequestMeta) mcp.InputResult {
		const tool = "tasks_show_on_glasses"
		var out mcp.InputResult
		result(t, post(t, ctx, mcp.MethodToolsCall, tool, &mcp.ToolsCallParams{
			Name: tool,
			Meta: *m,
		}), &out)
		return out
	}
	target := func(t *testing.T, out *mcp.InputResult, inputs ...gomode.Input) string {
		v, ok := out.Meta[gomode.InputExtension]
		if len(inputs) == 0 {
			if ok {
				t.Fatalf("unexpected navigation target: %+v", v)
			}
			return ""
		}
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		var next gomode.InputTarget
		if err := json.Unmarshal(b, &next); err != nil {
			t.Fatal(err)
		}
		if err := next.Validate(); err != nil || !slices.Equal(next.Inputs, inputs) {
			t.Fatalf("target inputs = %v, want %v with a valid target: %v", next.Inputs, inputs, err)
		}
		return next.Handle
	}
	const allInputs = `{"inputs":["yes","no","up","down"]}`
	g2 := meta(g2DisplayJSON, allInputs)
	g2Call := g2
	g2Call.Session = "conversation"
	var discover mcp.ServerDiscoverResult
	result(t, post(t, ctx, mcp.MethodServerDiscover, "", &mcp.RequestParams{Meta: g2Call}), &discover)
	if !bytes.Equal(discover.Capabilities.Extensions[gomode.InputExtension], []byte(`{}`)) {
		t.Fatalf("server/discover extensions = %v", discover.Capabilities.Extensions)
	}
	first := show(t, ctx, &g2Call)
	firstHandle := target(t, &first, gomode.InputYes)
	advance := mcp.InputParams{Meta: g2Call, Handle: firstHandle, Input: gomode.InputYes, Source: gomode.InputSourceHead}
	var last mcp.InputResult
	result(t, post(t, ctx, mcp.MethodInput, "", &advance), &last)
	if last.ResultType != mcp.ResultTypeComplete || len(last.Content) != 1 || last.Content[0].Text != "9 running: Task 9" || !slices.Equal(last.Content[0].Annotations.Audience, []mcp.Role{mcp.RoleUser}) {
		t.Fatalf("last page = %+v, want user-only task nine", last)
	}
	back := mcp.InputParams{Meta: g2, Handle: target(t, &last, gomode.InputNo), Input: gomode.InputNo}
	var again mcp.InputResult
	result(t, post(t, ctx, mcp.MethodInput, "", &back), &again)
	if len(again.Content) != 1 || again.Content[0].Text != strings.Join([]string{
		"1 running: Task 1", "2 running: Task 2", "3 running: Task 3", "4 running: Task 4",
		"5 running: Task 5", "6 running: Task 6", "7 running: Task 7", "8 running: Task 8",
	}, "\n") {
		t.Fatalf("first page again = %+v", again.Content)
	}
	target(t, &again, gomode.InputYes)
	registry, ok := s.mcpHandlers.protocol.Registry.(*mcpRegistry)
	if !ok {
		t.Fatalf("registry type = %T", s.mcpHandlers.protocol.Registry)
	}
	events := registry.mcpTools.audit.snapshot()
	if len(events) == 0 {
		t.Fatal("missing navigation audit event")
	}
	event := &events[len(events)-1]
	if event.Operation != "com.fghbuild.gomode/input" || event.Name != "tasks_show_on_glasses" || event.Status != "ok" || event.Decision != "allow" || event.UserID != accounts["reader"].ID || event.Args != "" {
		t.Fatalf("unexpected navigation audit event: %+v", event)
	}

	t.Run("capabilities and card format", func(t *testing.T) {
		t.Parallel()
		legacy := meta(g2DisplayJSON, "")
		out := show(t, ctx, &legacy)
		target(t, &out)
		if got := out.Content[len(out.Content)-1].Text; got != again.Content[0].Text {
			t.Fatalf("legacy card = %q", got)
		}
		stock := meta(g2DisplayJSON, `{"inputs":["yes","up","down","future"]}`)
		out = show(t, ctx, &stock)
		p := mcp.InputParams{Meta: stock, Handle: target(t, &out, gomode.InputYes), Input: gomode.InputYes}
		var next mcp.InputResult
		result(t, post(t, ctx, mcp.MethodInput, "", &p), &next)
		target(t, &next)

		imageDisplay := meta(haloDisplayJSON, `{"inputs":["up","down"]}`)
		out = show(t, ctx, &imageDisplay)
		p = mcp.InputParams{Meta: imageDisplay, Handle: target(t, &out, gomode.InputDown), Input: gomode.InputDown, Source: gomode.InputSourceTemple, Side: gomode.InputSideLeft}
		next = mcp.InputResult{}
		result(t, post(t, ctx, mcp.MethodInput, "", &p), &next)
		target(t, &next, gomode.InputUp)
		if len(next.Content) != 1 || next.Content[0].Type != mcp.ContentTypeImage || next.Content[0].Data == out.Content[len(out.Content)-1].Data {
			t.Fatal("swipe did not advance to another image card")
		}
	})

	t.Run("handle and authorization", func(t *testing.T) {
		t.Parallel()
		revision, _, _ := strings.Cut(firstHandle, ".")
		noOnly := meta(g2DisplayJSON, `{"inputs":["no"]}`)
		for _, tc := range []struct {
			name   string
			ctx    context.Context
			meta   *mcp.RequestMeta
			input  gomode.Input
			handle string
		}{
			{name: "text swipe", ctx: ctx, meta: &g2, input: gomode.InputDown, handle: firstHandle},
			{name: "input no longer declared", ctx: ctx, meta: &noOnly, input: gomode.InputYes, handle: firstHandle},
			{name: "malformed cursor", ctx: ctx, meta: &g2, input: gomode.InputYes, handle: "invalid"},
			{name: "negative offset", ctx: ctx, meta: &g2, input: gomode.InputYes, handle: revision + ".-8"},
			{name: "offset past end", ctx: ctx, meta: &g2, input: gomode.InputNo, handle: revision + ".16"},
			{name: "advance past last page", ctx: ctx, meta: &g2, input: gomode.InputYes, handle: back.Handle},
			{name: "missing task read scope", ctx: reader(t.Context(), "reader"), meta: &g2, input: gomode.InputYes, handle: firstHandle},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				p := mcp.InputParams{Meta: *tc.meta, Handle: tc.handle, Input: tc.input}
				r := post(t, tc.ctx, mcp.MethodInput, "", &p)
				if r.Error == nil || r.Error.Code != mcp.InvalidParamsCode || len(r.Result) != 0 {
					t.Fatalf("invalid continuation returned %+v", r)
				}
			})
		}
	})
	t.Run("cursor accepted for same visible tasks", func(t *testing.T) {
		t.Parallel()
		var out mcp.InputResult
		result(t, post(t, reader(t.Context(), "other", mcpScopeTasksRead), mcp.MethodInput, "", &advance), &out)
		if len(out.Content) != 1 || out.Content[0].Text != "9 running: Task 9" {
			t.Fatalf("other reader's page = %+v", out.Content)
		}
	})

	t.Run("stale task order", func(t *testing.T) {
		t.Parallel()
		const user = "stale-reader"
		owner := reader(t.Context(), user, mcpScopeTasksRead)
		before := show(t, owner, &g2Call)
		p := mcp.InputParams{Meta: g2, Handle: target(t, &before, gomode.InputYes), Input: gomode.InputYes}
		id := ksid.NewID()
		tk := mustNewTask(t, id, agent.Prompt{Text: "Another task"}, harness.Claude)
		tk.OwnerID = accounts[user].ID
		insertTestTask(s, id, tk)
		var out mcp.InputResult
		result(t, post(t, owner, mcp.MethodInput, "", &p), &out)
		target(t, &out)
		if len(out.Content) != 1 || out.Content[0].Text != "Task list changed. Ask to see it again." {
			t.Fatalf("stale result = %+v", out)
		}
		after := show(t, owner, &g2Call)
		p.Handle = target(t, &after, gomode.InputYes)
		out = mcp.InputResult{}
		result(t, post(t, reader(t.Context(), "reader", mcpScopeTasksRead), mcp.MethodInput, "", &p), &out)
		target(t, &out)
		if len(out.Content) != 1 || out.Content[0].Text != "Task list changed. Ask to see it again." {
			t.Fatalf("cursor for a different visible list returned %+v", out)
		}
	})
}
