// Draws glasses cards: task list pages with page navigation, one task's status overview, and the task counts widget.

package server

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gomodedev/gomode"
	"github.com/gomodedev/gomode/mcp"
	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"

	v2 "github.com/caic-xyz/caic/backend/internal/server/api/v2"
	"github.com/caic-xyz/caic/backend/internal/server/mcpschema"
)

// glassesMinRows is the fewest rows a status card needs: a heading, a detail,
// and a note. A display that fits fewer gets text, which the client pages.
const glassesMinRows = 3

// A card's text takes the size the display declares for the client's own
// glasses text, gomode.Display.TextSize, so caic's cards read like the
// client's. A rectangle's margin is glassesMarginScale times it, as the client
// sets its own images' margin.
//
// TODO(2027-03-10): delete glassesTextDivisor and glassesMinTextPx once Go Mode
// clients that omit TextSize are gone. They copy the rule by which Go Mode
// v0.7 and earlier size their glasses images: the shorter side over 16, at
// least 24 px.
const (
	glassesTextDivisor = 16
	glassesMinTextPx   = 24
	glassesMarginScale = 0.8
)

// glassesTools lists the tools that draw on glasses; they are listed only
// while the request declares a display.
var glassesTools = []string{"task_show_on_glasses", "tasks_show_on_glasses"}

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
	layout  *glassesLayout
}

func newGlassesTaskPage(d *gomode.Display, keys []mcpTaskKey, cursor mcpschema.TaskGlassesCursor, inputs []gomode.Input) (glassesTaskPage, error) {
	l, err := newGlassesLayout(d)
	if err != nil {
		return glassesTaskPage{}, err
	}
	return glassesTaskPage{cursor: cursor, keys: keys, inputs: inputs, display: d, layout: l}, nil
}

// shown is the number of tasks the page shows: a row each.
func (p *glassesTaskPage) shown() int {
	return min(len(p.keys)-p.cursor.Start, p.layout.rows)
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
	if !slices.Contains(p.inputs, in) || (!p.layout.images && (in == gomode.InputUp || in == gomode.InputDown)) {
		return 0
	}
	switch in {
	case gomode.InputDown, gomode.InputYes:
		if len(p.keys)-p.cursor.Start > p.layout.rows {
			return p.layout.rows
		}
	case gomode.InputNo, gomode.InputUp:
		// The previous page starts at the first task when the page size
		// changed since the first page, as when another display connected.
		if p.cursor.Start > 0 {
			return -min(p.cursor.Start, p.layout.rows)
		}
	}
	return 0
}

