package mux

import (
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

type cell struct {
	r     rune
	width int
	style string
}

// maxScrollbackLines bounds the per-session history kept for the main screen.
const (
	maxScrollbackLines  = 2000
	historyCompactBatch = 512
)

type vtGrid struct {
	rows         int
	cols         int
	cells        [][]cell
	history      [][]cell // lines scrolled off the main screen's top, oldest first
	historyStart int      // index of the oldest retained line in history
	scrollback   bool     // only the main screen records scrollback history
	seq          *uint64  // shared per-VT content mutation counter
	row          int
	col          int
	savedR       int
	savedC       int
	top          int
	bottom       int
	wrap         bool
}

func (g *vtGrid) touch() {
	if g != nil && g.seq != nil {
		*g.seq = *g.seq + 1
	}
}

func (g *vtGrid) historyLen() int {
	return len(g.history) - g.historyStart
}

func (g *vtGrid) historyRow(i int) []cell {
	return g.history[g.historyStart+i]
}

func (g *vtGrid) clearHistory() {
	g.history = nil
	g.historyStart = 0
}

func newVTGrid(rows, cols int) *vtGrid {
	rows = max(1, rows)
	cols = max(1, cols)
	g := &vtGrid{rows: rows, cols: cols, top: 0, bottom: rows - 1}
	g.cells = make([][]cell, rows)
	for r := range rows {
		g.cells[r] = makeBlankRow(cols)
	}
	return g
}

func makeBlankRow(cols int) []cell {
	row := make([]cell, cols)
	for i := range row {
		row[i] = cell{r: ' ', width: 1}
	}
	return row
}

func (g *vtGrid) resize(rows, cols int) {
	rows = max(1, rows)
	cols = max(1, cols)
	next := make([][]cell, rows)
	for r := range rows {
		next[r] = makeBlankRow(cols)
		if r < g.rows {
			copyCols := min(cols, g.cols)
			copy(next[r][:copyCols], g.cells[r][:copyCols])
			if copyCols > 0 && copyCols < g.cols && next[r][copyCols-1].width == 2 {
				next[r][copyCols-1] = cell{r: ' ', width: 1}
			}
		}
	}
	g.rows, g.cols, g.cells = rows, cols, next
	g.top = 0
	g.bottom = rows - 1
	g.row = clampInt(g.row, 0, rows-1)
	g.col = clampInt(g.col, 0, cols-1)
	g.wrap = false
	g.touch()
}

// scrollUp moves the scroll region up by n lines. When this grid records
// scrollback and the full screen scrolls, the removed top lines are kept in
// history; the return value counts those lines.
func (g *vtGrid) scrollUp(n int) int {
	if n <= 0 || g.top > g.bottom || g.bottom >= g.rows {
		return 0
	}
	height := g.bottom - g.top + 1
	recorded := 0
	if g.scrollback && g.top == 0 && g.bottom == g.rows-1 {
		recorded = min(n, height)
		for r := 0; r < recorded; r++ {
			g.history = append(g.history, g.cells[r])
		}
		// Advance a head index instead of copying the whole ring on every
		// scrolled line, then compact in batches to bound retained memory.
		if g.historyLen() > maxScrollbackLines {
			g.historyStart += g.historyLen() - maxScrollbackLines
		}
		if g.historyStart >= historyCompactBatch {
			g.history = append([][]cell(nil), g.history[g.historyStart:]...)
			g.historyStart = 0
		}
	}
	if n >= height {
		for r := g.top; r <= g.bottom; r++ {
			g.cells[r] = makeBlankRow(g.cols)
		}
		g.touch()
		return recorded
	}
	for r := g.top; r <= g.bottom-n; r++ {
		g.cells[r] = g.cells[r+n]
	}
	for r := g.bottom - n + 1; r <= g.bottom; r++ {
		g.cells[r] = makeBlankRow(g.cols)
	}
	g.touch()
	return recorded
}

func (g *vtGrid) scrollDown(n int) {
	if n <= 0 || g.top > g.bottom || g.bottom >= g.rows {
		return
	}
	height := g.bottom - g.top + 1
	if n >= height {
		for r := g.top; r <= g.bottom; r++ {
			g.cells[r] = makeBlankRow(g.cols)
		}
		g.touch()
		return
	}
	for r := g.bottom; r >= g.top+n; r-- {
		g.cells[r] = g.cells[r-n]
	}
	for r := g.top; r < g.top+n; r++ {
		g.cells[r] = makeBlankRow(g.cols)
	}
	g.touch()
}

// VTSnapshot is an immutable rendered copy of the terminal grid and metadata.
type VTSnapshot struct {
	Rows         int
	Cols         int
	Lines        []string
	CursorRow    int
	CursorCol    int
	ShowCursor   bool
	Title        string
	OSCState     string
	OSCSummary   string
	Scrollback   int  // lines available in main-screen history
	ScrollOffset int  // lines scrolled up from live output (0 = live)
	AltScreen    bool // active screen is the alternate buffer
}

type parseState uint8

const (
	stateGround parseState = iota
	stateESC
	stateCSI
	stateOSC
	stateOSCESC
	stateSkipOne
)

// VT is a lightweight pure-Go VT100/ANSI screen buffer with OSC 7501 status parsing.
type VT struct {
	mu         sync.Mutex
	main       *vtGrid
	alt        *vtGrid
	active     *vtGrid
	viewOffset int // lines scrolled up from live output; 0 = live
	style      string
	showCursor bool
	title      string
	oscState   string
	oscSummary string
	contentSeq uint64 // increments on every screen cell mutation

	state   parseState
	csiBuf  []byte
	oscBuf  []byte
	utf8Buf []byte
}

func NewVT(rows, cols int) *VT {
	v := &VT{showCursor: true}
	main := newVTGrid(rows, cols)
	main.scrollback = true
	alt := newVTGrid(rows, cols)
	main.seq = &v.contentSeq
	alt.seq = &v.contentSeq
	v.main = main
	v.alt = alt
	v.active = main
	return v
}

func (v *VT) Resize(rows, cols int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.main.resize(rows, cols)
	v.alt.resize(rows, cols)
}

func (v *VT) Write(data []byte) (int, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, b := range data {
		v.feedByte(b)
	}
	return len(data), nil
}

func (v *VT) Snapshot() VTSnapshot {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.snapshotLocked(false)
}

// SnapshotView renders the active screen at the current scrollback offset.
func (v *VT) SnapshotView() VTSnapshot {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.snapshotLocked(true)
}

func renderRowCells(row []cell, cols int) string {
	var sb strings.Builder
	curStyle := ""
	for c := 0; c < cols; c++ {
		cl := cell{r: ' ', width: 1}
		if c < len(row) {
			cl = row[c]
		}
		if cl.width == 2 && c+1 >= cols {
			cl = cell{r: ' ', width: 1}
		}
		if cl.width == 0 {
			continue
		}
		if cl.style != curStyle {
			if cl.style == "" {
				sb.WriteString("\x1b[0m")
			} else {
				sb.WriteString("\x1b[0m")
				sb.WriteString(cl.style)
			}
			curStyle = cl.style
		}
		if cl.r == 0 {
			sb.WriteByte(' ')
		} else {
			sb.WriteRune(cl.r)
		}
	}
	if curStyle != "" {
		sb.WriteString("\x1b[0m")
	}
	return sb.String()
}

func (v *VT) snapshotLocked(useView bool) VTSnapshot {
	g := v.active
	scrollback := 0
	offset := 0
	if g == v.main {
		scrollback = g.historyLen()
		if useView {
			offset = clampInt(v.viewOffset, 0, scrollback)
		}
	}
	lines := make([]string, g.rows)
	if offset == 0 {
		for r := 0; r < g.rows; r++ {
			lines[r] = renderRowCells(g.cells[r], g.cols)
		}
	} else {
		total := scrollback + g.rows
		bottom := total - offset
		top := max(0, bottom-g.rows)
		for r := 0; r < g.rows; r++ {
			idx := top + r
			switch {
			case idx < scrollback:
				lines[r] = renderRowCells(g.historyRow(idx), g.cols)
			case idx < total:
				lines[r] = renderRowCells(g.cells[idx-scrollback], g.cols)
			default:
				lines[r] = renderRowCells(nil, g.cols)
			}
		}
	}
	return VTSnapshot{
		Rows:         g.rows,
		Cols:         g.cols,
		Lines:        lines,
		CursorRow:    g.row,
		CursorCol:    g.col,
		ShowCursor:   v.showCursor && offset == 0,
		Title:        v.title,
		OSCState:     v.oscState,
		OSCSummary:   v.oscSummary,
		Scrollback:   scrollback,
		ScrollOffset: offset,
		AltScreen:    g != v.main,
	}
}

// ScrollbackLen returns the number of history lines available to scroll on the
// active screen (0 while the alternate screen is active).
func (v *VT) ScrollbackLen() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.active != v.main {
		return 0
	}
	return v.main.historyLen()
}

