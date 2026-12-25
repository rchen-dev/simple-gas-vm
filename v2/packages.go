package gasvm

import (
	_ "embed"
	"fmt"
	"math"
	"math/bits"
	"strings"

	"github.com/rchen-dev/simple-gas-vm/v2/internal/fmath"
)

// The packages in internal/lib are scripts, and are compiled with the script
// that imports them.
var (
	//go:embed internal/lib/cmp/cmp.go
	cmpSource string
	//go:embed internal/lib/slices/slices.go
	slicesSource string
	//go:embed internal/lib/strings/strings.go
	stringsSource string
	//go:embed internal/lib/strconv/strconv.go
	strconvSource string
)

var libraries = []struct{ path, source string }{
	{"cmp", cmpSource}, {"slices", slicesSource}, {"strings", stringsSource}, {"strconv", strconvSource},
}

const gasSource = `// Package gas tells a script about its budget.
package gas

// Left returns how much gas is left.
//
//gas:1
func Left() int

// Log shows a message to the author of the script.
//
//gas:5
func Log(message string)
`

const nnSource = `// Package nn runs neural nets.
package nn

// Dense computes one layer: out[o] = b[o] + the sum of w[o*len(in)+i]*in[i]. It
// costs 1 gas for each weight and each output. out must not overlap in.
//
//gas:1
func Dense(out, w, b, in []float32)
`

// mathFunc is a function of package math. Those that every CPU computes exactly
// come from Go, and the others from fmath.
type mathFunc struct {
	name, signature string
	gas             int
	run             func(a, b uint64) uint64
}

func one(f func(float64) float64) func(a, b uint64) uint64 {
	return func(a, _ uint64) uint64 { return uf64(f(f64(a))) }
}

func two(f func(x, y float64) float64) func(a, b uint64) uint64 {
	return func(a, b uint64) uint64 { return uf64(f(f64(a), f64(b))) }
}

var mathTable = []mathFunc{
	{"Abs", "(x float64) float64", 1, one(math.Abs)},
	{"Ceil", "(x float64) float64", 1, one(math.Ceil)},
	{"Floor", "(x float64) float64", 1, one(math.Floor)},
	{"Round", "(x float64) float64", 1, one(math.Round)},
	{"Trunc", "(x float64) float64", 1, one(math.Trunc)},
	{"Sqrt", "(x float64) float64", 2, one(math.Sqrt)},
	{"Max", "(x, y float64) float64", 1, two(func(x, y float64) float64 { return math.Max(x, y) })},
	{"Min", "(x, y float64) float64", 1, two(func(x, y float64) float64 { return math.Min(x, y) })},
	{"Mod", "(x, y float64) float64", 8, two(mod)},
	{"Exp", "(x float64) float64", 8, one(fmath.Exp)},
	{"Log", "(x float64) float64", 8, one(fmath.Log)},
	{"Pow", "(x, y float64) float64", 16, two(fmath.Pow)},
	{"Hypot", "(p, q float64) float64", 4, two(fmath.Hypot)},
	{"Sin", "(x float64) float64", 8, one(fmath.Sin)},
	{"Cos", "(x float64) float64", 8, one(fmath.Cos)},
	{"Tan", "(x float64) float64", 8, one(fmath.Tan)},
	{"Asin", "(x float64) float64", 8, one(fmath.Asin)},
	{"Acos", "(x float64) float64", 8, one(fmath.Acos)},
	{"Atan", "(x float64) float64", 8, one(fmath.Atan)},
	{"Atan2", "(y, x float64) float64", 8, two(fmath.Atan2)},
	{"Tanh", "(x float64) float64", 8, one(fmath.Tanh)},
	{"Inf", "(sign int) float64", 1, func(a, _ uint64) uint64 { return uf64(math.Inf(sign(a))) }},
	{"NaN", "() float64", 1, func(_, _ uint64) uint64 { return uf64(math.NaN()) }},
	{"IsNaN", "(f float64) bool", 1, func(a, _ uint64) uint64 { return b2u(f64(a) != f64(a)) }},
	{"IsInf", "(f float64, sign int) bool", 1, func(a, b uint64) uint64 { return b2u(math.IsInf(f64(a), sign(b))) }},
}

func sign(v uint64) int {
	switch {
	case int64(v) > 0:
		return 1
	case int64(v) < 0:
		return -1
	}
	return 0
}

const mathConstants = `
const (
	E       = 2.71828182845904523536028747135266249775724709369995957496696763
	Pi      = 3.14159265358979323846264338327950288419716939937510582097494459
	Sqrt2   = 1.41421356237309504880168872420969807856967187537694807317667974
	Ln2     = 0.693147180559945309417232121458176568075500134360255254120680009
	Ln10    = 2.30258509299404568401799145468436420760110148862877297603332790

	MaxFloat32             = 0x1p127 * (1 + (1 - 0x1p-23))
	SmallestNonzeroFloat32 = 0x1p-126 * 0x1p-23
	MaxFloat64             = 0x1p1023 * (1 + (1 - 0x1p-52))
	SmallestNonzeroFloat64 = 0x1p-1022 * 0x1p-52

	MaxInt    = 1<<63 - 1
	MinInt    = -1 << 63
	MaxInt8   = 1<<7 - 1
	MinInt8   = -1 << 7
	MaxInt16  = 1<<15 - 1
	MinInt16  = -1 << 15
	MaxInt32  = 1<<31 - 1
	MinInt32  = -1 << 31
	MaxInt64  = 1<<63 - 1
	MinInt64  = -1 << 63
	MaxUint   = 1<<64 - 1
	MaxUint8  = 1<<8 - 1
	MaxUint16 = 1<<16 - 1
	MaxUint32 = 1<<32 - 1
	MaxUint64 = 1<<64 - 1
)
`

func mathPackage() (source string, ops map[string]hostEntry) {
	var s strings.Builder
	s.WriteString("package math\n" + mathConstants)
	ops = map[string]hostEntry{}
	for i, f := range mathTable {
		fmt.Fprintf(&s, "\n//gas:%d\nfunc %s%s\n", f.gas, f.name, f.signature)
		ops[f.name] = hostEntry{op: opMath, arg: int32(i)}
	}
	return s.String(), ops
}

// mod is the remainder of x/y, which is always exact. Go's version takes a step
// for each bit that the exponents differ. This one takes at most 11.
func mod(x, y float64) float64 {
	if y == 0 || math.IsInf(x, 0) || x != x || y != y {
		return math.NaN()
	}
	if math.IsInf(y, 0) || x == 0 {
		return x
	}
	mx, ex := split(math.Abs(x))
	my, ey := split(math.Abs(y))
	if ex < ey {
		return x // x is the smaller one, because my has its highest bit set
	}
	r := mx % my
	// Multiply by 2 to the power of ex-ey, modulo my.
	base := 2 % my
	for n := ex - ey; n > 0; n >>= 1 {
		if n&1 == 1 {
			r = mulMod(r, base, my)
		}
		base = mulMod(base, base, my)
	}
	return math.Copysign(math.Ldexp(float64(r), ey), x)
}

func mulMod(a, b, m uint64) uint64 {
	hi, lo := bits.Mul64(a, b)
	_, r := bits.Div64(hi, lo, m)
	return r
}

// split returns integers with f = m * 2**e.
func split(f float64) (m uint64, e int) {
	b := math.Float64bits(f)
	m, e = b&(1<<52-1), int(b>>52)
	if e == 0 {
		return m, -1074
	}
	return m | 1<<52, e - 1075
}