// card draws an image where the display fits legible PNG rows, or text that
// the client lays out and pages.
func (p *glassesTaskPage) card(tasks []mcpschema.TaskSummary) (mcp.ContentBlock, error) {
	if !p.layout.images {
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
	state   v2.TaskState
	// details are short lines below the heading, each cut to its row.
	details []string
	// note is the task's failure, question, result, or last message, which
	// wraps over the rows left.
	note string
}

// newGlassesTaskStatus summarizes t, task number num or 0 when it has none,
// at now. The note holds the task's failure; [glassesTaskStatus.setMessage]
// sets it otherwise.
func newGlassesTaskStatus(num int, t *v2.Task, now time.Time) glassesTaskStatus {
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
	if !l.images {
		return mcp.GlassesText(s.text(l)), nil
	}
	return mcp.GlassesImage(d, s.draw(l))
}

// text is the heading, the details, and the note, a line each, as
// [glassesTaskStatus.rows] fits them to one screen of l. The client wraps the
// note again in its own font.
func (s *glassesTaskStatus) text(l *glassesLayout) string {
	details, note := s.rows(l)
	lines := append([]string{s.heading}, details...)
	if len(note) > 0 {
		lines = append(lines, strings.Join(note, " "))
	}
	return strings.Join(lines, "\n")
}

// draw puts the heading after a dot in the colour of the state, then the rows
// that [glassesTaskStatus.rows] picks.
func (s *glassesTaskStatus) draw(l *glassesLayout) *image.RGBA {
	c := l.canvas()
	details, note := s.rows(l)
	y := l.area.Min.Y + (l.area.Dy()-(1+len(details)+len(note))*l.row)/2
	c.marked(y, s.state, s.heading)
	for _, line := range details {
		y += l.row
		c.line(y, l.dim, fitGlassesText(l.face, line, l.area.Dx()))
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
// rectangle less a margin. The text size is the display's declared TextSize,
// scaled with the card, and the area holds as many rows as fit.
// A text card shows the same rows, estimated in caic's font.
type glassesLayout struct {
	glassesInk

	width, height int
	area          image.Rectangle
	face          font.Face
	// row is the row height and baseline the offset of the text baseline in
	// a row, in pixels; rows is the number of rows in area, at least one.
	row, baseline, rows int
	// images is set when the card is an image: the display draws PNG images
	// and fits glassesMinRows rows.
	images bool
	// dim draws details.
	dim image.Image
}

// newGlassesLayout lays out a card for d.
func newGlassesLayout(d *gomode.Display) (*glassesLayout, error) {
	f, err := glassesFont()
	if err != nil {
		return nil, err
	}
	width, height := glassesCardSize(d)
	size := max(min(width, height)/glassesTextDivisor, glassesMinTextPx)
	if d.TextSize > 0 {
		// The card shrinks a display wider or taller than glassesMaxSide;
		// the text shrinks with it.
		size = max(1, d.TextSize*height/d.Height)
	}
	face, err := opentype.NewFace(f, &opentype.FaceOptions{Size: float64(size), DPI: 72, Hinting: font.HintingFull})
	if err != nil {
		return nil, err
	}
	var area image.Rectangle
	if d.Shape == gomode.DisplayShapeCircle {
		half := int(float64(min(width, height)) / (2 * math.Sqrt2))
		center := image.Pt(width/2, height/2)
		area = image.Rectangle{Min: center.Sub(image.Pt(half, half)), Max: center.Add(image.Pt(half, half))}
	} else {
		area = image.Rect(0, 0, width, height).Inset(int(float64(size) * glassesMarginScale))
	}
	m := face.Metrics()
	row := m.Height.Ceil()
	rows := max(1, area.Dy()/row)
	l := &glassesLayout{
		width: width, height: height, area: area, face: face,
		row: row, baseline: (row + (m.Ascent - m.Descent).Round()) / 2, rows: rows,
		images:     d.DrawsImages("image/png") && rows >= glassesMinRows,
		glassesInk: newGlassesInk(d),
		dim:        image.White,
	}
	if l.grey {
		// Midway between black and white reads as secondary yet stays
		// clear of black once the client quantizes it to the display's
		// levels.
		l.dim = image.NewUniform(color.Gray{Y: 0xa0})
	}
	return l, nil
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
		c.marked(top+i*l.row, v2.TaskState(tasks[i].State), fmt.Sprintf("%d %s", tasks[i].TaskNumber, tasks[i].Title))
	}
	return c.img
}

// canvas returns a card of l on black, which additive glasses leave dark.
func (l *glassesLayout) canvas() glassesCanvas {
	img := image.NewRGBA(image.Rect(0, 0, l.width, l.height))
	draw.Draw(img, img.Bounds(), image.Black, image.Point{}, draw.Src)
	return glassesCanvas{glassesLayout: l, img: img}
}

// glassesInk is the range of colours a display shows.
type glassesInk struct {
	// grey is set when the display shows more levels than black and white,
	// so details can read dimmer than the text that needs reading first.
	grey bool
	// colour is set when the display shows colours, so state marks take
	// their state's colour.
	colour bool
}

func newGlassesInk(d *gomode.Display) glassesInk {
	return glassesInk{
		grey:   d.BitsPerPixel > 1,
		colour: d.ColorSpace == gomode.DisplayColorSpaceRGB && d.BitsPerPixel > 1,
	}
}

// markColour is the colour of a state mark. A colour display gets
// glassesStateColor. A grey display shows urgency as brightness: full when the
// task needs the user or failed, less while it works, dim when it stopped. A
// 1-bit display gets white, which quantization keeps.
func (k *glassesInk) markColour(state v2.TaskState) color.RGBA {
	switch {
	case k.colour:
		return glassesStateColor(state)
	case !k.grey:
		return color.RGBA{R: 0xff, G: 0xff, B: 0xff, A: 0xff}
	}
	y := uint8(0xff)
	switch taskAttentionOf(state) {
	case taskAttentionWorking:
		y = 0xb0
	case taskAttentionStopped:
		y = 0x60
	case taskAttentionInput, taskAttentionQuota, taskAttentionFailed:
	}
	return color.RGBA{R: y, G: y, B: y, A: 0xff}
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

// marked draws the mark of state at the start of the row at y, then text in
// white, cut to the row.
func (c *glassesCanvas) marked(y int, state v2.TaskState, text string) {
	side := c.row / 2
	drawGlassesMark(c.img, image.Rect(c.area.Min.X, y+(c.row-side)/2, c.area.Min.X+side, y+(c.row+side)/2), taskAttentionOf(state), c.markColour(state))
	x := c.area.Min.X + side + side/2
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
func glassesStateColor(state v2.TaskState) color.RGBA {
	switch taskAttentionOf(state) {
	case taskAttentionInput:
		return color.RGBA{R: 0xff, G: 0xb0, A: 0xff}
	case taskAttentionWorking:
		return color.RGBA{R: 0x33, G: 0xcc, B: 0x33, A: 0xff}
	case taskAttentionQuota, taskAttentionFailed:
		return color.RGBA{R: 0xe0, G: 0x3c, B: 0x31, A: 0xff}
	default:
		return color.RGBA{R: 0x80, G: 0x80, B: 0x80, A: 0xff}
	}
}

// glassesWidgetIconHeight is the height of a widget icon, in pixels, for a
// client that declares no display text size. The client scales each icon to
// its clock's height, so this only sets the detail it scales from.
const glassesWidgetIconHeight = 32

// glassesWidgetIcons draws the icons of the gomode.WidgetResourceURI widget
// for one client's display.
type glassesWidgetIcons struct {
	ink glassesInk
	// height is the icon height in pixels: the display's text size, since the
	// client scales icons to its clock's text size.
	height int
}

// newGlassesWidgetIcons sizes and colours icons for the display the request
// declares, or in full colour at glassesWidgetIconHeight when it declares
// none or one that is not valid.
func newGlassesWidgetIcons(m *mcp.RequestMeta) glassesWidgetIcons {
	w := glassesWidgetIcons{ink: glassesInk{grey: true, colour: true}, height: glassesWidgetIconHeight}
	d, ok, err := mcp.ClientDisplay(m)
	if !ok || err != nil {
		return w
	}
	w.ink = newGlassesInk(&d)
	if d.TextSize > 0 {
		w.height = min(d.TextSize, gomode.MaxWidgetIconSide)
	}
	return w
}

// widget counts the tasks that wait for the user, then the tasks that work,
// each after the mark a task list card draws for them. A count of zero shows
// no item; Halo's clock has room for one item, so the tasks that need the
// user come first.
func (w *glassesWidgetIcons) widget(tasks []v2.Task) (gomode.Widget, error) {
	var out gomode.Widget
	for _, state := range []v2.TaskState{v2.TaskStateWaiting, v2.TaskStateRunning} {
		a := taskAttentionOf(state)
		n := 0
		for i := range tasks {
			if taskAttentionOf(tasks[i].State) == a {
				n++
			}
		}
		if n == 0 {
			continue
		}
		icon, err := w.icon(state)
		if err != nil {
			return gomode.Widget{}, err
		}
		out.Items = append(out.Items, gomode.WidgetItem{Icon: icon, Text: strconv.Itoa(n)})
	}
	if err := out.Validate(); err != nil {
		return gomode.Widget{}, err
	}
	return out, nil
}

// icon is the mark of state as a PNG data URI: as wide as the mark and as tall
// as the text, so the mark keeps the size it has beside a card row's text,
// about 3/5 of the text size, and the client's gap alone separates it from
// the count. The rest is transparent.
func (w *glassesWidgetIcons) icon(state v2.TaskState) (string, error) {
	side := max(1, w.height*3/5)
	img := image.NewRGBA(image.Rect(0, 0, side, w.height))
	top := (w.height - side) / 2
	drawGlassesMark(img, image.Rect(0, top, side, top+side), taskAttentionOf(state), w.ink.markColour(state))
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		return "", err
	}
	return gomode.WidgetIconPrefix + base64.StdEncoding.EncodeToString(b.Bytes()), nil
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

// drawGlassesMark draws the shape that marks a, so what the task needs reads
// on displays without colour too: a filled disc when it waits for the user, a
// circle outline while it works, a diagonal cross when it failed or is out of
// quota, and a horizontal bar when it stopped. It draws in c inside the square
// r. Strokes are a fifth of the side, at least a pixel.
func drawGlassesMark(img *image.RGBA, r image.Rectangle, a taskAttention, c color.RGBA) {
	// Doubled coordinates of the pixel centre keep the tests in integers:
	// radius is the doubled radius and stroke the doubled stroke width.
	cx, cy := r.Min.X+r.Max.X, r.Min.Y+r.Max.Y
	radius := r.Dx()
	stroke := 2 * max(1, r.Dx()/5)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			dx, dy := 2*x+1-cx, 2*y+1-cy
			disc := dx*dx+dy*dy <= radius*radius
			var on bool
			switch a {
			case taskAttentionInput:
				on = disc
			case taskAttentionWorking:
				inner := radius - stroke
				on = disc && dx*dx+dy*dy > inner*inner
			case taskAttentionQuota, taskAttentionFailed:
				// Within half a stroke of either diagonal: |dx ∓ dy|/√2 ≤ stroke/2.
				on = 2*(dx-dy)*(dx-dy) <= stroke*stroke || 2*(dx+dy)*(dx+dy) <= stroke*stroke
			case taskAttentionStopped:
				on = 4*dy*dy <= stroke*stroke
			}
			if on {
				img.SetRGBA(x, y, c)
			}
		}
	}
}
