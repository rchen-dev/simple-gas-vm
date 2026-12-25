// Package lang holds scripts like package golden, for strings, maps, function
// values and the packages that scripts can import.
package lang

import (
	"cmp"
	"math"
	"slices"
	"strconv"
	"strings"
)

type kind string

type key struct {
	name string
	x, y int
	f    float32
}

type item struct {
	name  string
	score int
	tags  []string
}

const (
	red   kind = "red"
	green kind = "green"
	blue  kind = "blue"
)

var (
	table  = [...]float32{0.5, -1, 2: 7, 0.25}
	grid   = [3][4]int8{{1, 2}, 2: {3: -4}}
	names  = []string{"zero", "one", "", "three"}
	items  = [...]item{{name: "a", score: 3}, {"b", 4, nil}, {}}
	sparse = []uint16{5: 9, 1, 2: 65535}
	seen   = map[string]int{}
	double = func(x int) int { return x * 2 }
	hooks  []func(int) int
	rows   = [][]int{{1, 2}, {3}, nil, {4, 5, 6}}
	lists  = [...]item{{"t", 1, []string{"u", "v"}}, {"w", 2, nil}}
	longer = "abcdefghijklmnopqrstuvwxyz0123456789 abcdefghijklmnopqrstuvwxyz0123456789"
)

func word(a int) string {
	s := ""
	for i := range 5 {
		s += string(rune('a' + (a>>i)&15))
	}
	return s
}

func Strings(a, b int) string {
	s, t := word(a), word(b)
	out := s + "-" + t
	if s < t {
		out += "<"
	}
	if s >= t {
		out += ">="
	}
	if s == t || s != out[:5] {
		out += "="
	}
	n := a & 3
	out += s[n:] + t[:n] + s[n:n+1]
	for i, c := range "aé世\xff界" {
		out += strconv.Itoa(i) + string(c)
	}
	for i := range "é世" {
		out += strconv.Itoa(i)
	}
	n = 0
	for range "é世" {
		n++
	}
	return out + strconv.Itoa(n+len(out)) + max(s, t, "m") + min(s, t)
}

func Convert(a, b int) string {
	bytes := []byte(word(a) + "é\xffz")
	bytes[b&3] = 'X'
	runes := []rune(string(bytes))
	runes = append(runes, rune(b), 0x10FFFF+1, -5, 0xD800)
	bytes = append(bytes, "tail"...)
	n := copy(bytes[1:], "HEAD")
	var none []byte
	return string(runes) + string(bytes) + strconv.Itoa(n+len(runes)) + string(none) + string(rune(a)) + string(kind("k"))
}

func Maps(a, b int) int {
	m := map[int]int{1: a, 2: b}
	for i := range 40 {
		m[i*a&63] += i
		if i%3 == 0 {
			delete(m, i*b&63)
		}
	}
	n := len(m)
	for k, v := range m {
		n += k * v
	}
	for k := range m {
		if k&1 == 0 {
			delete(m, k)
		}
	}
	for range m {
		n++
	}
	v, ok := m[a&63]
	if ok {
		n += v
	}
	clear(m)
	m[3]++
	var none map[int]string
	return n*10 + len(m) + len(none[4]) + len(none)
}

func Keys(a, b int) int {
	m := map[key][]int{}
	for i := range 30 {
		k := key{word(i * a & 7), i & 1, b & i, float32(i&1) * -0.0}
		m[k] = append(m[k], i)
	}
	n := 0
	for k, v := range m {
		n += len(k.name)*k.y + len(v)*len(v) + v[0]*k.x
	}
	zero := map[float64]int{0: 1}
	negative := 0.0
	negative = -negative
	zero[negative]++
	nan := math.NaN()
	zero[nan] = 5
	zero[nan] = 6
	_, ok := zero[nan]
	if ok {
		return -1
	}
	p, q := new(int), new(int)
	pointers := map[*int]int{p: 1, q: 2, nil: 3}
	pointers[p] += 10
	pairs := map[[2]string]bool{{"a", "b"}: true}
	if pairs[[2]string{"a", "b"}] && !pairs[[2]string{"b", "a"}] {
		n += 1000
	}
	return n + zero[0]*100 + len(zero)*7 + pointers[p]*pointers[q] + pointers[nil]
}

