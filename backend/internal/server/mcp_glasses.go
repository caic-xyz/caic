// Draws glasses cards: task list pages with page navigation, and one task's status overview.

package server

import (
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gomodedev/gomode"
	"github.com/gomodedev/gomode/mcp"
	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"

	v1 "github.com/caic-xyz/caic/backend/internal/server/api/v1"
	"github.com/caic-xyz/caic/backend/internal/server/mcpschema"
)

// glassesTextTaskLimit bounds the tasks on one text card. The client lays text
// out and pages it, so the display does not set this bound.
const glassesTextTaskLimit = 8

// glassesMinRows is the fewest rows of an image card: a heading, a detail, and
// a note. A display that fits fewer gets text.
const glassesMinRows = 3

// The text size of an image card is the card's shorter side over
// glassesTextDivisor, but no smaller than glassesMinTextPx, and a rectangle's
// margin is glassesMarginScale times the text size. Go Mode sizes its own
// glasses images so (android/gomode/.../glasses/GlassesImageLayout.kt), so
// caic's cards read alike on one display.
const (
	glassesTextDivisor = 16
	glassesMinTextPx   = 24
	glassesMarginScale = 0.8
)

// glassesTools lists the tools that draw on glasses; they are listed only
// while the request declares a display.
var glassesTools = []string{"task_show_on_glasses", "tasks_show_on_glasses"}

// glassesNoteMaxRunes bounds the note of a status card sent as text.
const glassesNoteMaxRunes = 600

// glassesMaxSide bounds each side of a card in pixels. The client declares the
// display size, and gomode.Display.Validate bounds it only below, so a card
// drawn at the declared size could take any amount of memory. Every glasses
// display is smaller, and the client centres a smaller card.
const glassesMaxSide = 1024

// glassesTaskPage holds one request's visible order and display layout.
type glassesTaskPage struct {
	cursor  mcpschema.TaskGlassesCursor
	keys    []mcpTaskKey
	inputs  []gomode.Input
	display *gomode.Display
	layout  *glassesLayout // Nil for text cards.
	// limit is the number of tasks on a page: a row each on an image card.
	limit int
}

func newGlassesTaskPage(d *gomode.Display, keys []mcpTaskKey, cursor mcpschema.TaskGlassesCursor, inputs []gomode.Input) (glassesTaskPage, error) {
	l, err := newGlassesLayout(d)
	if err != nil {
		return glassesTaskPage{}, err
	}
	p := glassesTaskPage{cursor: cursor, keys: keys, inputs: inputs, display: d, layout: l, limit: glassesTextTaskLimit}
	if l != nil {
		p.limit = l.rows
	}
	return p, nil
}

// shown is the number of tasks the page shows.
func (p *glassesTaskPage) shown() int {
	return min(len(p.keys)-p.cursor.Start, p.limit)
}

func (p *glassesTaskPage) target() mcp.MetaObject {
	var inputs []gomode.Input
	for _, in := range []gomode.Input{gomode.InputDown, gomode.InputNo, gomode.InputUp, gomode.InputYes} {
		if p.step(in) != 0 {
			inputs = append(inputs, in)
		}
	}
	if len(inputs) == 0 {
		return nil
	}
	return mcp.MetaObject{gomode.InputExtension: gomode.InputTarget{
		Handle: p.cursor.Handle(), Inputs: inputs,
	}}
}

// step returns the page movement permitted by the display, declared inputs,
// and list bounds. Text swipes stay available for local scroll.
func (p *glassesTaskPage) step(in gomode.Input) int {
	if !slices.Contains(p.inputs, in) || (p.layout == nil && (in == gomode.InputUp || in == gomode.InputDown)) {
		return 0
	}
	switch in {
	case gomode.InputDown, gomode.InputYes:
		if len(p.keys)-p.cursor.Start > p.limit {
			return p.limit
		}
	case gomode.InputNo, gomode.InputUp:
		// The previous page starts at the first task when the page size
		// changed since the first page, as when another display connected.
		if p.cursor.Start > 0 {
			return -min(p.cursor.Start, p.limit)
		}
	}
	return 0
}

