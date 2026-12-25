// Package strings is the part of Go's package strings that scripts can use. It
// is written as a script, so its work is metered like any other.
package strings

// Index returns the position of the first sub in s, or -1.
func Index(s, sub string) int {
	if len(sub) == 0 {
		return 0
	}
	first := sub[0]
	for i := 0; i <= len(s)-len(sub); i++ {
		if s[i] == first && s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

// Contains reports whether sub is in s.
func Contains(s, sub string) bool { return Index(s, sub) >= 0 }

// HasPrefix reports whether s begins with prefix.
func HasPrefix(s, prefix string) bool { return len(s) >= len(prefix) && s[:len(prefix)] == prefix }

// HasSuffix reports whether s ends with suffix.
func HasSuffix(s, suffix string) bool {
	return len(s) >= len(suffix) && s[len(s)-len(suffix):] == suffix
}

// Split returns the parts of s between separators. An empty separator splits s
// into characters.
func Split(s, sep string) []string {
	parts := []string{}
	if sep == "" {
		from := 0
		for i := range s {
			if i > 0 {
				parts = append(parts, s[from:i])
				from = i
			}
		}
		if len(s) > 0 {
			parts = append(parts, s[from:])
		}
		return parts
	}
	for {
		i := Index(s, sep)
		if i < 0 {
			return append(parts, s)
		}
		parts = append(parts, s[:i])
		s = s[i+len(sep):]
	}
}

// Join puts the parts together, with sep between them.
func Join(parts []string, sep string) string {
	size := 0
	for _, p := range parts {
		size += len(p) + len(sep)
	}
	out := make([]byte, 0, size)
	for i, p := range parts {
		if i > 0 {
			out = append(out, sep...)
		}
		out = append(out, p...)
	}
	return string(out)
}

// Repeat returns count copies of s.
func Repeat(s string, count int) string {
	if count < 0 {
		panic("strings: negative Repeat count")
	}
	if len(s) == 0 {
		return ""
	}
	out := []byte{}
	for range count {
		out = append(out, s...)
	}
	return string(out)
}
