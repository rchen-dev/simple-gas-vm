package gasvm

import (
	"bytes"
	"context"
	"errors"
	"math"
	"math/rand/v2"
	"os"
	"strings"
	"testing"
	"time"
)

// reload saves and loads a program.
func reload(t testing.TB, env *Env, program *Program) *Program {
	t.Helper()
	data := program.Save()
	loaded, err := env.Load(data)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(loaded.Save(), data) {
		t.Fatal("a loaded program is saved differently")
	}
	return loaded
}

func TestLoad(t *testing.T) {
	f := func(c *Call) error { c.SetInt(0, 7); return nil }
	host := func(source string, names ...string) *Env {
		funcs := map[string]HostFunc{}
		for _, n := range names {
			funcs[n] = f
		}
		env, err := New(Package{Path: "game", Source: "package game\ntype Pos struct { X, Y int }\n" + source, Funcs: funcs})
		if err != nil {
			t.Fatal(err)
		}
		return env
	}
	old := host("func Unused()\n//gas:20\nfunc HP(p Pos) int", "Unused", "HP")
	program, err := old.Compile("bot.go", "package bot\nimport \"game\"\nfunc F() int { return game.HP(game.Pos{1, 2}) }")
	if err != nil {
		t.Fatal(err)
	}
	data := program.Save()

	// A new price does not change old programs, nor does the order.
	loaded, err := host("//gas:99\nfunc HP(at Pos) int\nfunc New()", "HP", "New").Load(data)
	if err != nil {
		t.Fatal(err)
	}
	var results []Result
	for _, p := range []*Program{program, loaded} {
		in, err := p.NewInstance(nil, roomy)
		if err != nil {
			t.Fatal(err)
		}
		res, err := in.Run(context.Background(), "F")
		if err != nil || res.Values[0] != int64(7) {
			t.Fatalf("got %v, %v", res, err)
		}
		results = append(results, res)
	}
	if results[0].GasUsed != results[1].GasUsed {
		t.Errorf("used %d and %d gas", results[0].GasUsed, results[1].GasUsed)
	}

	for want, env := range map[string]*Env{
		"no function game.HP":     host("func Other()", "Other"),
		"game.HP has other param": host("func HP(p Pos) int32", "HP"),
	} {
		if _, err := env.Load(data); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("got %v, want %q", err, want)
		}
	}
	for i := range data {
		broken := bytes.Clone(data)
		broken[i] ^= 4
		if _, err := old.Load(broken); err == nil {
			t.Errorf("loaded a program with byte %d changed", i)
		}
		if _, err := old.Load(data[:i]); err == nil {
			t.Errorf("loaded the first %d bytes of a program", i)
		}
	}
	other := bytes.Clone(data[:len(data)-4])
	other[len(saveHeader)]++
	if _, err := old.load(other); !errors.Is(err, ErrVersion) {
		t.Errorf("got %v", err)
	}
}

// tryForged runs all functions of a program that may be nonsense. It must end
// soon and without a panic, within its limits.
func tryForged(t *testing.T, p *Program) {
	start := time.Now()
	limits := Limits{Gas: 20_000, Memory: 1 << 20, State: 1 << 24}
	in, err := p.NewInstance(testHost(), limits)
	if err == nil {
		for name, e := range p.entries {
			args := make([]any, len(e.params))
			for i, kind := range e.params {
				if args[i] = decode(uint64(i*9+5), kind); kind == kString {
					args[i] = "text"
				} else if kind < kFloat32 {
					args[i] = narrow(uint64(i*9+5), kind)
				}
			}
			res, _ := in.Run(context.Background(), name, args...)
			if res.GasUsed < 0 || res.GasUsed > limits.Gas || res.MemoryUsed < 0 || res.MemoryUsed > limits.Memory {
				t.Errorf("%s used %d gas and %d bytes", name, res.GasUsed, res.MemoryUsed)
			}
			in.Hash() // must not panic
			if in.State() > limits.State {
				t.Errorf("%s left %d bytes", name, in.State())
			}
		}
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %v", d)
	}
}

// narrow is a value of the Go type that belongs to an integer kind.
func narrow(v uint64, kind int32) any {
	switch kind {
	case kInt8:
		return int8(v)
	case kInt16:
		return int16(v)
	case kInt32:
		return int32(v)
	case kUint8:
		return uint8(v)
	case kUint16:
		return uint16(v)
	case kUint32:
		return uint32(v)
	case kUint64:
		return v
	}
	return int64(v)
}

