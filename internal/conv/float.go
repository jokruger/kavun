package conv

import "strconv"

// ParseFloat reads s as a float the way decimal text is read: an optional sign, digits with an optional fraction
// (`1`, `1.5`, `.5`, `1.`), an optional exponent in either case (`1e3`, `1E-3`); or `inf` / `infinity` / `nan` in
// any case, the infinities with an optional sign. No underscores, no hex floats, no surrounding space: text is
// data, not a Go literal. A value out of float range is refused too (ok false).
func ParseFloat(s string) (float64, bool) {
	if !isFloatText(s) {
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	return f, err == nil
}

// isFloatText reports whether s is the decimal grammar ParseFloat reads, or starts (after an optional sign) with a
// letter: a spelling of inf / nan, which strconv.ParseFloat decides alone.
func isFloatText(s string) bool {
	i := 0
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		i++
	}
	if i < len(s) && s[i]|0x20 >= 'a' && s[i]|0x20 <= 'z' {
		return true
	}
	digits := 0
	for i < len(s) && isDigit(s[i]) {
		i++
		digits++
	}
	if i < len(s) && s[i] == '.' {
		i++
		for i < len(s) && isDigit(s[i]) {
			i++
			digits++
		}
	}
	if digits == 0 {
		return false
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		i++
		if i < len(s) && (s[i] == '+' || s[i] == '-') {
			i++
		}
		exp := 0
		for i < len(s) && isDigit(s[i]) {
			i++
			exp++
		}
		if exp == 0 {
			return false
		}
	}
	return i == len(s)
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }
