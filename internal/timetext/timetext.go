// Package timetext is the strict time and date text grammar: the canonical time text (ParseTime), the canonical
// date text (ParseDate), the byte cursor they read with (Scanner, also core's layout reader), and the checked
// builders every time and date construction goes through (BuildTime, NewDate). Nothing here normalizes: a part
// outside its range, a wall clock a zone skips, or one it repeats is an error, never a silently different instant.
// It answers Go values (time.Time, civil.Date) and plain errors, so the parser and core share it without the parser
// depending on core.
package timetext

import (
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jokruger/fin128/civil"
)

// MinYear and MaxYear bound a time's year. They equal a date's bounds (civil.MinYear, civil.MaxYear): every date has a
// time (its midnight UTC) and every time has a date.
const (
	MinYear = 1
	MaxYear = 9999
)

// ParseTime reads the canonical time text:
//
//	YYYY-MM-DD [ ('T' | ' ') HH:MM [ ':' SS [ '.' f{1,9} ] ] ] [ 'Z' | ±HH:MM | ±HHMM ]
//
// Every field is fixed width and every value must exist (no normalization). A text without a zone suffix is
// UTC; 'Z' and a zero offset are UTC; any other offset is a fixed zone. Anything else is an error that names
// the byte offset where reading stopped.
func ParseTime(s string) (time.Time, error) {
	p := Scanner{S: s}
	y, ok := p.Digits(4)
	if !ok {
		return time.Time{}, p.Fail("expected a 4-digit year")
	}
	if !p.Lit('-') {
		return time.Time{}, p.Fail("expected '-' after the year")
	}
	mo, ok := p.Digits(2)
	if !ok {
		return time.Time{}, p.Fail("expected a 2-digit month")
	}
	if !p.Lit('-') {
		return time.Time{}, p.Fail("expected '-' after the month")
	}
	d, ok := p.Digits(2)
	if !ok {
		return time.Time{}, p.Fail("expected a 2-digit day")
	}
	var h, mi, sec, ns int
	if p.Lit('T') || p.Lit(' ') {
		if h, ok = p.Digits(2); !ok {
			return time.Time{}, p.Fail("expected a 2-digit hour")
		}
		if !p.Lit(':') {
			return time.Time{}, p.Fail("expected ':' after the hour")
		}
		if mi, ok = p.Digits(2); !ok {
			return time.Time{}, p.Fail("expected 2-digit minutes")
		}
		if p.Lit(':') {
			if sec, ok = p.Digits(2); !ok {
				return time.Time{}, p.Fail("expected 2-digit seconds")
			}
			if p.Lit('.') {
				start := p.I
				for p.I < len(p.S) && p.I-start < 9 && IsDigit(p.S[p.I]) {
					p.I++
				}
				n := p.I - start
				if n == 0 {
					return time.Time{}, p.Fail("expected 1 to 9 fraction digits")
				}
				if p.I < len(p.S) && IsDigit(p.S[p.I]) {
					return time.Time{}, p.Fail("more than 9 fraction digits")
				}
				f, _ := strconv.Atoi(p.S[start:p.I])
				for ; n < 9; n++ {
					f *= 10
				}
				ns = f
			}
		}
	}
	loc := time.UTC
	if p.Lit('Z') {
		// UTC
	} else if p.I < len(p.S) && (p.S[p.I] == '+' || p.S[p.I] == '-') {
		off, err := p.Offset(true)
		if err != nil {
			return time.Time{}, err
		}
		loc = FixedZone(off)
	}
	if p.I != len(p.S) {
		return time.Time{}, p.Fail("unexpected text")
	}
	return BuildTime(y, mo, d, h, mi, sec, ns, loc, nil)
}

// Scanner is the cursor the grammar's parsers and core's layout reader (strptime) share. Errors carry the byte
// offset where reading stopped.
type Scanner struct {
	S string // the text read
	I int    // the byte offset of the next byte to read
}

// Fail answers the error what, at the offset where reading stopped.
func (p *Scanner) Fail(what string) error {
	return fmt.Errorf("%s at offset %d", what, p.I)
}

// Lit consumes the byte c when it is next; false (nothing consumed) otherwise.
func (p *Scanner) Lit(c byte) bool {
	if p.I < len(p.S) && p.S[p.I] == c {
		p.I++
		return true
	}
	return false
}