// card draws an image where the display fits legible PNG rows, or text that
// the client lays out and pages.
func (p *glassesTaskPage) card(tasks []mcpschema.TaskSummary) (mcp.ContentBlock, error) {
	if p.layout == nil {
		return mcp.GlassesText(glassesTasksText(tasks)), nil
	}
	return mcp.GlassesImage(p.display, p.layout.drawTasks(tasks))
}

// glassesFont parses the Go font that the card draws with, once.
var glassesFont = sync.OnceValues(func() (*opentype.Font, error) { return opentype.Parse(goregular.TTF) })

// glassesTasksText is one line per task: its number, its state, and its title.
func glassesTasksText(tasks []mcpschema.TaskSummary) string {
	if len(tasks) == 0 {
		return "No tasks"
	}
	lines := make([]string, len(tasks))
	for i := range tasks {
		lines[i] = fmt.Sprintf("%d %s: %s", tasks[i].TaskNumber, tasks[i].State, tasks[i].Title)
	}
	return strings.Join(lines, "\n")
}

// glassesTasksSummary tells the model which of the total tasks the glasses
// show, the first shown in tasks_list order.
func glassesTasksSummary(shown, total int) string {
	switch {
	case total == 0:
		return "The glasses show that there are no tasks."
	case shown == total:
		return fmt.Sprintf("The glasses show all %d tasks.", total)
	default:
		return fmt.Sprintf("The glasses show tasks 1 to %d of %d.", shown, total)
	}
}

// glassesCardSize is the size of d, scaled down to at most glassesMaxSide
// pixels a side with its aspect ratio kept.
func glassesCardSize(d *gomode.Display) (width, height int) {
	longest := max(d.Width, d.Height)
	if longest <= glassesMaxSide {
		return d.Width, d.Height
	}
	scale := float64(glassesMaxSide) / float64(longest)
	return max(1, int(float64(d.Width)*scale)), max(1, int(float64(d.Height)*scale))
}

// glassesTaskStatus is the overview of one task that a status card shows.
type glassesTaskStatus struct {
	heading string
	state   v1.TaskState
	// details are short lines below the heading, each cut to its row.
	details []string
	// note is the task's failure, question, result, or last message, which
	// wraps over the rows left.
	note string
}

// newGlassesTaskStatus summarizes t, task number num or 0 when it has none,
// at now. The note holds the task's failure; [glassesTaskStatus.setMessage]
// sets it otherwise.
func newGlassesTaskStatus(num int, t *v1.Task, now time.Time) glassesTaskStatus {
	s := glassesTaskStatus{heading: t.Title, state: t.State}
	if num > 0 {
		s.heading = fmt.Sprintf("#%d %s", num, t.Title)
	}
	state := string(t.State)
	if !t.StateUpdatedAt.IsZero() {
		state += " · " + glassesDuration(now.Sub(t.StateUpdatedAt.AsTime()))
	}
	s.details = append(s.details, state)
	if len(t.Repos) > 0 {
		r := t.Repos[0]
		line := r.Name
		if r.Branch != "" {
			line += " · " + r.Branch
		}
		if more := len(t.Repos) - 1; more > 0 {
			line += fmt.Sprintf(" +%d", more)
		}
		s.details = append(s.details, line)
	}
	if len(t.DiffStat) > 0 {
		added, deleted := 0, 0
		for i := range t.DiffStat {
			added += t.DiffStat[i].LinesAdded
			deleted += t.DiffStat[i].LinesDeleted
		}
		files := "files"
		if len(t.DiffStat) == 1 {
			files = "file"
		}
		s.details = append(s.details, fmt.Sprintf("+%d −%d in %d %s", added, deleted, len(t.DiffStat), files))
	}
	var forge []string
	if t.ForgePR != 0 {
		pr := fmt.Sprintf("PR #%d", t.ForgePR)
		if t.ForgePRState != "" {
			pr += " " + string(t.ForgePRState)
		}
		forge = append(forge, pr)
	}
	if t.CIStatus != "" {
		forge = append(forge, "CI "+string(t.CIStatus))
	}
	if len(forge) > 0 {
		s.details = append(s.details, strings.Join(forge, " · "))
	}
	if t.Duration > 0 {
		work := "worked " + glassesDuration(time.Duration(t.Duration*float64(time.Second)))
		if t.CostKnown {
			work += " · " + formatUSD(t.CostUSD)
		}
		s.details = append(s.details, work)
	}
	switch {
	case t.Error != "":
		s.note = "Error: " + t.Error
	case t.StartupFailure != nil:
		s.note = "Failed to start: " + t.StartupFailure.Cause
	case t.TurnError != "":
		s.note = "Error: " + t.TurnError
	}
	return s
}

