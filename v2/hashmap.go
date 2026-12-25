package gasvm

import (
	"hash/maphash"
	"math/bits"
	"math/rand/v2"
)

// hashmap is a map that iterates in the order in which keys were added.
//
// Entries are rows of slots: the key and then the value. Deleting leaves a gap
// until the rows are full. seq numbers the entries in order and never repeats,
// so a loop over the map can find its place again after rows have moved.
type hashmap struct {
	t     *mapType
	n     []uint64
	p     []*object
	seq   []uint64 // of each row, or 0 for a gap
	index []uint32 // row+1 by hash, or 0. Rows with gaps stay until a rebuild.
	rows  int      // in use, with gaps
	live  int
	next  uint64 // the last seq given out
	moved uint64 // counts how often rows have moved
}

// mapType describes the entries of a map.
type mapType struct {
	key, value layout
	leaves     []leaf // of the key
}

// leaf is a part of a value that compares as one.
type leaf struct {
	kind leafKind
	at   layout
}

type leafKind uint8

const (
	leafInt leafKind = iota
	leafF32
	leafF64
	leafPointer
	leafString
)

// The hash is seeded anew in each process, so that nobody can prepare keys that
// collide. Nothing that a script can see depends on it.
var (
	hashSeed = maphash.MakeSeed()
	hashKey  = maphash.String(hashSeed, "key") | 1
)

func mix(h, v uint64) uint64 {
	hi, lo := bits.Mul64(h^v^0x9e3779b97f4a7c15, hashKey)
	return hi ^ lo
}

func (t *mapType) row() layout { return t.key.plus(t.value) }

// rowBytes is the memory of one row and its share of the index.
func (t *mapType) rowBytes() int64 { return int64(t.row().slots()+2) * slotBytes }

func (t *mapType) hash(n []uint64, p []*object) uint64 {
	h := hashKey
	for _, l := range t.leaves {
		v := uint64(0)
		if l.kind != leafPointer {
			v = n[l.at.n]
		}
		switch l.kind {
		case leafF32:
			v = hashFloat(float64(f32(v)))
		case leafF64:
			v = hashFloat(f64(v))
		case leafString:
			v = maphash.String(hashSeed, text(n[l.at.n:], p[l.at.p]))
		case leafPointer:
			if o := p[l.at.p]; o != nil {
				v = maphash.Comparable(hashSeed, o) + n[l.at.n]
			}
		}
		h = mix(h, v)
	}
	return h
}

// hashFloat treats -0 as 0. A NaN equals nothing, not even itself, so it gets a
// random hash. Otherwise a map full of them would be slow.
func hashFloat(f float64) uint64 {
	switch {
	case f == 0:
		return 0
	case f != f:
		return rand.Uint64()
	}
	return uf64(f)
}

func (t *mapType) equal(n []uint64, p []*object, m []uint64, q []*object) bool {
	for _, l := range t.leaves {
		a, b := n[l.at.n], m[l.at.n]
		ok := a == b
		switch l.kind {
		case leafF32:
			ok = f32(a) == f32(b)
		case leafF64:
			ok = f64(a) == f64(b)
		case leafPointer:
			ok = p[l.at.p] == q[l.at.p] && (a == b || p[l.at.p] == nil)
		case leafString:
			ok = n[l.at.n+1] == m[l.at.n+1] && text(n[l.at.n:], p[l.at.p]) == text(m[l.at.n:], q[l.at.p])
		}
		if !ok {
			return false
		}
	}
	return true
}

// keyGas is the price of the text in a key.
func (t *mapType) keyGas(n []uint64) (gas int64) {
	for _, l := range t.leaves {
		if l.kind == leafString {
			gas += int64(n[l.at.n+1]) / bytesPerGas
		}
	}
	return gas
}

// text is the string whose offset and length are in n.
func text(n []uint64, o *object) string {
	if n[1] == 0 {
		return ""
	}
	return o.s[n[0] : n[0]+n[1]]
}

