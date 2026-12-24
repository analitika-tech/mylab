package playbooks

import "time"

// SetNow makes s take the time from now.
func SetNow(s *Service, now func() time.Time) {
	s.now = now
}

// Offsets returns the offsets in text of the positions, each a line and a
// column, as Validate finds them: with one source, in the order given.
func Offsets(text string, positions [][2]int) []int {
	src := newSource(text)
	offsets := make([]int, len(positions))
	for i, p := range positions {
		offsets[i] = src.offset(p[0], p[1])
	}
	return offsets
}

// Positions returns the positions in text of the offsets, each a line and
// a column, as Validate finds them: with one source, in the order given.
func Positions(text string, offsets []int) [][2]int {
	src := newSource(text)
	positions := make([][2]int, len(offsets))
	for i, o := range offsets {
		line, column := src.position(o)
		positions[i] = [2]int{line, column}
	}
	return positions
}