// ScrollOffset returns the current number of lines scrolled up from live output.
func (v *VT) ScrollOffset() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.active != v.main {
		return 0
	}
	return clampInt(v.viewOffset, 0, v.main.historyLen())
}

// InAltScreen reports whether the alternate screen buffer is active.
func (v *VT) InAltScreen() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.active != v.main
}

// ScrollBy scrolls the main screen view by delta lines (positive = older) and
// returns the clamped offset.
func (v *VT) ScrollBy(delta int) int {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.active != v.main {
		v.viewOffset = 0
		return 0
	}
	v.viewOffset = clampInt(v.viewOffset+delta, 0, v.main.historyLen())
	return v.viewOffset
}

// ScrollToTop scrolls the main screen view to the oldest retained line.
func (v *VT) ScrollToTop() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.active != v.main {
		v.viewOffset = 0
		return 0
	}
	v.viewOffset = v.main.historyLen()
	return v.viewOffset
}

// ScrollToBottom returns the view to live output.
func (v *VT) ScrollToBottom() {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.viewOffset = 0
}

// scrollActiveUp records any scrollback produced by an upward scroll of the
// active grid and keeps a scrolled-back viewport anchored to its content.
func (v *VT) scrollActiveUp(n int) {
	appended := v.active.scrollUp(n)
	if appended > 0 && v.active == v.main && v.viewOffset > 0 {
		v.viewOffset = min(v.main.historyLen(), v.viewOffset+appended)
	}
}