// find returns the row of a key, or -1, and the place in the index where the
// search ended.
func (m *hashmap) find(n []uint64, p []*object) (row, slot int) {
	if len(m.index) == 0 {
		return -1, 0
	}
	mask := len(m.index) - 1
	r := m.t.row()
	for slot = int(m.t.hash(n, p)) & mask; ; slot = (slot + 1) & mask {
		at := int(m.index[slot]) - 1
		if at < 0 {
			return -1, slot
		}
		if m.seq[at] != 0 && m.t.equal(n, p, m.n[at*r.n:], m.p[at*r.p:]) {
			return at, slot
		}
	}
}

// room prepares for one more row. It returns the rows to allocate, or 0 if
// there is room, and how many rows must move.
func (m *hashmap) room() (capacity, moves int) {
	if m.rows < len(m.seq) {
		return 0, 0
	}
	if m.live <= len(m.seq)*3/4 && len(m.seq) > 0 {
		return 0, m.rows // closing the gaps is enough
	}
	return max(8, 2*len(m.seq)), m.rows
}

// rebuild closes the gaps, in new memory if capacity is not 0.
func (m *hashmap) rebuild(capacity int) {
	r := m.t.row()
	n, p, seq := m.n, m.p, m.seq
	if capacity > 0 {
		m.n, m.p, m.seq = make([]uint64, capacity*r.n), make([]*object, capacity*r.p), make([]uint64, capacity)
		m.index = make([]uint32, 2*roundUp(capacity))
	} else {
		clear(m.index)
	}
	to := 0
	mask := len(m.index) - 1
	for from := range m.rows {
		if seq[from] == 0 {
			continue
		}
		copy(m.n[to*r.n:(to+1)*r.n], n[from*r.n:])
		copy(m.p[to*r.p:(to+1)*r.p], p[from*r.p:])
		m.seq[to] = seq[from]
		slot := int(m.t.hash(m.n[to*r.n:], m.p[to*r.p:])) & mask
		for m.index[slot] != 0 {
			slot = (slot + 1) & mask
		}
		to++
		m.index[slot] = uint32(to)
	}
	clear(m.p[to*r.p:])
	clear(m.seq[to:])
	m.rows = to
	m.moved++
}

func roundUp(n int) int { return 1 << bits.Len(uint(n-1)) }

// add appends a row for a key that is not in the map. There must be room.
func (m *hashmap) add(n []uint64, p []*object, slot int) int {
	r, at := m.t.row(), m.rows
	copy(m.n[at*r.n:at*r.n+m.t.key.n], n)
	copy(m.p[at*r.p:at*r.p+m.t.key.p], p)
	m.next++
	m.seq[at] = m.next
	m.index[slot] = uint32(at + 1)
	m.rows++
	m.live++
	return at
}

func (m *hashmap) set(row int, n []uint64, p []*object) {
	r, k, v := m.t.row(), m.t.key, m.t.value
	copy(m.n[row*r.n+k.n:(row+1)*r.n], n[:v.n])
	copy(m.p[row*r.p+k.p:(row+1)*r.p], p[:v.p])
}

func (m *hashmap) remove(row int) {
	r := m.t.row()
	m.seq[row] = 0
	clear(m.p[row*r.p : (row+1)*r.p])
	m.live--
	if m.live == 0 {
		m.reset()
	}
}

// removeGas and resetGas are the prices of clearing rows.
func (m *hashmap) removeGas() int64 {
	if m.live == 1 {
		return m.resetGas()
	}
	return 0
}

func (m *hashmap) resetGas() int64 {
	return gasSlots(m.rows*(m.t.row().p+1) + len(m.index)/2)
}

// reset empties the map and keeps its memory.
func (m *hashmap) reset() {
	clear(m.p[:m.rows*m.t.row().p])
	clear(m.seq[:m.rows])
	clear(m.index)
	m.rows, m.live = 0, 0
	m.moved++
}

// after finds the first entry that is newer than seq. The search starts at row,
// or at the first one if rows have moved. skipped is how many it passed.
func (m *hashmap) after(seq uint64, row int, moved uint64) (at, skipped int) {
	if moved != m.moved {
		row = 0
	}
	for ; row < m.rows; row++ {
		if m.seq[row] > seq {
			return row, skipped
		}
		skipped++
	}
	return -1, skipped
}
