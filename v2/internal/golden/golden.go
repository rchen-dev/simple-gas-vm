// Package golden holds scripts that also run as normal Go. The tests of gasvm
// run every function both ways and compare the results.
package golden

type unit struct {
	id, hp int32
	speed  float32
	pos    point
}

type point struct{ x, y int }

func (p point) add(q point) point { return point{p.x + q.x, p.y + q.y} }
func (p *point) move(dx, dy int)  { p.x += dx; p.y += dy }
func (p point) dist(q point) int  { return abs(p.x-q.x) + abs(p.y-q.y) }

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

var (
	board   [8][8]int8
	weights = [...]float32{0.5, -1, 2, 0.25}
	calls   int
	roster  []unit
)

const (
	idle = iota
	hunting
	fleeing
)

func Arithmetic(a, b int) int {
	x := 0
	for i := 0; i < 50; i++ {
		if i%3 == 0 {
			x += i * a
		} else {
			x -= b
		}
	}
	return x ^ a&b | a&^b
}

func Narrow(a, b int) int {
	i8, u8 := int8(a), uint8(b)
	i16, u16 := int16(a)*int16(b), uint16(b)-uint16(a)
	i32, u32 := int32(a)*int32(b)+7, uint32(a)*uint32(b)-9
	i8 += int8(b)
	u8 = u8*3 - uint8(a)
	return int(i8) + int(u8)*3 + int(i16)*5 + int(u16)*7 + int(i32)*11 + int(u32)*13 + int(-i8) + int(^u8) + int(uint64(u32)>>3) + int(i32>>2)
}

func Divide(a, b int) int {
	if b == 0 {
		b = 7
	}
	u := uint(b)
	return a/b + a%b*3 + int(uint(a)/u%1000) + int(uint(a)%u%1000) + int(int32(a)/int32(b|1)) + int(int8(a)/int8(b|1))
}

func Shift(a, b int) int {
	n := uint(b) % 80
	k := b & 31
	return a<<n + a>>n + int(uint32(a)>>k) + int(int32(a)<<k) + int(int8(a)<<(k&7)) + 1<<k
}

func Compare(a, b int) int {
	n := 0
	x, y := uint32(a), uint32(b)
	for i, t := range []bool{a < b, a <= b, a > b, a >= b, a == b, a != b, x < y, x <= y, x > y, x >= y} {
		if t {
			n += 1 << i
		}
	}
	if a < b && x > y || !(a > 3) {
		n += 5000
	}
	return n
}

func Floats(a, b int) float64 {
	x, y := float32(a)/16, float32(b)/8
	z := float64(x)*float64(y) - float64(a)
	if x < y {
		z += float64(x - y)
	} else if x >= y*2 {
		z = -z
	}
	for i := range weights {
		s := float32(x * weights[i])
		z += float64(s)
	}
	if x == y || x != x {
		z++
	}
	return z / 3
}

func Fib(a, _ int) int {
	n := a & 31
	x, y := 0, 1
	for range n {
		x, y = y, x+y
	}
	return x
}

func recursive(n int) int {
	if n < 2 {
		return n
	}
	return recursive(n-1) + recursive(n-2)
}

func Recursive(a, _ int) int { return recursive(a & 15) }

// Rotate moves three values around, which needs moves in a cycle.
func Rotate(a, b int) int {
	x, y, z := a, b, a^b
	for i := 0; i < b&15; i++ {
		x, y, z = y, z, x
		if i == 5 {
			x, y = y, x
		}
	}
	return x + 3*y + 5*z
}

func Arrays(a, b int) int {
	var h [16]int
	for i := range h {
		h[i] = i * a
	}
	h[b&15] += b
	h[3], h[b&7] = h[b&7], h[3]
	g := h
	g[2] = 77
	sum := 0
	for i, v := range g {
		sum = sum*3 + v - h[15-i]
	}
	if g == h {
		sum++
	}
	return sum
}

func Grid(a, b int) int {
	for y := range board {
		for x := range board[y] {
			board[y][x] = int8(x*a - y*b)
		}
	}
	var local [5][5]int16
	sum := 0
	for y := 1; y < 7; y++ {
		for x := 1; x < 7; x++ {
			sum += int(board[y-1][x]) - 2*int(board[y][x+1])
			local[y%5][x%5] += int16(board[x][y])
		}
	}
	for _, row := range local {
		for _, v := range row {
			sum = sum*7 + int(v)
		}
	}
	return sum
}