// Meta returns lightweight terminal metadata without formatting the full screen grid.
func (v *VT) Meta() (title, oscState, oscSummary string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.title, v.oscState, v.oscSummary
}

// ContentSeq returns a counter that advances whenever any screen cell changes.
// Status detection uses it to skip re-scanning unchanged frames.
func (v *VT) ContentSeq() uint64 {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.contentSeq
}

// BottomLines returns up to n most recent non-empty lines from the active
// screen, ordered bottom-most first, with styles/ANSI stripped.
func (v *VT) BottomLines(n int) []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	if n <= 0 {
		return nil
	}
	g := v.active
	out := make([]string, 0, n)
	for r := g.rows - 1; r >= 0 && len(out) < n; r-- {
		var row []cell
		if r >= 0 && r < len(g.cells) {
			row = g.cells[r]
		}
		line := plainRowText(row, g.cols)
		if line == "" {
			continue
		}
		out = append(out, line)
	}
	return out
}

func plainRowText(row []cell, cols int) string {
	var sb strings.Builder
	for c := 0; c < cols; c++ {
		cl := cell{r: ' ', width: 1}
		if c < len(row) {
			cl = row[c]
		}
		if cl.width == 0 {
			continue
		}
		if cl.r == 0 {
			sb.WriteByte(' ')
		} else {
			sb.WriteRune(cl.r)
		}
	}
	return strings.TrimRight(sb.String(), " \t")
}