// Digits reads exactly n ASCII digits.
func (p *Scanner) Digits(n int) (int, bool) {
	if p.I+n > len(p.S) {
		return 0, false
	}
	v := 0
	for k := 0; k < n; k++ {
		c := p.S[p.I+k]
		if !IsDigit(c) {
			return 0, false
		}
		v = v*10 + int(c-'0')
	}
	p.I += n
	return v, true
}

// Offset reads ±HHMM, or also ±HH:MM when colon is allowed, and answers it in seconds east of UTC. The next byte
// must be the sign.
func (p *Scanner) Offset(colon bool) (int, error) {
	sign := 1
	if p.S[p.I] == '-' {
		sign = -1
	}
	p.I++
	h, ok := p.Digits(2)
	if !ok {
		return 0, p.Fail("expected a 2-digit offset hour")
	}
	if colon {
		p.Lit(':')
	}
	m, ok := p.Digits(2)
	if !ok {
		return 0, p.Fail("expected 2-digit offset minutes")
	}
	if h > 23 || m > 59 {
		return 0, p.Fail("offset out of range")
	}
	return sign * (h*3600 + m*60), nil
}

// IsDigit reports whether c is an ASCII digit.
func IsDigit(c byte) bool { return c >= '0' && c <= '9' }

// FixedZone answers the location for a fixed offset: UTC itself for zero, so `Z` and `+00:00` read alike.
func FixedZone(off int) *time.Location {
	if off == 0 {
		return time.UTC
	}
	return time.FixedZone("", off)
}

// BuildTime is the checked wall-clock builder: every part must be in range (no normalization), and the wall
// clock must name exactly one instant in loc. A clock a DST gap skips raises; a clock a DST overlap repeats
// raises unless offset (seconds east of UTC) picks one of the two. A non-nil offset that matches neither — or,
// for a zone without the ambiguity, the one instant — raises too.
func BuildTime(y, mo, d, h, mi, s, ns int, loc *time.Location, offset *int) (time.Time, error) {
	if y < MinYear || y > MaxYear {
		return time.Time{}, fmt.Errorf("year %d out of range %d..%d", y, MinYear, MaxYear)
	}
	if mo < 1 || mo > 12 {
		return time.Time{}, fmt.Errorf("month %d out of range 1..12", mo)
	}
	if dim := civil.DaysInMonth(y, civil.Month(mo)); d < 1 || d > dim {
		return time.Time{}, fmt.Errorf("day %d out of range 1..%d", d, dim)
	}
	if h < 0 || h > 23 {
		return time.Time{}, fmt.Errorf("hour %d out of range 0..23", h)
	}
	if mi < 0 || mi > 59 {
		return time.Time{}, fmt.Errorf("minute %d out of range 0..59", mi)
	}
	if s < 0 || s > 59 {
		return time.Time{}, fmt.Errorf("second %d out of range 0..59", s)
	}
	if ns < 0 || ns > 999_999_999 {
		return time.Time{}, fmt.Errorf("nanosecond %d out of range 0..999999999", ns)
	}

	wall := time.Date(y, time.Month(mo), d, h, mi, s, ns, time.UTC)
	found := WallClockInstants(y, mo, d, h, mi, s, ns, loc)
	switch {
	case len(found) == 0:
		return time.Time{}, fmt.Errorf("%s does not exist in zone %s (a daylight-saving gap)", wall.Format("2006-01-02 15:04:05"), loc)
	case offset != nil:
		for _, u := range found {
			if _, off := u.Zone(); off == *offset {
				if !InRange(u) {
					return time.Time{}, &InstantRangeError{fmt.Sprintf("%s is the instant %s, outside years %d..%d",
						wall.Format("2006-01-02 15:04:05"), u.UTC().Format(time.RFC3339Nano), MinYear, MaxYear)}
				}
				return u, nil
			}
		}
		return time.Time{}, fmt.Errorf("zone_offset %d does not match zone %s at %s", *offset, loc, wall.Format("2006-01-02 15:04:05"))
	case len(found) > 1:
		return time.Time{}, &OverlapError{fmt.Sprintf("%s occurs twice in zone %s (a daylight-saving overlap)", wall.Format("2006-01-02 15:04:05"), loc)}
	}
	if !InRange(found[0]) {
		return time.Time{}, &InstantRangeError{fmt.Sprintf("%s is the instant %s, outside years %d..%d",
			wall.Format("2006-01-02 15:04:05"), found[0].UTC().Format(time.RFC3339Nano), MinYear, MaxYear)}
	}
	return found[0], nil
}

