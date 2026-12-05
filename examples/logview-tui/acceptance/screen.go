package main

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Reconstruct the fixed grid, including alternate buffers and ConPTY's incremental cursor updates.
type screen struct {
	cols, rows, x, y, savedX, savedY int
	cells, primary                   [][]string
	pending                          []byte
	title                            string
	alt, cursor                      bool
}

func grid(cols, rows int) [][]string {
	cells := make([][]string, rows)
	for i := range cells {
		cells[i] = make([]string, cols)
	}
	return cells
}
func newScreen(cols, rows int) *screen {
	return &screen{cols: cols, rows: rows, cells: grid(cols, rows), cursor: true}
}
func (s *screen) resize(cols, rows int) {
	next := grid(cols, rows)
	for y := 0; y < min(rows, s.rows); y++ {
		copy(next[y], s.cells[y])
	}
	s.cols, s.rows, s.cells = cols, rows, next
	s.x, s.y = min(s.x, cols-1), min(s.y, rows-1)
}
func (s *screen) view() string {
	var b strings.Builder
	for _, row := range s.cells {
		for _, cell := range row {
			if cell == "" {
				b.WriteByte(' ')
			} else if cell != "\x00" {
				b.WriteString(cell)
			}
		}
		b.WriteByte('\n')
	}
	return b.String()
}
func (s *screen) newline() {
	if s.y == s.rows-1 {
		copy(s.cells, s.cells[1:])
		s.cells[s.y] = make([]string, s.cols)
	} else {
		s.y++
	}
}
func (s *screen) put(r rune) {
	if unicode.Is(unicode.Mn, r) || r == 0x200d {
		x := min(s.x-1, s.cols-1)
		if x >= 0 && s.cells[s.y][x] == "\x00" {
			x--
		}
		if x >= 0 {
			s.cells[s.y][x] += string(r)
		}
		return
	}
	width := 1
	if unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul) || r >= 0x1f300 && r <= 0x1faff || r >= 0xff01 && r <= 0xff60 {
		width = 2
	}
	if s.x+width > s.cols {
		s.x = 0
		s.newline()
	}
	s.cells[s.y][s.x] = string(r)
	if width == 2 {
		s.cells[s.y][s.x+1] = "\x00"
	}
	s.x += width
}
func (s *screen) feed(data []byte) {
	s.pending = append(s.pending, data...)
	p := s.pending
	for len(p) > 0 {
		switch p[0] {
		case 27:
			n := s.escape(p)
			if n == 0 {
				s.pending = append(s.pending[:0], p...)
				return
			}
			p = p[n:]
		case '\r':
			s.x = 0
			p = p[1:]
		case '\n', '\v', '\f':
			s.newline()
			p = p[1:]
		case '\b':
			s.x = max(0, s.x-1)
			p = p[1:]
		case '\t':
			s.x = min(s.cols-1, (s.x/8+1)*8)
			p = p[1:]
		default:
			if p[0] < 32 || p[0] == 127 {
				p = p[1:]
				continue
			}
			if !utf8.FullRune(p) {
				s.pending = append(s.pending[:0], p...)
				return
			}
			r, n := utf8.DecodeRune(p)
			s.put(r)
			p = p[n:]
		}
	}
	s.pending = s.pending[:0]
}
func (s *screen) escape(p []byte) int {
	if len(p) < 2 {
		return 0
	}
	switch p[1] {
	case '[':
		for i := 2; i < len(p); i++ {
			if p[i] >= 0x40 && p[i] <= 0x7e {
				s.csi(string(p[2:i]), p[i])
				return i + 1
			}
		}
		return 0
	case ']', 'P', '_', '^':
		for i := 2; i < len(p); i++ {
			if p[i] == 7 {
				s.osc(p[1], string(p[2:i]))
				return i + 1
			}
			if p[i] == 27 && i+1 < len(p) && p[i+1] == '\\' {
				s.osc(p[1], string(p[2:i]))
				return i + 2
			}
		}
		return 0
	case '(', ')', '%':
		if len(p) < 3 {
			return 0
		}
		return 3
	case '7':
		s.savedX, s.savedY = s.x, s.y
	case '8':
		s.x, s.y = s.savedX, s.savedY
	case 'D':
		s.newline()
	case 'E':
		s.x = 0
		s.newline()
	case 'c':
		s.cells = grid(s.cols, s.rows)
		s.x, s.y = 0, 0
	}
	return 2
}
func (s *screen) csi(raw string, end byte) {
	if strings.HasPrefix(raw, "?") {
		if end == 'h' || end == 'l' {
			for _, mode := range strings.Split(raw[1:], ";") {
				switch mode {
				case "25":
					s.cursor = end == 'h'
				case "47", "1047", "1049":
					if end == 'h' && !s.alt {
						s.primary = s.cells
						s.cells = grid(s.cols, s.rows)
						s.savedX, s.savedY = s.x, s.y
						s.x, s.y = 0, 0
						s.alt = true
					}
					if end == 'l' && s.alt {
						s.cells = grid(s.cols, s.rows)
						for y := 0; y < min(s.rows, len(s.primary)); y++ {
							copy(s.cells[y], s.primary[y])
						}
						s.x, s.y = s.savedX, s.savedY
						s.alt = false
					}
				}
			}
		}
		return
	}
	params := strings.Split(raw, ";")
	at := func(i int) int {
		if i >= len(params) {
			return 0
		}
		n, _ := strconv.Atoi(params[i])
		return n
	}
	n := max(1, at(0))
	x := min(s.x, s.cols-1)
	row := s.cells[s.y]
	switch end {
	case 'H', 'f':
		s.y, s.x = n-1, max(1, at(1))-1
	case 'A':
		s.y -= n
	case 'B', 'e':
		s.y += n
	case 'C', 'a':
		s.x = x + n
	case 'D':
		s.x = x - n
	case 'E':
		s.y += n
		s.x = 0
	case 'F':
		s.y -= n
		s.x = 0
	case 'G', '`':
		s.x = n - 1
	case 'd':
		s.y = n - 1
	case 's':
		s.savedX, s.savedY = s.x, s.y
	case 'u':
		s.x, s.y = s.savedX, s.savedY
	case 'J':
		switch at(0) {
		case 0:
			clear(row[x:])
			for y := s.y + 1; y < s.rows; y++ {
				clear(s.cells[y])
			}
		case 1:
			clear(row[:x+1])
			for y := 0; y < s.y; y++ {
				clear(s.cells[y])
			}
		case 2:
			s.cells = grid(s.cols, s.rows)
		}
	case 'K':
		switch at(0) {
		case 0:
			clear(row[x:])
		case 1:
			clear(row[:x+1])
		case 2:
			clear(row)
		}
	case 'X':
		clear(row[x:min(s.cols, x+n)])
	case 'P':
		n = min(n, s.cols-x)
		copy(row[x:], row[x+n:])
		clear(row[s.cols-n:])
	case '@':
		n = min(n, s.cols-x)
		copy(row[x+n:], row[x:])
		clear(row[x : x+n])
	case 'S':
		n = min(n, s.rows)
		copy(s.cells, s.cells[n:])
		for y := s.rows - n; y < s.rows; y++ {
			s.cells[y] = make([]string, s.cols)
		}
	case 'T':
		n = min(n, s.rows)
		copy(s.cells[n:], s.cells)
		for y := 0; y < n; y++ {
			s.cells[y] = make([]string, s.cols)
		}
	case 'L':
		n = min(n, s.rows-s.y)
		copy(s.cells[s.y+n:], s.cells[s.y:])
		for y := s.y; y < s.y+n; y++ {
			s.cells[y] = make([]string, s.cols)
		}
	case 'M':
		n = min(n, s.rows-s.y)
		copy(s.cells[s.y:], s.cells[s.y+n:])
		for y := s.rows - n; y < s.rows; y++ {
			s.cells[y] = make([]string, s.cols)
		}
	}
	s.x, s.y = min(max(0, s.x), s.cols-1), min(max(0, s.y), s.rows-1)
}
func (s *screen) state() string { return fmt.Sprintf("alternate=%t cursor=%t", s.alt, s.cursor) }

func (s *screen) osc(kind byte, value string) {
	if kind != '\x5d' {
		return
	}
	code, text, ok := strings.Cut(value, ";")
	if ok && (code == "0" || code == "2") {
		s.title = text
	}
}