func (v *VT) feedByte(b byte) {
	switch v.state {
	case stateSkipOne:
		v.state = stateGround
		return
	case stateESC:
		v.handleESC(b)
		return
	case stateCSI:
		v.handleCSIByte(b)
		return
	case stateOSC:
		if b == 0x07 {
			v.finishOSC()
			v.state = stateGround
			return
		}
		if b == 0x1b {
			v.state = stateOSCESC
			return
		}
		if len(v.oscBuf) < 4096 {
			v.oscBuf = append(v.oscBuf, b)
		}
		return
	case stateOSCESC:
		if b == '\\' {
			v.finishOSC()
			v.state = stateGround
			return
		}
		v.finishOSC()
		v.state = stateESC
		v.handleESC(b)
		return
	}

	// Ground state
	if len(v.utf8Buf) > 0 {
		if b&0xc0 == 0x80 {
			v.utf8Buf = append(v.utf8Buf, b)
			if utf8.FullRune(v.utf8Buf) {
				r, _ := utf8.DecodeRune(v.utf8Buf)
				v.utf8Buf = v.utf8Buf[:0]
				v.putRune(r)
			}
			return
		}
		v.utf8Buf = v.utf8Buf[:0]
	}

	switch b {
	case 0x1b:
		v.state = stateESC
	case '\r':
		v.active.col = 0
		v.active.wrap = false
	case '\n', '\v', '\f':
		v.lineFeed()
	case '\b':
		if v.active.col > 0 {
			v.active.col--
		}
		v.active.wrap = false
	case '\t':
		next := ((v.active.col / 8) + 1) * 8
		if next >= v.active.cols {
			next = v.active.cols - 1
		}
		v.active.col = next
		v.active.wrap = false
	case 0x07, 0x00, 0x0e, 0x0f:
		// Ignore BEL, NUL, SI/SO
	default:
		if b < 0x20 || b == 0x7f {
			return
		}
		if b < 0x80 {
			v.putRune(rune(b))
			return
		}
		v.utf8Buf = append(v.utf8Buf[:0], b)
		if utf8.FullRune(v.utf8Buf) {
			r, _ := utf8.DecodeRune(v.utf8Buf)
			v.utf8Buf = v.utf8Buf[:0]
			v.putRune(r)
		}
	}
}

func (v *VT) handleESC(b byte) {
	switch b {
	case '[':
		v.csiBuf = v.csiBuf[:0]
		v.state = stateCSI
	case ']':
		v.oscBuf = v.oscBuf[:0]
		v.state = stateOSC
	case '(', ')', '*', '+', '#':
		v.state = stateSkipOne
	case '7':
		v.active.savedR, v.active.savedC = v.active.row, v.active.col
		v.state = stateGround
	case '8':
		v.active.row = clampInt(v.active.savedR, 0, v.active.rows-1)
		v.active.col = clampInt(v.active.savedC, 0, v.active.cols-1)
		v.active.wrap = false
		v.state = stateGround
	case 'D':
		v.lineFeed()
		v.state = stateGround
	case 'M':
		v.reverseIndex()
		v.state = stateGround
	case 'E':
		v.active.col = 0
		v.lineFeed()
		v.state = stateGround
	case 'c':
		v.main = newVTGrid(v.main.rows, v.main.cols)
		v.main.scrollback = true
		v.alt = newVTGrid(v.alt.rows, v.alt.cols)
		v.main.seq = &v.contentSeq
		v.alt.seq = &v.contentSeq
		v.active = v.main
		v.viewOffset = 0
		v.style = ""
		v.showCursor = true
		v.state = stateGround
		v.contentSeq++
	default:
		v.state = stateGround
	}
}

