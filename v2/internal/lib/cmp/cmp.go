// Package cmp is the part of Go's package cmp that scripts can use.
package cmp

type Ordered interface {
	~int | ~int8 | ~int16 | ~int32 | ~int64 | ~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64 | ~float32 | ~float64 | ~string
}

// Compare returns -1 if x < y, 0 if they are equal and 1 if x > y. A NaN is
// less than any number and equals NaN.
func Compare[T Ordered](x, y T) int {
	if x < y {
		return -1
	}
	if x > y {
		return 1
	}
	if x == y {
		return 0
	}
	if x == x {
		return 1
	}
	if y == y {
		return -1
	}
	return 0
}

// Less reports whether x < y, where NaN is less than any number.
func Less[T Ordered](x, y T) bool { return x < y || x != x && y == y }