// setMessage makes msg the note.
func (s *glassesTaskStatus) setMessage(msg *taskMessage) {
	switch msg.kind {
	case taskMessageResult:
		s.note = "Result: " + msg.text
	case taskMessageQuestion:
		s.note = "Asks: " + msg.text
		if len(msg.options) > 0 {
			s.note += " (" + strings.Join(msg.options, " / ") + ")"
		}
	default:
		s.note = msg.text
	}
}

// card draws the status as an image where d fits legible PNG rows, or as text
// that the client lays out and pages.
func (s *glassesTaskStatus) card(d *gomode.Display) (mcp.ContentBlock, error) {
	l, err := newGlassesLayout(d)
	if err != nil {
		return mcp.ContentBlock{}, err
	}
	if l == nil {
		return mcp.GlassesText(s.text()), nil
	}
	return mcp.GlassesImage(d, s.draw(l))
}

// text is the heading, the details, and the note cut to glassesNoteMaxRunes,
// a line each.
func (s *glassesTaskStatus) text() string {
	lines := append([]string{s.heading}, s.details...)
	if s.note != "" {
		note := []rune(s.note)
		if len(note) > glassesNoteMaxRunes {
			note = append(note[:glassesNoteMaxRunes-1], '…')
		}
		lines = append(lines, string(note))
	}
	return strings.Join(lines, "\n")
}

// draw puts the heading after a dot in the colour of the state, then the rows
// that [glassesTaskStatus.rows] picks.
func (s *glassesTaskStatus) draw(l *glassesLayout) *image.RGBA {
	c := l.canvas()
	details, note := s.rows(l)
	y := l.area.Min.Y + (l.area.Dy()-(1+len(details)+len(note))*l.row)/2
	c.dotted(y, glassesStateColor(s.state), s.heading)
	for _, line := range details {
		y += l.row
		c.line(y, glassesDimText, fitGlassesText(l.face, line, l.area.Dx()))
	}
	for _, line := range note {
		y += l.row
		c.line(y, image.White, line)
	}
	return c.img
}

// rows picks the lines below the heading: a row per detail, then the note
// wrapped over the rows left. The note says what the task needs, so it keeps
// the rows it takes up to half the rows below the heading; details that do
// not fit are dropped from the end.
func (s *glassesTaskStatus) rows(l *glassesLayout) (details, note []string) {
	below := l.rows - 1
	details = s.details[:min(len(s.details), below)]
	if s.note == "" {
		return details, nil
	}
	need := len(wrapGlassesText(l.face, s.note, l.area.Dx(), below))
	rows := min(need, max((below+1)/2, below-len(details)))
	return details[:min(len(details), below-rows)], wrapGlassesText(l.face, s.note, l.area.Dx(), rows)
}

// glassesDimText draws details below what needs reading first.
var glassesDimText = image.NewUniform(color.RGBA{R: 0xa0, G: 0xa0, B: 0xa0, A: 0xff})