// Grow changes a map while it loops over it. Go does not say which new entries
// the loop sees, so only the old ones count.
func Grow(a, b int) int {
	m := map[int]int{}
	for i := range 20 {
		m[i] = a + i
	}
	n := 0
	for k, v := range m {
		if k >= 20 {
			continue
		}
		n += v
		delete(m, k)
		for j := range 5 {
			m[100+k*5+j] = b
		}
	}
	return n + len(m)
}

func Closures(a, b int) int {
	total := 0
	add := func(k int) int { total += k; return total }
	var fs []func() int
	for i := range 4 {
		fs = append(fs, func() int { i += a; return add(i) })
	}
	for _, f := range fs {
		f()
		f()
	}
	var fib func(n int) int
	fib = func(n int) int {
		if n < 2 {
			return n
		}
		return fib(n-1) + fib(n-2)
	}
	counter := func() func() int {
		n := b
		return func() int { n++; return n }
	}
	c, d := counter(), counter()
	c()
	op := double
	if b&1 == 0 {
		op = func(x int) int { return x - total }
	}
	var none func()
	if none == nil && op != nil {
		total += c()*2 + d()
	}
	return total + fib(a&7) + op(b) + apply(fib, 5) + apply(double, a)
}

func apply(f func(int) int, x int) int { return f(x) }

func (i *item) raise(n int)   { i.score += n }
func (i item) more(n int) int { return i.score + n }

func Methods(a, b int) int {
	x := item{name: "x", score: a}
	raise, more := x.raise, x.more
	raise(b)
	f := item.more
	g := (*item).raise
	g(&x, 5)
	h := math.Abs
	return x.score + more(1)*3 + f(x, 2)*5 + int(h(float64(a%1000)))
}

func State(a, b int) int {
	seen[word(a)] += b
	seen["calls"]++
	hooks = append(hooks, func(x int) int { return x + a })
	if len(hooks) > 9 {
		hooks = hooks[5:]
	}
	n := b
	for _, h := range hooks {
		n = h(n) ^ 5
	}
	return n + seen["calls"] + seen[word(a)] + len(seen)
}

func Tables(a, b int) float64 {
	table[a&3] += float32(b & 7)
	grid[b%3&1][a&3]++
	n := float64(len(names[a&3])) + float64(sparse[b&5]) + float64(items[1].score+len(items[0].name))
	for _, w := range table {
		n = n*2 + float64(w)
	}
	for _, row := range grid {
		for _, v := range row {
			n += float64(v)
		}
	}
	rows[a&3] = append(rows[a&3], b)
	for _, row := range rows {
		for i, v := range row {
			n += float64(i * v)
		}
	}
	names = append(names, "more", lists[0].tags[1])
	return n + float64(len(names)+len(sparse)+cap(sparse))
}

func Choose(a, b int) int {
	n := 0
	for i := range 20 {
		switch x := (a>>1 + i*b) & 15; x {
		case 0:
			n++
		case 1, 2, 3:
			n += x
		case 7:
			n -= 5
			if i > 3 {
				break
			}
			fallthrough
		case 9:
			n *= 2
		case 12:
			continue
		default:
			n ^= x
		}
		switch int8(a + i) {
		case -128:
			n += 1
		case -1:
			n += 2
		case 0:
			n += 3
		case 127:
			n += 4
		}
		switch uint64(b - i) {
		case math.MaxUint64, 0, 1 << 40:
			n += 7
		}
		k := []kind{red, green, blue, "", kind(word(a))}[i%5]
		switch k {
		case red:
			n += 11
		case green, "":
			n += 13
		case blue:
			n += 17
		case "other":
			n += 19
		}
		y := i
		if n == 5 {
			y = 1
		} else if n == 6 {
			y = 2
		} else if n == 7 {
			y = 3
		}
		n += y
	}
	return n
}

