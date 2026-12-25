// Package strconv is the part of Go's package strconv that scripts can use.
package strconv

// Itoa returns the decimal digits of i.
func Itoa(i int) string {
	u := uint(i)
	if i < 0 {
		u = -u
	}
	var digits [20]byte
	at := len(digits)
	for {
		at--
		digits[at] = byte('0' + u%10)
		u /= 10
		if u == 0 {
			break
		}
	}
	if i < 0 {
		at--
		digits[at] = '-'
	}
	return string(digits[at:])
}