// glassesDuration is d rounded down to its largest unit: 45s, 12m, 3h, or 2d.
func glassesDuration(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", max(0, int(d/time.Second)))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d/time.Minute))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d/time.Hour))
	default:
		return fmt.Sprintf("%dd", int(d/(24*time.Hour)))
	}
}

// glassesLayout splits a card for a display into rows of text inside the
// area that shows text whole: the square inscribed in a circle, or a
// rectangle less a margin. The text size follows the display, as the
// glassesTextDivisor rule sets it, and the area holds as many rows as fit.
type glassesLayout struct {
	width, height int
	area          image.Rectangle
	face          font.Face
	// row is the row height and baseline the offset of the text baseline in
	// a row, in pixels; rows is the number of rows in area.
	row, baseline, rows int
}

// newGlassesLayout lays out a card for d, or returns nil when d gets text: it
// draws no PNG, or fewer than glassesMinRows rows fit.
func newGlassesLayout(d *gomode.Display) (*glassesLayout, error) {
	if !d.DrawsImages("image/png") {
		return nil, nil //nolint:nilnil // A nil layout is the text card, not a failure.
	}
	f, err := glassesFont()
	if err != nil {
		return nil, err
	}
	width, height := glassesCardSize(d)
	size := max(min(width, height)/glassesTextDivisor, glassesMinTextPx)
	face, err := opentype.NewFace(f, &opentype.FaceOptions{Size: float64(size), DPI: 72, Hinting: font.HintingFull})
	if err != nil {
		return nil, err
	}
	var area image.Rectangle
	if d.Shape == gomode.DisplayShapeCircle {
		side := min(width, height) * 707 / 1000
		center := image.Pt(width/2, height/2)
		area = image.Rectangle{Min: center.Sub(image.Pt(side/2, side/2)), Max: center.Add(image.Pt(side/2, side/2))}
	} else {
		area = image.Rect(0, 0, width, height).Inset(int(float64(size) * glassesMarginScale))
	}
	m := face.Metrics()
	row := m.Height.Ceil()
	rows := area.Dy() / row
	if rows < glassesMinRows {
		return nil, nil //nolint:nilnil // A nil layout is the text card, not a failure.
	}
	return &glassesLayout{width: width, height: height, area: area, face: face, row: row, baseline: (row + (m.Ascent - m.Descent).Round()) / 2, rows: rows}, nil
}

// drawTasks draws a row per task: a dot in the colour of its state, then its
// number and title, cut to the row.
func (l *glassesLayout) drawTasks(tasks []mcpschema.TaskSummary) *image.RGBA {
	c := l.canvas()
	if len(tasks) == 0 {
		c.centered("No tasks")
		return c.img
	}
	top := l.area.Min.Y + (l.area.Dy()-len(tasks)*l.row)/2
	for i := range tasks {
		c.dotted(top+i*l.row, glassesStateColor(v1.TaskState(tasks[i].State)), fmt.Sprintf("%d %s", tasks[i].TaskNumber, tasks[i].Title))
	}
	return c.img
}

// canvas returns a card of l on black, which additive glasses leave dark.
func (l *glassesLayout) canvas() glassesCanvas {
	img := image.NewRGBA(image.Rect(0, 0, l.width, l.height))
	draw.Draw(img, img.Bounds(), image.Black, image.Point{}, draw.Src)
	return glassesCanvas{glassesLayout: l, img: img}
}

// glassesCanvas draws on one card in the rows of its layout.
type glassesCanvas struct {
	*glassesLayout

	img *image.RGBA
}

// centered draws text in white, centred in the middle row.
func (c *glassesCanvas) centered(text string) {
	x := c.area.Min.X + (c.area.Dx()-font.MeasureString(c.face, text).Round())/2
	c.text(x, c.area.Min.Y+(c.area.Dy()-c.row)/2, image.White, text)
}

