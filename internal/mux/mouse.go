package mux

import "strconv"

// SGR mouse button codes used by the mux TUI.
const (
	mouseButtonLeft = 0
	mouseWheelUp    = 64
	mouseWheelDown  = 65
)

// parseSGRMouse parses one xterm SGR mouse report: ESC [ < b ; col ; row M/m.
// col and row are 1-based terminal coordinates. release is true for the
// lowercase 'm' release event.
func parseSGRMouse(data []byte) (button, col, row int, release bool, ok bool) {
	if len(data) < 8 || data[0] != 0x1b || data[1] != '[' || data[2] != '<' {
		return 0, 0, 0, false, false
	}
	final := data[len(data)-1]
	if final != 'M' && final != 'm' {
		return 0, 0, 0, false, false
	}
	parts := splitSemicolon(string(data[3 : len(data)-1]))
	if len(parts) != 3 {
		return 0, 0, 0, false, false
	}
	btn, err1 := strconv.Atoi(parts[0])
	c, err2 := strconv.Atoi(parts[1])
	r, err3 := strconv.Atoi(parts[2])
	if err1 != nil || err2 != nil || err3 != nil || btn < 0 || c <= 0 || r <= 0 {
		return 0, 0, 0, false, false
	}
	return btn, c, r, final == 'm', true
}

func splitSemicolon(s string) []string {
	var parts []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == ';' {
			parts = append(parts, s[start:i])
			start = i + 1
		}
	}
	parts = append(parts, s[start:])
	return parts
}

// sgrMouseSequence builds an SGR mouse report (used by tests and helpers).
func sgrMouseSequence(button, col, row int, release bool) []byte {
	final := byte('M')
	if release {
		final = 'm'
	}
	out := make([]byte, 0, 24)
	out = append(out, 0x1b, '[', '<')
	out = strconv.AppendInt(out, int64(button), 10)
	out = append(out, ';')
	out = strconv.AppendInt(out, int64(col), 10)
	out = append(out, ';')
	out = strconv.AppendInt(out, int64(row), 10)
	out = append(out, final)
	return out
}