// InRange reports whether t is a time a script can hold: its year is in MinYear…MaxYear both in its own zone and
// in UTC, so every view of it (utc(), components(), date(), the unix readings) stays in the range.
func InRange(t time.Time) bool {
	y, uy := t.Year(), t.UTC().Year()
	return y >= MinYear && y <= MaxYear && uy >= MinYear && uy <= MaxYear
}

// InstantRangeError is BuildTime's refusal of a wall clock whose instant lies outside the range in UTC (a year-1
// clock at +14:00, a year-9999 clock at -10:00): the clock is valid, the instant has no time — a conversion refuses
// it as having no counterpart.
type InstantRangeError struct{ msg string }

// Error answers the refusal's message.
func (e *InstantRangeError) Error() string { return e.msg }

// OverlapError is BuildTime's refusal of a wall clock a daylight-saving overlap repeats — the one refusal a
// zone_offset settles, which the time({…}) constructor names in its hint.
type OverlapError struct{ msg string }

// Error answers the refusal's message.
func (e *OverlapError) Error() string { return e.msg }

// WallClockInstants answers the instants whose wall clock in loc reads (y..ns), earliest first: none in a DST
// gap, two in an overlap, one otherwise. The parts must already be in range.
func WallClockInstants(y, mo, d, h, mi, s, ns int, loc *time.Location) []time.Time {
	wall := time.Date(y, time.Month(mo), d, h, mi, s, ns, time.UTC)
	matches := func(u time.Time) bool {
		uy, um, ud := u.Date()
		uh, umi, us := u.Clock()
		return uy == y && int(um) == mo && ud == d && uh == h && umi == mi && us == s
	}
	// wall shifted back by each offset loc uses around it; a zone changes offset at most once in any short span,
	// so the offsets in force a day and a half either side are every candidate there is
	var found []time.Time
	seen := map[int]bool{}
	for _, probe := range []time.Time{wall.Add(-36 * time.Hour), wall, wall.Add(36 * time.Hour)} {
		_, off := probe.In(loc).Zone()
		if seen[off] {
			continue
		}
		seen[off] = true
		u := wall.Add(-time.Duration(off) * time.Second).In(loc)
		if matches(u) {
			found = append(found, u)
		}
	}
	slices.SortFunc(found, func(a, b time.Time) int { return a.Compare(b) })
	return found
}

// ParseDate reads the canonical date text: exactly YYYY-MM-DD, every field fixed width, the day must exist.
func ParseDate(s string) (civil.Date, error) {
	p := Scanner{S: s}
	y, ok := p.Digits(4)
	if !ok {
		return civil.Date{}, p.Fail("expected a 4-digit year")
	}
	if !p.Lit('-') {
		return civil.Date{}, p.Fail("expected '-' after the year")
	}
	m, ok := p.Digits(2)
	if !ok {
		return civil.Date{}, p.Fail("expected a 2-digit month")
	}
	if !p.Lit('-') {
		return civil.Date{}, p.Fail("expected '-' after the month")
	}
	d, ok := p.Digits(2)
	if !ok {
		return civil.Date{}, p.Fail("expected a 2-digit day")
	}
	if p.I != len(p.S) {
		return civil.Date{}, p.Fail("unexpected text (a date has no clock or zone)")
	}
	return NewDate(y, m, d)
}

// NewDate is the checked (y, m, d) constructor: every part in range, nothing normalizes.
func NewDate(y, m, d int) (civil.Date, error) {
	if y < civil.MinYear || y > civil.MaxYear {
		return civil.Date{}, fmt.Errorf("year %d out of range %d..%d", y, civil.MinYear, civil.MaxYear)
	}
	if m < 1 || m > 12 {
		return civil.Date{}, fmt.Errorf("month %d out of range 1..12", m)
	}
	if dim := civil.DaysInMonth(y, civil.Month(m)); d < 1 || d > dim {
		return civil.Date{}, fmt.Errorf("day %d out of range 1..%d", d, dim)
	}
	r, _ := civil.New(y, civil.Month(m), d)
	return r, nil
}