// TestForged changes programs at random and runs those that pass the verifier.
func TestForged(t *testing.T) {
	env := testEnv(t)
	g := rand.New(rand.NewPCG(7, 8))
	accepted, rejected := 0, 0
	sources := []string{"package bot\n" + unitScript}
	for _, path := range []string{"internal/golden/golden.go", "internal/golden/lang/lang.go"} {
		source, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		sources = append(sources, string(source))
	}
	for _, source := range sources {
		program, err := env.Compile("bot.go", source)
		if err != nil {
			t.Fatal(err)
		}
		data := program.Save()
		for range *forged {
			p, err := env.Load(data)
			if err != nil {
				t.Fatal(err)
			}
			for range 1 + g.IntN(3) {
				forge(g, p)
			}
			err = func() (err error) {
				defer func() {
					if r := recover(); r != nil {
						err = errors.New(string(r.(badProgram)))
					}
				}()
				p.verify()
				return nil
			}()
			if err != nil {
				rejected++
				continue
			}
			accepted++
			tryForged(t, p)
		}
	}
	t.Logf("%d programs ran and %d were rejected", accepted, rejected)
	if accepted < *forged/5 || rejected < *forged/50 {
		t.Errorf("%d programs ran and %d were rejected", accepted, rejected)
	}
}

func forge(g *rand.Rand, p *Program) {
	f := p.funcs[g.IntN(len(p.funcs))]
	number := func() uint64 {
		switch g.IntN(4) {
		case 0:
			return uint64(g.IntN(8))
		case 1:
			return g.Uint64()
		case 2:
			return uint64(g.Int32())
		}
		return uint64(math.MaxInt64) - uint64(g.IntN(3))
	}
	switch g.IntN(10) {
	case 0:
		if len(f.aux) > 0 {
			x := &f.aux[g.IntN(len(f.aux))]
			switch g.IntN(5) {
			case 0:
				x.cnt = layout{g.IntN(1 << 17), g.IntN(20)}
			case 1:
				x.off = number()
			case 2:
				x.stride = number()
			case 3:
				x.n = int64(number())
			case 4:
				x.args[g.IntN(5)] = layout{g.IntN(1 << 16), g.IntN(1 << 16)}
			}
		}
	case 1:
		if len(f.consts) > 0 {
			f.consts[g.IntN(len(f.consts))] = number()
		}
	case 2:
		if len(f.code) > 1 {
			i, j := g.IntN(len(f.code)), g.IntN(len(f.code))
			f.code[i], f.code[j] = f.code[j], f.code[i]
		}
	case 3:
		f.code[g.IntN(len(f.code))].op = op(1 + g.IntN(int(opCount)-1))
	case 4:
		f.code[g.IntN(len(f.code))].imm = int32(g.IntN(len(f.code)))
	case 5:
		f.code[g.IntN(len(f.code))].imm = int32(number())
	default:
		i := &f.code[g.IntN(len(f.code))]
		v := uint16(g.IntN(60))
		if g.IntN(4) == 0 {
			v = uint16(g.Uint32())
		}
		*[]*uint16{&i.a, &i.b, &i.c, &i.d, &i.e}[g.IntN(5)] = v
	}
}

func TestVerifier(t *testing.T) {
	bad := map[string][]instr{
		"costs no gas":    {{op: opGas, imm: 1}, {op: opMov}, {op: opJmp, imm: 1}},
		"call costs no":   {{op: opGas, imm: 1}, {op: opCall}, {op: opCall}, {op: opRet}},
		"gas is not":      {{op: opGas, imm: -5}, {op: opRet}},
		"no end":          {{op: opGas, imm: 5}},
		"outside the fun": {{op: opGas, imm: 5}, {op: opJmp, imm: 9}},
		"out of range":    {{op: opCall, imm: 7}, {op: opRet}},
		"is invalid":      {{op: opInvalid}, {op: opRet}},
		"is empty":        {},
	}
	// Jumping past the gas makes the call free.
	bad["call costs no gas"] = []instr{{op: opJnz, imm: 2}, {op: opGas, imm: 1}, {op: opCall}, {op: opRet}}
	for want, code := range bad {
		p := &Program{funcs: []*function{{code: code, lines: make([]int32, len(code)), closureAt: -1}}}
		if got := p.verifyFunction(p.funcs[0]); !strings.Contains(got, want) {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
