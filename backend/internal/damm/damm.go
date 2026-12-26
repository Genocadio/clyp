// Package damm implements the Damm check digit (H. Michael Damm, 2004). It
// catches every single-digit error and every adjacent transposition, the two
// most common mistakes when people type or read out a numeric code.
package damm

// table is the totally anti-symmetric quasigroup of order 10 from Damm's thesis.
var table = [10][10]byte{
	{0, 3, 1, 7, 5, 9, 8, 6, 4, 2},
	{7, 0, 9, 2, 1, 5, 4, 8, 6, 3},
	{4, 2, 0, 6, 8, 7, 1, 3, 5, 9},
	{1, 7, 5, 0, 9, 8, 3, 4, 2, 6},
	{6, 1, 2, 3, 0, 4, 5, 9, 7, 8},
	{3, 6, 7, 4, 2, 0, 9, 5, 8, 1},
	{5, 8, 6, 9, 7, 2, 0, 1, 3, 4},
	{8, 9, 4, 5, 3, 6, 2, 0, 1, 7},
	{9, 4, 3, 8, 6, 1, 7, 2, 0, 5},
	{2, 5, 8, 1, 4, 3, 6, 7, 9, 0},
}

// interim runs the digits through the table; ok is false for a non-digit.
func interim(digits string) (byte, bool) {
	var state byte
	for i := 0; i < len(digits); i++ {
		c := digits[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		state = table[state][c-'0']
	}
	return state, true
}

// CheckDigit returns the digit to append to digits, or false when digits is
// empty or holds anything but ASCII digits.
func CheckDigit(digits string) (byte, bool) {
	if digits == "" {
		return 0, false
	}
	state, ok := interim(digits)
	return '0' + state, ok
}

// Append returns digits followed by their check digit.
func Append(digits string) (string, bool) {
	check, ok := CheckDigit(digits)
	if !ok {
		return "", false
	}
	return digits + string(check), true
}

// Valid reports whether code (digits plus check digit) is all digits and its
// check digit matches.
func Valid(code string) bool {
	if len(code) < 2 {
		return false
	}
	state, ok := interim(code)
	return ok && state == 0
}