// Chain compares one value with constants, but does more in between.
func Chain(a, b int) int {
	x, n, k := a&7, b, 1
	if x == 1 {
		n += 3
	} else {
		k = n * 5
		if x == 2 {
			n -= k
		} else {
			table[0]++
			if x == 3 {
				n ^= 9
			} else if x == 4 {
				n = k
			}
		}
	}
	if b&1 == 0 {
		goto direct
	}
	if x == 1 {
		return n + 100
	}
	if x == 2 {
		return n + 200
	}
middle:
	if x == 3 {
		return n + 300
	}
	if x == 1 {
		return n + 400
	}
	if x == 5 {
		return n + 500
	}
	for x != 6 {
		x = (x + 1) & 7
		if x == 0 {
			n += 2
		} else if x == 0 || x == 5 {
			n += 7
		} else if x == 2 {
			continue
		}
		n *= 3
	}
	return n + k + int(table[0])
direct:
	goto middle // into the middle of what could be one chain
}

// Late uses its arguments before what it captures.
func Late(a, b int) int {
	n, s, m := b, word(b), a
	f := func(x int, t string, y int) int {
		z := x * 3
		w := len(t) + int(t[0])
		n += z
		s += t
		m -= y + w
		return n + len(s)
	}
	either := func(q *int, c bool) int {
		*q += 3
		r := *q
		if c {
			q = &n
		}
		return *q*2 + r
	}
	n += either(&m, a&1 == 0) + either(&m, b&1 == 0)
	return f(a, "one", 4) + f(b, word(a), a) + n + m + len(s)
}

func numbers(a, b, n int) []int {
	xs := make([]int, n)
	for i := range xs {
		a = a*1103515245 + 12345 + b
		xs[i] = a >> 16 & 1023
	}
	return xs
}

func Sorting(a, b int) string {
	out := ""
	for _, n := range []int{0, 1, 2, 7, 8, 9, 17, 100} {
		xs := numbers(a, b, n)
		ys := append([]int{}, xs...)
		slices.Sort(xs)
		slices.SortStableFunc(ys, func(x, y int) int { return cmp.Compare(y&15, x&15) })
		for i := range xs {
			out += strconv.Itoa(xs[i]) + "," + strconv.Itoa(ys[i]) + " "
		}
	}
	words := strings.Split(out[:len(out)/4], ",")
	slices.Sort(words)
	fs := []float64{3, math.Inf(-1), 2, math.NaN(), 1.5, math.Inf(1), float64(a), 0, float64(b)}
	slices.Sort(fs)
	return out + strings.Join(words, "|") + strconv.Itoa(int(min(max(fs[2], -1000), 1000)))
}

func Slices(a, b int) int {
	xs := numbers(a, b, 30)
	ys := append([]int{}, xs...)
	slices.Reverse(ys)
	n := slices.Index(xs, ys[a&15]) + 100*slices.IndexFunc(xs, func(x int) bool { return x > 900 })
	if slices.Contains(xs, 512) || slices.Contains(names, "three") && slices.ContainsFunc(ys, func(y int) bool { return y == xs[0] }) {
		n += 7
	}
	return n + slices.Min(xs)*slices.Max(ys) + cmp.Compare(xs[0], xs[1]) + len(slices.Max(names))
}

func Text(a, b int) string {
	s, t := word(a), word(b)
	long := longer + s + longer
	out := strings.Join(strings.Split("a,b,,"+s+","+t, ","), ";") + strings.Repeat(s, b&3)
	out += strings.Join(strings.Split("aé世"+t, ""), ".")
	for _, ok := range []bool{strings.Contains(long, t), strings.HasPrefix(s, t[:1]), strings.HasSuffix(long, "789"), strings.HasPrefix("a", "ab"), strings.Contains(s, "")} {
		if ok {
			out += "1"
		} else {
			out += "0"
		}
	}
	return out + strconv.Itoa(strings.Index(long, s)) + strconv.Itoa(strings.Index(long, "0123456789a")) + strconv.Itoa(a) + strconv.Itoa(-b)
}

func Exact(a, b int) float64 {
	x, y := float64(a)/7, float64(b)/3
	n := math.Sqrt(math.Abs(x)) + math.Floor(y) - math.Ceil(x)*2 + math.Trunc(y) + math.Round(x)
	if m := math.Mod(x, y); !math.IsNaN(m) {
		n += m
	}
	if math.IsInf(x/0.0000001*1e300*1e300, 1) || math.IsNaN(math.Inf(1)-math.Inf(1)) {
		n++
	}
	return n + math.Max(x, y) - math.Min(x, y)*math.Pi + math.MaxInt8
}