func Structs(a, b int) int {
	u := unit{id: int32(a), hp: 50, pos: point{a, b}}
	v := u
	v.pos.move(3, -2)
	u.hp -= int32(b & 31)
	u.pos = u.pos.add(v.pos)
	p := &v.pos
	p.x++
	q := p
	q.y *= 2
	if u == v || v.pos != (point{a + 4, (b - 2) * 2}) {
		return -1
	}
	return u.pos.dist(v.pos) + int(u.hp) + int(u.id-v.id)
}

func Slices(a, b int) int {
	var us []unit
	for i := range 12 {
		us = append(us, unit{id: int32(i), hp: int32((i*a + b) & 63), pos: point{i, -i}})
	}
	best := us[0]
	for _, u := range us[1:] {
		if u.hp < best.hp {
			best = u
		}
	}
	us[4].pos.x = 9
	us[5].pos = us[4].pos
	us = append(us, us[2:6]...)
	part := us[1:3:4]
	part = append(part, unit{id: 100})
	part = append(part, unit{id: 200})
	part[0].id = 300
	n := copy(us[5:], us[:4])
	sum := n
	for i := range us {
		sum = sum*5 + int(us[i].id) + us[i].pos.x
	}
	return sum + int(best.id) + len(part)*1000
}

func Sort(a, b int) int {
	xs := make([]int, 20)
	for i := range xs {
		xs[i] = (i*a + b*b) % 37
	}
	for i := 1; i < len(xs); i++ {
		for j := i; j > 0 && xs[j] < xs[j-1]; j-- {
			xs[j], xs[j-1] = xs[j-1], xs[j]
		}
	}
	sum := 0
	for i, x := range xs {
		sum += i * x
	}
	return sum
}

func Switch(a, b int) int {
	n := 0
	for i := range 12 {
		switch state := (a + i) & 3; state {
		case idle:
			n++
		case hunting, fleeing:
			n += 10 * state
			if b&1 == 0 {
				break
			}
			fallthrough
		default:
			n += 1000
		}
		switch {
		case n > b, n&7 == 3:
			n -= 3
		case i == 4:
			continue
		}
		n ^= i
	}
	return n
}

func Labels(a, b int) int {
	n := 0
outer:
	for i := range 10 {
		for j := 0; ; j++ {
			switch {
			case j > a&7:
				continue outer
			case i > b&15:
				break outer
			}
			n += i*10 + j
		}
	}
	i := 0
again:
	i++
	if i < b&7 {
		goto again
	}
	return n + i
}

func divmod(a, b int) (q, r int) {
	if b == 0 {
		return 0, a
	}
	q = a / b
	r = a - q*b
	return
}

func sum(xs ...int) (n int) {
	for _, x := range xs {
		n += x
	}
	return n
}

func Functions(a, b int) int {
	q, r := divmod(a, b)
	r2, q2 := divmod(b, a)
	return q + 3*r + 5*r2 + 7*q2 + sum() + sum(a, b, q) + sum([]int{r, r}...)
}

func Builtins(a, b int) float64 {
	x := min(a, b, 10) + max(a, 3, b)*2
	f := min(float64(a)/2, 1.5) + float64(max(float32(b), 0.25))
	return float64(x) + f + float64(max(uint8(a), uint8(b)))
}

// State checks that package variables last between runs.
func State(a, b int) int {
	calls++
	if len(roster) > 20 {
		roster = roster[:3]
	}
	roster = append(roster, unit{id: int32(calls)})
	roster[len(roster)/2].hp += int32(a)
	total := calls
	for i := range roster {
		total = total*3 + int(roster[i].hp+roster[i].id)
	}
	return total
}

type node struct {
	value       int
	left, right *node
}

func (n *node) insert(v int) *node {
	if n == nil {
		return &node{value: v}
	}
	if v < n.value {
		n.left = n.left.insert(v)
	} else if v > n.value {
		n.right = n.right.insert(v)
	}
	return n
}

func (n *node) depth() int {
	if n == nil {
		return 0
	}
	return 1 + max(n.left.depth(), n.right.depth())
}

func Tree(a, b int) int {
	var root *node
	for i := range 25 {
		root = root.insert((i*a + i*i*b) % 101)
	}
	return root.depth()*1000 + root.value
}