func (v *VT) handleCSIByte(b byte) {
	if b >= 0x40 && b <= 0x7e {
		v.execCSI(string(v.csiBuf), b)
		v.csiBuf = v.csiBuf[:0]
		v.state = stateGround
		return
	}
	if len(v.csiBuf) < 128 {
		v.csiBuf = append(v.csiBuf, b)
	}
}

func (v *VT) execCSI(raw string, cmd byte) {
	g := v.active
	if strings.HasPrefix(raw, "?") {
		v.execDECPrivate(raw[1:], cmd)
		return
	}
	if strings.HasPrefix(raw, ">") || strings.HasPrefix(raw, "=") || strings.HasPrefix(raw, "!") {
		return
	}
	params := parseCSIParams(raw)
	arg := func(i, def int) int {
		if i < len(params) && params[i] > 0 {
			return params[i]
		}
		return def
	}
	argZero := func(i int) int {
		if i < len(params) {
			return params[i]
		}
		return 0
	}

	switch cmd {
	case 'A':
		g.row = max(g.top, g.row-arg(0, 1))
		g.wrap = false
	case 'B':
		g.row = min(g.bottom, g.row+arg(0, 1))
		g.wrap = false
	case 'C':
		g.col = min(g.cols-1, g.col+arg(0, 1))
		g.wrap = false
	case 'D':
		g.col = max(0, g.col-arg(0, 1))
		g.wrap = false
	case 'E':
		g.row = min(g.bottom, g.row+arg(0, 1))
		g.col = 0
		g.wrap = false
	case 'F':
		g.row = max(g.top, g.row-arg(0, 1))
		g.col = 0
		g.wrap = false
	case 'G':
		g.col = clampInt(arg(0, 1)-1, 0, g.cols-1)
		g.wrap = false
	case 'd':
		g.row = clampInt(arg(0, 1)-1, 0, g.rows-1)
		g.wrap = false
	case 'H', 'f':
		g.row = clampInt(arg(0, 1)-1, 0, g.rows-1)
		g.col = clampInt(arg(1, 1)-1, 0, g.cols-1)
		g.wrap = false
	case 'J':
		v.eraseDisplay(argZero(0))
	case 'K':
		v.eraseLine(argZero(0))
	case 'L':
		n := arg(0, 1)
		if g.row >= g.top && g.row <= g.bottom {
			savedTop := g.top
			g.top = g.row
			g.scrollDown(n)
			g.top = savedTop
		}
	case 'M':
		n := arg(0, 1)
		if g.row >= g.top && g.row <= g.bottom {
			savedTop := g.top
			g.top = g.row
			v.scrollActiveUp(n)
			g.top = savedTop
		}
	case 'S':
		v.scrollActiveUp(arg(0, 1))
	case 'T':
		g.scrollDown(arg(0, 1))
	case 'P':
		n := min(arg(0, 1), g.cols-g.col)
		copy(g.cells[g.row][g.col:], g.cells[g.row][g.col+n:])
		for c := g.cols - n; c < g.cols; c++ {
			g.cells[g.row][c] = cell{r: ' ', width: 1, style: v.style}
		}
		g.touch()
	case '@':
		n := min(arg(0, 1), g.cols-g.col)
		copy(g.cells[g.row][g.col+n:], g.cells[g.row][g.col:g.cols-n])
		for c := g.col; c < g.col+n; c++ {
			g.cells[g.row][c] = cell{r: ' ', width: 1, style: v.style}
		}
		g.touch()
	case 'X':
		n := min(arg(0, 1), g.cols-g.col)
		for c := g.col; c < g.col+n; c++ {
			g.cells[g.row][c] = cell{r: ' ', width: 1, style: v.style}
		}
		g.touch()
	case 'r':
		top := clampInt(arg(0, 1)-1, 0, g.rows-1)
		bot := clampInt(arg(1, g.rows)-1, 0, g.rows-1)
		if top < bot {
			g.top, g.bottom = top, bot
		} else {
			g.top, g.bottom = 0, g.rows-1
		}
		g.row, g.col, g.wrap = 0, 0, false
	case 's':
		g.savedR, g.savedC = g.row, g.col
	case 'u':
		g.row = clampInt(g.savedR, 0, g.rows-1)
		g.col = clampInt(g.savedC, 0, g.cols-1)
		g.wrap = false
	case 'm':
		v.applySGR(raw)
	}
}

