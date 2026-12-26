package gasvm

import (
	"fmt"
	"slices"
)

// Package variables, and everything that they refer to, outlive a run. If a run
// fails, they must be as they were before it.
//
// Objects that are older than the run are closed: the first write to one keeps
// a copy of the old content in a log, and opens the object for more writes. A
// write to an open object only costs a comparison.

// saved is an entry of the log: the old content of an object from at on.
type saved struct {
	o  *object
	at layout
	n  []uint64
	p  []*object
	m  *hashmap
}

const (
	// smallObject is how many slots are copied as a whole on the first write.
	smallObject = 1024
	// maxSingle is how many writes to a larger object are kept one by one,
	// before all of it is copied.
	maxSingle = 8
)

// ownN must be called before writing to cnt numbers of an object.
func (i *Instance) ownN(o *object, at, cnt int) {
	if cnt <= 0 || at+cnt <= o.open.n {
		return
	}
	_ = o.n[at : at+cnt]
	from, to := i.closed(o, at, cnt, len(o.n), i.program.variables.n)
	i.log = append(i.log, saved{o: o, at: layout{from, 0}, n: slices.Clone(o.n[from:to])})
	if from == 0 {
		o.open.n = max(o.open.n, to)
	}
}

// ownP is ownN for references.
func (i *Instance) ownP(o *object, at, cnt int) {
	if cnt <= 0 || at+cnt <= o.open.p {
		return
	}
	_ = o.p[at : at+cnt]
	from, to := i.closed(o, at, cnt, len(o.p), i.program.variables.p)
	i.log = append(i.log, saved{o: o, at: layout{0, from}, p: slices.Clone(o.p[from:to])})
	if from == 0 {
		o.open.p = max(o.open.p, to)
	}
	i.relinked = true
}

// closed returns which part of an object to copy.
func (i *Instance) closed(o *object, at, cnt, size, variables int) (from, to int) {
	switch {
	case o == i.globals && at+cnt <= variables:
		return 0, variables // but not the constant tables
	case size > smallObject && o.singles < maxSingle:
		o.singles++
		return at, at + cnt
	}
	return 0, size
}

// ownMap must be called before changing a map.
func (i *Instance) ownMap(o *object) {
	if o.open.n > 0 {
		return
	}
	i.log = append(i.log, saved{o: o, m: o.m.clone()})
	o.open.n = 1
	if o.m.t.row().p > 0 {
		i.relinked = true
	}
}

func (m *hashmap) clone() *hashmap {
	c := *m
	c.n, c.p, c.seq, c.index = slices.Clone(m.n), slices.Clone(m.p), slices.Clone(m.seq), slices.Clone(m.index)
	return &c
}

// commit ends a successful run. It fails if package variables hold too much.
func (i *Instance) commit() error {
	if len(i.log) == 0 && !i.relinked {
		return nil
	}
	i.hashed = false
	state := i.state
	if i.relinked {
		// There may be new objects, and old ones may be gone.
		state = i.reach()
	} else {
		for _, s := range i.log {
			if s.m != nil {
				state += s.o.m.bytes() - s.m.bytes()
			}
		}
	}
	if state > i.limits.State {
		return fmt.Errorf("%w: %d bytes, and %d are allowed", ErrState, state, i.limits.State)
	}
	i.state = state
	for _, s := range i.log {
		s.o.close()
	}
	i.forget()
	return nil
}

// rollback undoes all changes of a run.
func (i *Instance) rollback() {
	for _, s := range slices.Backward(i.log) {
		if s.m != nil {
			s.o.m = s.m
		} else {
			copy(s.o.n[s.at.n:], s.n)
			copy(s.o.p[s.at.p:], s.p)
		}
		s.o.close()
	}
	i.forget()
}

func (i *Instance) forget() {
	clear(i.log)
	i.log, i.relinked = i.log[:0], false
	if cap(i.log) > smallObject {
		i.log = nil
	}
}

func (o *object) close() { o.open, o.singles = layout{}, 0 }

// reach closes all objects that package variables refer to, and returns their
// size.
func (i *Instance) reach() (size int64) {
	i.round++
	i.globals.seen = i.round
	next := append(i.next[:0], i.globals)
	size -= objectBytes
	visit := func(list []*object) {
		for _, o := range list {
			// Constants belong to the program, which instances share.
			if o != nil && !o.fixed && o.seen != i.round {
				o.seen = i.round
				next = append(next, o)
			}
		}
	}
	for len(next) > 0 {
		o := next[len(next)-1]
		next = next[:len(next)-1]
		o.close()
		size += objectBytes + int64(len(o.n)+len(o.p))*slotBytes + (int64(len(o.s))+slotBytes-1)/slotBytes*slotBytes
		visit(o.p)
		if o.m != nil {
			size += o.m.bytes()
			visit(o.m.p)
		}
	}
	if cap(next) <= smallObject {
		clear(next[:cap(next)])
		i.next = next
	}
	return size
}

func (m *hashmap) bytes() int64 { return int64(len(m.seq)) * m.t.rowBytes() }

// State is how many bytes package variables hold, with everything that they
// refer to.
func (i *Instance) State() int64 { return i.state }
