package workspace

import (
	"bufio"
	"io"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	deskUp rune = -1 - iota
	deskDown
	deskLeft
	deskRight
	deskHome
	deskEnd
	deskDelete
	deskPaste
	deskMouse
)

type deskMouseEvent struct {
	button  int
	col     int
	row     int
	release bool
}

type deskKey struct {
	value  rune
	paste  string
	notice string
	mouse  deskMouseEvent
}

// Leave type-ahead in the actual terminal when the desk hands it to a shell.
type deskTerminalReader struct{ io.Reader }

func (r deskTerminalReader) Read(p []byte) (int, error) {
	return r.Reader.Read(p[:min(1, len(p))])
}

func readDeskKey(in *bufio.Reader, fd int) (deskKey, error) {
	r, n, err := in.ReadRune()
	if err != nil {
		return deskKey{}, err
	}
	if r == utf8.RuneError && n == 1 {
		return deskKey{notice: "Invalid UTF-8 input"}, nil
	}
	if r != '\x1b' {
		return deskKey{value: r}, nil
	}
	prefix, ready, err := readDeskEscapeByte(in, fd)
	if err != nil {
		return deskKey{}, err
	}
	if !ready || prefix == '\r' || prefix == '\n' {
		// Some terminals encode a modified Enter with an Escape prefix.
		return deskKey{value: r}, nil
	}
	if prefix != '[' && prefix != 'O' {
		return deskKey{value: r}, in.UnreadByte()
	}
	// Consume a complete control sequence; keep only the prefixes used here.
	var seq [32]byte
	size := 0
	for {
		b, ready, err := readDeskEscapeByte(in, fd)
		if err != nil {
			return deskKey{}, err
		}
		if !ready {
			return deskKey{}, nil
		}
		if b == '\x1b' || b < 0x20 || b == 0x7f {
			// A new key or control key may follow an unfinished terminal sequence.
			return deskKey{}, in.UnreadByte()
		}
		if size < len(seq) {
			seq[size] = b
		}
		size = min(size+1, len(seq)+1)
		if b >= 0x40 && b <= 0x7e {
			break
		}
	}
	if size > len(seq) {
		return deskKey{}, nil
	}
	if prefix == '[' && size >= 6 && seq[0] == '<' && (seq[size-1] == 'M' || seq[size-1] == 'm') {
		if ev, ok := parseSGRMouse(string(seq[1:size-1]), seq[size-1] == 'm'); ok {
			return deskKey{value: deskMouse, mouse: ev}, nil
		}
		return deskKey{}, nil
	}
	var key rune
	switch string(seq[:size]) {
	case "A":
		key = deskUp
	case "B":
		key = deskDown
	case "C":
		key = deskRight
	case "D":
		key = deskLeft
	case "H", "1~":
		key = deskHome
	case "F", "4~":
		key = deskEnd
	case "3~":
		key = deskDelete
	case "200~":
		return readDeskPaste(in)
	}
	return deskKey{value: key}, nil
}

func readDeskEscapeByte(in *bufio.Reader, fd int) (byte, bool, error) {
	if in.Buffered() == 0 {
		ready, err := waitForDeskEscapeByte(fd)
		if err != nil || !ready {
			return 0, false, err
		}
	}
	b, err := in.ReadByte()
	return b, err == nil, err
}

func readDeskPaste(in *bufio.Reader) (deskKey, error) {
	const end = "\x1b[201~"
	// A CRLF pair can occupy twice the room of a normalized newline.
	const maxRawPaste = 2 * maxDiscussionBytes
	var paste strings.Builder
	matched, tooLarge := 0, false
	appendText := func(text string) {
		if paste.Len()+len(text) > maxRawPaste {
			tooLarge = true
		}
		if !tooLarge {
			paste.WriteString(text)
		}
	}
	for {
		b, err := in.ReadByte()
		if err != nil {
			return deskKey{}, err
		}
		if b != end[matched] && matched != 0 {
			appendText(end[:matched])
			matched = 0
		}
		if b == end[matched] {
			matched++
			if matched == len(end) {
				break
			}
		} else {
			appendText(string([]byte{b}))
		}
	}
	text := strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(paste.String())
	switch {
	case tooLarge || len(text) > maxDiscussionBytes:
		return deskKey{value: deskPaste, notice: "Paste exceeds the message limit"}, nil
	case !validDiscussionText(text):
		return deskKey{value: deskPaste, notice: "Paste contains invalid UTF-8 or terminal controls"}, nil
	default:
		return deskKey{value: deskPaste, paste: text}, nil
	}
}

func parseSGRMouse(body string, release bool) (deskMouseEvent, bool) {
	parts := strings.Split(body, ";")
	if len(parts) != 3 {
		return deskMouseEvent{}, false
	}
	nums := [3]int{}
	for i, part := range parts {
		if part == "" {
			return deskMouseEvent{}, false
		}
		for j := 0; j < len(part); j++ {
			if part[j] < '0' || part[j] > '9' {
				return deskMouseEvent{}, false
			}
		}
		v, err := strconv.Atoi(part)
		if err != nil || v < 0 {
			return deskMouseEvent{}, false
		}
		nums[i] = v
	}
	if nums[1] < 1 || nums[2] < 1 {
		return deskMouseEvent{}, false
	}
	return deskMouseEvent{button: nums[0], col: nums[1], row: nums[2], release: release}, true
}

func validDiscussionText(value string) bool {
	if !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return false
		}
	}
	return true
}
