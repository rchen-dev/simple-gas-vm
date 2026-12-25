// Package slices is the part of Go's package slices that scripts can use. It is
// written as a script, so its work is metered like any other.
package slices

import "cmp"

// short is the length up to which inserting beats merging.
const short = 8

// Sort sorts numbers or strings in ascending order.
func Sort[S ~[]E, E cmp.Ordered](x S) {
	for from := 0; from < len(x); from += short {
		part := x[from:min(from+short, len(x))]
		for i := 1; i < len(part); i++ {
			v := part[i]
			j := i
			for ; j > 0 && cmp.Less(v, part[j-1]); j-- {
				part[j] = part[j-1]
			}
			part[j] = v
		}
	}
	if len(x) <= short {
		return
	}
	from, to := []E(x), make([]E, len(x))
	for size := short; size < len(x); size *= 2 {
		for at := 0; at < len(x); at += 2 * size {
			mid := min(at+size, len(x))
			end := min(mid+size, len(x))
			i, j := at, mid
			for k := at; k < end; k++ {
				if i < mid && (j == end || !cmp.Less(from[j], from[i])) {
					to[k] = from[i]
					i++
				} else {
					to[k] = from[j]
					j++
				}
			}
		}
		from, to = to, from
	}
	if &from[0] != &x[0] {
		copy(x, from)
	}
}

// SortFunc sorts by a function that returns a negative number if a comes before
// b, and a positive one if it comes after. Equal elements keep their order.
func SortFunc[S ~[]E, E any](x S, cmp func(a, b E) int) {
	for from := 0; from < len(x); from += short {
		part := x[from:min(from+short, len(x))]
		for i := 1; i < len(part); i++ {
			v := part[i]
			j := i
			for ; j > 0 && cmp(v, part[j-1]) < 0; j-- {
				part[j] = part[j-1]
			}
			part[j] = v
		}
	}
	if len(x) <= short {
		return
	}
	from, to := []E(x), make([]E, len(x))
	for size := short; size < len(x); size *= 2 {
		for at := 0; at < len(x); at += 2 * size {
			mid := min(at+size, len(x))
			end := min(mid+size, len(x))
			i, j := at, mid
			for k := at; k < end; k++ {
				if i < mid && (j == end || cmp(from[j], from[i]) >= 0) {
					to[k] = from[i]
					i++
				} else {
					to[k] = from[j]
					j++
				}
			}
		}
		from, to = to, from
	}
	if &from[0] != &x[0] {
		copy(x, from)
	}
}

// SortStableFunc is the same as SortFunc here.
func SortStableFunc[S ~[]E, E any](x S, cmp func(a, b E) int) { SortFunc(x, cmp) }

// Index returns the position of the first v in s, or -1.
func Index[S ~[]E, E comparable](s S, v E) int {
	for i := range s {
		if s[i] == v {
			return i
		}
	}
	return -1
}

// IndexFunc returns the position of the first element for which f is true, or -1.
func IndexFunc[S ~[]E, E any](s S, f func(E) bool) int {
	for i := range s {
		if f(s[i]) {
			return i
		}
	}
	return -1
}

// Contains reports whether v is in s.
func Contains[S ~[]E, E comparable](s S, v E) bool { return Index(s, v) >= 0 }

// ContainsFunc reports whether f is true for an element of s.
func ContainsFunc[S ~[]E, E any](s S, f func(E) bool) bool { return IndexFunc(s, f) >= 0 }

// Reverse reverses the order of the elements.
func Reverse[S ~[]E, E any](s S) {
	for i, j := 0, len(s)-1; i < j; i, j = i+1, j-1 {
		s[i], s[j] = s[j], s[i]
	}
}

// Min returns the smallest element. It fails if x is empty.
func Min[S ~[]E, E cmp.Ordered](x S) E {
	if len(x) == 0 {
		panic("slices.Min: empty list")
	}
	m := x[0]
	for i := 1; i < len(x); i++ {
		m = min(m, x[i])
	}
	return m
}

// Max returns the largest element. It fails if x is empty.
func Max[S ~[]E, E cmp.Ordered](x S) E {
	if len(x) == 0 {
		panic("slices.Max: empty list")
	}
	m := x[0]
	for i := 1; i < len(x); i++ {
		m = max(m, x[i])
	}
	return m
}