func (v *VT) execDECPrivate(raw string, cmd byte) {
	set := cmd == 'h'
	if !set && cmd != 'l' {
		return
	}
	for _, part := range strings.Split(raw, ";") {
		code, err := strconv.Atoi(part)
		if err != nil {
			continue
		}
		switch code {
		case 25:
			v.showCursor = set
		case 1049, 1047, 47:
			if set {
				if code == 1049 {
					v.main.savedR, v.main.savedC = v.main.row, v.main.col
				}
				v.viewOffset = 0
				v.alt = newVTGrid(v.main.rows, v.main.cols)
				v.alt.seq = &v.contentSeq
				v.active = v.alt
			} else {
				v.active = v.main
				v.viewOffset = 0
				if code == 1049 {
					v.main.row = clampInt(v.main.savedR, 0, v.main.rows-1)
					v.main.col = clampInt(v.main.savedC, 0, v.main.cols-1)
				}
			}
			v.contentSeq++
		}
	}
}

func (v *VT) applySGR(raw string) {
	if raw == "" || raw == "0" {
		v.style = ""
		return
	}
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if !((c >= '0' && c <= '9') || c == ';' || c == ':') {
			return
		}
	}
	parts := strings.Split(raw, ";")
	if len(parts) > 0 && (parts[0] == "0" || parts[0] == "") {
		if len(parts) == 1 {
			v.style = ""
			return
		}
		v.style = "\x1b[" + raw + "m"
		return
	}
	if v.style == "" {
		v.style = "\x1b[" + raw + "m"
	} else {
		v.style += "\x1b[" + raw + "m"
		if len(v.style) > 128 {
			v.style = "\x1b[" + raw + "m"
		}
	}
}

func (v *VT) eraseDisplay(mode int) {
	g := v.active
	switch mode {
	case 0:
		v.eraseLine(0)
		for r := g.row + 1; r < g.rows; r++ {
			g.cells[r] = makeBlankRow(g.cols)
		}
	case 1:
		for r := 0; r < g.row; r++ {
			g.cells[r] = makeBlankRow(g.cols)
		}
		v.eraseLine(1)
	case 2:
		for r := range g.rows {
			g.cells[r] = makeBlankRow(g.cols)
		}
	case 3:
		for r := range g.rows {
			g.cells[r] = makeBlankRow(g.cols)
		}
		if g.scrollback {
			g.clearHistory()
			v.viewOffset = 0
		}
	}
	g.touch()
}

func (v *VT) eraseLine(mode int) {
	g := v.active
	switch mode {
	case 0:
		for c := g.col; c < g.cols; c++ {
			g.cells[g.row][c] = cell{r: ' ', width: 1}
		}
	case 1:
		for c := 0; c <= g.col && c < g.cols; c++ {
			g.cells[g.row][c] = cell{r: ' ', width: 1}
		}
	case 2:
		g.cells[g.row] = makeBlankRow(g.cols)
	}
	g.touch()
}

func (v *VT) lineFeed() {
	g := v.active
	g.wrap = false
	if g.row == g.bottom {
		v.scrollActiveUp(1)
		return
	}
	if g.row < g.rows-1 {
		g.row++
	}
}

func (v *VT) reverseIndex() {
	g := v.active
	g.wrap = false
	if g.row == g.top {
		g.scrollDown(1)
		return
	}
	if g.row > 0 {
		g.row--
	}
}

