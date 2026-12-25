package gasvm

import (
	"context"
	"math"
	"unicode/utf8"
)

// convertText runs opStrConv. The source is at n: a, p: b and the result goes
// to n: d, p: e.
func convertText(ctx context.Context, i *instr, r *[window]uint64, q *[window]*object, fuel, reserve, mem int64) (int64, int64, int64, error) {
	var out string
	var elems []uint64
	var err error
	switch i.imm {
	case convRune:
		c := rune(utf8.RuneError)
		if v := int64(r[i.a]); v >= 0 && v <= utf8.MaxRune {
			c = rune(v)
		}
		out = string(c)
	case convFromBytes, convFromRunes:
		n := r[i.a+1]
		// A rune takes at most four bytes. Check before doing the work.
		size := int64(n)
		if i.imm == convFromRunes {
			size *= utf8.UTFMax
		}
		if fuel, reserve, err = spend(ctx, int64(n)/slotsPerGas, fuel, reserve); err != nil {
			return fuel, reserve, mem, err
		}
		if n > 0 {
			if textBytes(size) > mem {
				return fuel, reserve, mem, ErrOutOfMemory
			}
			at := uint64(uint32(r[i.a]))
			from := q[i.b].n[at : at+n]
			b := make([]byte, 0, size)
			for _, v := range from {
				if i.imm == convFromBytes {
					b = append(b, byte(v))
				} else {
					b = utf8.AppendRune(b, rune(int64(v)))
				}
			}
			out = string(b)
		}
	case convToBytes, convToRunes:
		v := text(r[i.a:], q[i.b])
		if fuel, reserve, err = spend(ctx, int64(len(v))/slotsPerGas, fuel, reserve); err != nil {
			return fuel, reserve, mem, err
		}
		n := len(v)
		if i.imm == convToRunes {
			n = utf8.RuneCountInString(v)
		}
		if n > math.MaxInt32 {
			return fuel, reserve, mem, ErrOutOfMemory
		}
		var o *object
		if o, mem, err = alloc(layout{n, 0}, mem); err != nil {
			return fuel, reserve, mem, err
		}
		elems = o.n
		if i.imm == convToBytes {
			for j := range elems {
				elems[j] = uint64(v[j])
			}
		} else {
			j := 0
			for _, c := range v {
				elems[j] = uint64(int64(c))
				j++
			}
		}
		r[i.d], r[i.d+1], r[i.d+2], q[i.e] = 0, uint64(n), uint64(n), o
		return fuel, reserve, mem, nil
	}
	var o *object
	if o, mem, err = newText(out, mem); err != nil {
		return fuel, reserve, mem, err
	}
	r[i.d], r[i.d+1], q[i.e] = 0, uint64(len(out)), o
	return fuel, reserve, mem, nil
}
