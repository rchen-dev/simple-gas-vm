package gasvm

import (
	"encoding/binary"
	"math/bits"
)

// Hash is a number that stands for everything that package variables hold, with
// everything that they refer to. Instances of a program whose hashes are equal
// go on in the same way, apart from very rare accidents, if the host does. It
// is for finding out where two runs of a game part, and it is not safe against
// people who look for scripts with equal hashes.
//
// It is the same in every process and for a program that was saved and loaded.
// Compiling a changed script, or using another version of this package, may
// change it. So may another kind of processor, if a variable is NaN.
//
// Hash takes time in proportion to State, and none if no run has changed
// anything since the last call.
func (i *Instance) Hash() uint64 {
	if !i.hashed || i.running {
		i.hash, i.hashed = i.digest(), !i.running
	}
	return i.hash
}

// digest visits all objects in the order in which they are found, which
// depends only on the state. A reference counts as the number of its object in
// that order, because addresses differ between runs.
func (i *Instance) digest() uint64 {
	i.round++
	i.globals.seen, i.globals.id = i.round, 1
	next := append(i.next[:0], i.globals)
	h := digest(1)
	refer := func(list []*object) {
		for _, o := range list {
			switch {
			case o == nil || o.fixed && o.s == "":
				h.add(0)
			case o.fixed:
				// Instances share it, so it cannot have a number. How many
				// objects hold equal constants also depends on loading.
				h.text(o.s)
			default:
				if o.seen != i.round {
					next = append(next, o)
					o.seen, o.id = i.round, uint32(len(next))
				}
				h.add(uint64(o.id))
			}
		}
	}
	for at := 0; at < len(next); at++ {
		o := next[at]
		n, p := o.n, o.p
		if o == i.globals {
			v := i.program.variables // the rest is constant
			n, p = n[:v.n], p[:v.p]
		}
		h.add(uint64(len(n)))
		h.add(uint64(len(p)))
		h.numbers(n)
		refer(p)
		h.text(o.s)
		if m := o.m; m != nil {
			// Gaps and free rows count, because they decide what adding costs.
			h.add(uint64(len(m.seq)))
			h.add(uint64(m.rows))
			r := m.t.row()
			for row := range m.rows {
				if m.seq[row] == 0 {
					h.add(0)
					continue
				}
				h.add(1)
				h.numbers(m.n[row*r.n : (row+1)*r.n])
				refer(m.p[row*r.p : (row+1)*r.p])
			}
		}
	}
	if cap(next) <= smallObject {
		clear(next)
		i.next = next[:0]
	}
	return uint64(h)
}

// digest is a hash that never changes, unlike that of maps.
type digest uint64

func (d *digest) add(v uint64) {
	hi, lo := bits.Mul64(uint64(*d)^v, 0x9e3779b97f4a7c15)
	// Adding keeps a product of 0 from forgetting what came before.
	*d = digest(bits.RotateLeft64(uint64(*d), 23) + (hi ^ lo) + 0xd6e8feb86659fd93)
}

func (d *digest) numbers(list []uint64) {
	h := *d
	for _, v := range list {
		h.add(v)
	}
	*d = h
}

func (d *digest) text(s string) {
	d.add(uint64(len(s)))
	var b [8]byte
	for ; len(s) > 0; s = s[min(8, len(s)):] {
		b = [8]byte{}
		copy(b[:], s)
		d.add(binary.LittleEndian.Uint64(b[:]))
	}
}