func (v *VT) putRune(r rune) {
	if !unicode.IsPrint(r) {
		return
	}
	w := runeWidth(r)
	if w == 0 {
		return
	}
	g := v.active
	if g.wrap {
		g.col = 0
		v.lineFeed()
	}
	if w == 2 && g.col == g.cols-1 {
		g.cells[g.row][g.col] = cell{r: ' ', width: 1}
		g.col = 0
		v.lineFeed()
	}
	// Clear split wide characters if overwriting half of one.
	if g.cells[g.row][g.col].width == 0 && g.col > 0 {
		g.cells[g.row][g.col-1] = cell{r: ' ', width: 1}
	}
	if g.cells[g.row][g.col].width == 2 && g.col+1 < g.cols {
		g.cells[g.row][g.col+1] = cell{r: ' ', width: 1}
	}
	g.cells[g.row][g.col] = cell{r: r, width: w, style: v.style}
	if w == 2 && g.col+1 < g.cols {
		if g.cells[g.row][g.col+1].width == 2 && g.col+2 < g.cols {
			g.cells[g.row][g.col+2] = cell{r: ' ', width: 1}
		}
		g.cells[g.row][g.col+1] = cell{r: 0, width: 0, style: v.style}
	}
	g.col += w
	if g.col >= g.cols {
		g.col = g.cols - 1
		g.wrap = true
	}
	g.touch()
}

func (v *VT) finishOSC() {
	raw := string(v.oscBuf)
	v.oscBuf = v.oscBuf[:0]
	code, payload, ok := strings.Cut(raw, ";")
	if !ok {
		return
	}
	switch code {
	case "0", "2":
		v.title = sanitizeOneLine(payload)
	case "7501":
		v.parseOSC7501(payload)
	}
}

// parseOSC7501 parses the Herdr Program Status Protocol (OSC 7501).
// Supports both bare state ("working") and key=value pairs ("state=working;summary=running tests").
func (v *VT) parseOSC7501(payload string) {
	payload = strings.TrimSpace(payload)
	if payload == "" {
		return
	}
	if !strings.Contains(payload, "=") {
		if normalized := normalizeOSCState(payload); normalized != "" {
			v.oscState = normalized
			v.oscSummary = ""
		}
		return
	}
	var state, summary string
	for _, part := range strings.Split(payload, ";") {
		k, val, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "state", "status":
			state = normalizeOSCState(val)
		case "summary", "message", "label":
			summary = sanitizeOneLine(val)
		}
	}
	if state != "" {
		v.oscState = state
		v.oscSummary = summary
	}
}

func normalizeOSCState(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "working", "running", "busy":
		return "working"
	case "blocked", "waiting", "approval", "input":
		return "blocked"
	case "done", "completed", "ready":
		return "done"
	case "idle":
		return "idle"
	case "error", "failed":
		return "error"
	default:
		return ""
	}
}

func sanitizeOneLine(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsControl(r) {
			b.WriteByte(' ')
		} else {
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

func parseCSIParams(raw string) []int {
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ";")
	out := make([]int, len(parts))
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err == nil && n >= 0 {
			out[i] = n
		}
	}
	return out
}

func runeWidth(r rune) int {
	if unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) || unicode.Is(unicode.Cf, r) {
		return 0
	}
	if isWideRune(r) {
		return 2
	}
	return 1
}

func isWideRune(r rune) bool {
	return r >= 0x1100 && (r <= 0x115f ||
		r == 0x2329 || r == 0x232a ||
		(r >= 0x2e80 && r <= 0xa4cf && r != 0x303f) ||
		(r >= 0xac00 && r <= 0xd7a3) ||
		(r >= 0xf900 && r <= 0xfaff) ||
		(r >= 0xfe10 && r <= 0xfe19) ||
		(r >= 0xfe30 && r <= 0xfe6f) ||
		(r >= 0xff00 && r <= 0xff60) ||
		(r >= 0xffe0 && r <= 0xffe6) ||
		(r >= 0x1f300 && r <= 0x1f64f) ||
		(r >= 0x1f900 && r <= 0x1f9ff) ||
		(r >= 0x20000 && r <= 0x3fffd))
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