// dotted draws a dot in col at the start of the row at y, then text in white,
// cut to the row.
func (c *glassesCanvas) dotted(y int, col color.RGBA, text string) {
	dot := c.row / 2
	fillCircle(c.img, image.Rect(c.area.Min.X, y+(c.row-dot)/2, c.area.Min.X+dot, y+(c.row+dot)/2), col)
	x := c.area.Min.X + dot + dot/2
	c.text(x, y, image.White, fitGlassesText(c.face, text, c.area.Max.X-x))
}

// line draws text in src at the start of the row at y.
func (c *glassesCanvas) line(y int, src image.Image, text string) {
	c.text(c.area.Min.X, y, src, text)
}

func (c *glassesCanvas) text(x, y int, src image.Image, text string) {
	(&font.Drawer{Dst: c.img, Src: src, Face: c.face, Dot: fixed.P(x, y+c.baseline)}).DrawString(text)
}

// glassesStateColor shows what a task needs at a glance: amber when it waits
// for the user, green while it works, red when it failed or is out of quota,
// and grey when it stopped.
func glassesStateColor(state v1.TaskState) color.RGBA {
	switch state {
	case v1.TaskStateWaiting, v1.TaskStateAsking, v1.TaskStateHasPlan:
		return color.RGBA{R: 0xff, G: 0xb0, A: 0xff}
	case v1.TaskStatePending, v1.TaskStateBranching, v1.TaskStateProvisioning, v1.TaskStateStarting, v1.TaskStateRunning:
		return color.RGBA{R: 0x33, G: 0xcc, B: 0x33, A: 0xff}
	case v1.TaskStateFailed, v1.TaskStateCrashed, v1.TaskStateOutOfQuota:
		return color.RGBA{R: 0xe0, G: 0x3c, B: 0x31, A: 0xff}
	default:
		// Stopping, stopped, purging, and purged.
		return color.RGBA{R: 0x80, G: 0x80, B: 0x80, A: 0xff}
	}
}

// fitGlassesText cuts text at a rune and ends it with an ellipsis when it is
// wider than width pixels.
func fitGlassesText(face font.Face, text string, width int) string {
	limit := fixed.I(width)
	if font.MeasureString(face, text) <= limit {
		return text
	}
	runes := []rune(text)
	for n := len(runes) - 1; n > 0; n-- {
		if cut := string(runes[:n]) + "…"; font.MeasureString(face, cut) <= limit {
			return cut
		}
	}
	return "…"
}

// wrapGlassesText breaks text at spaces into at most rows lines no wider than
// width pixels, breaking a word wider than a line at a rune. The last line
// ends with an ellipsis when text does not fit.
func wrapGlassesText(face font.Face, text string, width, rows int) []string {
	limit := fixed.I(width)
	words := strings.Fields(text)
	var lines []string
	for len(words) > 0 {
		if len(lines) == rows-1 {
			return append(lines, fitGlassesText(face, strings.Join(words, " "), width))
		}
		line := words[0]
		n := 1
		for ; n < len(words); n++ {
			next := line + " " + words[n]
			if font.MeasureString(face, next) > limit {
				break
			}
			line = next
		}
		words = words[n:]
		if n == 1 && font.MeasureString(face, line) > limit {
			// Break a long word at the last rune that fits; the rest starts
			// the next line.
			runes := []rune(line)
			cut := len(runes) - 1
			for cut > 1 && font.MeasureString(face, string(runes[:cut])) > limit {
				cut--
			}
			line = string(runes[:cut])
			words = append([]string{string(runes[cut:])}, words...)
		}
		lines = append(lines, line)
	}
	return lines
}

// fillCircle fills the circle inscribed in r with c.
func fillCircle(img *image.RGBA, r image.Rectangle, c color.RGBA) {
	cx, cy := r.Min.X+r.Max.X, r.Min.Y+r.Max.Y
	radius := r.Dx()
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			// Doubled coordinates of the pixel centre keep the test in integers.
			if dx, dy := 2*x+1-cx, 2*y+1-cy; dx*dx+dy*dy <= radius*radius {
				img.SetRGBA(x, y, c)
			}
		}
	}
}
