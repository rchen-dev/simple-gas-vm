package gasvm

import "fmt"

// verify checks a program that was not made by the compiler just now. It panics
// with a badProgram.
//
// It makes sure that running the program ends: every loop and every call costs
// gas, and no instruction does more work than fits in a frame without paying
// for it. Whatever else may be wrong, such as an offset outside an object, Go
// finds when it happens, and the run fails with ErrInternal.
func (p *Program) verify() {
	fits := func(at, cnt, in layout) bool { return at.n+cnt.n <= in.n && at.p+cnt.p <= in.p }
	require := func(ok bool, what string) {
		if !ok {
			panic(badProgram(what))
		}
	}
	require(p.init < len(p.funcs), "function does not exist")
	require(p.globals.slots() <= maxSlots && fits(p.variables, layout{}, p.globals), "variables are too large")
	for _, e := range p.entries {
		require(e.fn < len(p.funcs), "function does not exist")
		require(len(e.params) <= 8 && len(e.results) < window/2, "too many parameters or results")
	}
	for _, m := range p.maps {
		require(m.key.slots() <= 1000 && m.row().slots() <= maxSlots && len(m.leaves) <= 1000, "map entries are too large")
		for _, l := range m.leaves {
			size := layout{1, 0}
			switch l.kind {
			case leafString:
				size = layout{2, 1}
			case leafPointer:
				size = layout{1, 1}
			}
			require(fits(l.at, size, m.key), "map key is invalid")
		}
	}
	for _, t := range p.tables {
		require(fits(t.at, layout{len(t.n), len(t.p)}, p.globals), "table is outside the variables")
		require(t.header == nil || fits(*t.header, layout{3, 1}, p.globals), "table is outside the variables")
	}
	for _, f := range p.funcs {
		if message := p.verifyFunction(f); message != "" {
			panic(badProgram(fmt.Sprintf("function %s: %s", f.name, message)))
		}
	}
}

func (p *Program) verifyFunction(f *function) string {
	if f.frame.n >= window || f.frame.p >= window || f.closureAt >= f.frame.p {
		return "frame is too large"
	}
	if f.kept.n > len(f.consts) || f.kept.p > len(f.strs) ||
		f.constAt+f.kept.n > f.frame.n || f.strAt+f.kept.p > f.frame.p || f.nilAt+f.nils > f.frame.p {
		return "constants are outside the frame"
	}
	if f.kept.n > maxKept.n || f.kept.p > maxKept.p || f.nils > maxZeros {
		return "too many constants in the frame"
	}
	for _, x := range f.aux {
		if x.cnt.slots() > maxSlots || x.n < -1 {
			return "size is invalid"
		}
	}

	// free marks instructions that a jump reaches without paying.
	free := make([]bool, len(f.code)+1)
	jump := func(from int, to int32, gas uint16) string {
		if to < 0 || int(to) >= len(f.code) {
			return "jump leads outside the function"
		}
		if gas > 0 || f.code[to].op == opGas {
			return ""
		}
		if int(to) <= from {
			// A loop may start with a game function that is called before
			// anything has to be paid.
			for pc := int(to); f.code[pc].op != opGas; pc++ {
				switch f.code[pc].op {
				case opJmp, opJnz, opJz, opJeq, opJne, opJlt, opJle, opJltu, opJleu, opSwitch, opSwitchStr, opRet, opPanic:
					return "loop costs no gas"
				}
				if pc+1 == len(f.code) {
					return "function has no end"
				}
			}
		}
		free[to] = true
		return ""
	}
	for pc, i := range f.code {
		// Which list imm is an index of, or how many slots are moved.
		list, slots := -1, layout{}
		switch i.op {
		case opGas:
			if i.imm <= 0 {
				return "gas is not positive"
			}
		case opJmp, opJnz, opJz, opJeq, opJne, opJlt, opJle, opJltu, opJleu:
			if message := jump(pc, i.imm, i.e); message != "" {
				return message
			}
		case opSwitch, opSwitchStr:
			if i.imm < 0 || int(i.imm) >= len(f.switches) {
				return "operand is out of range"
			}
			t := &f.switches[i.imm]
			message := jump(pc, t.other, 0)
			for _, to := range t.dense {
				message = max(message, jump(pc, to, 0))
			}
			for _, to := range t.sparse {
				message = max(message, jump(pc, to, 0))
			}
			for _, to := range t.texts {
				message = max(message, jump(pc, to, 0))
			}
			if message != "" {
				return message
			}
		case opCall:
			list = len(p.funcs)
		case opHost:
			list = len(p.hosts)
		case opMath:
			list = len(mathTable)
		case opMapMake:
			list = len(p.maps)
		case opText:
			list = len(f.strs)
		case opConst:
			list = len(f.consts)
		case opLdFN, opStFN, opLdGN, opStGN, opLdPN, opStPN, opLdSN, opStSN, opMapGet, opMapNext, opAppendVal:
			list = len(f.aux)
			if i.imm >= 0 && int(i.imm) < list {
				slots = f.aux[i.imm].cnt
				if n := f.aux[i.imm].n; i.op == opAppendVal {
					if n < 0 || n > window {
						return "size is invalid"
					}
					slots = slots.times(int(n))
				}
			}
		case opNew, opMake, opSlice, opAppend, opCopy, opClear, opScale, opLeaG, opLeaP, opLeaS, opLdGi, opStGi, opStrSub:
			list = len(f.aux)
		case opInvalid:
			return "instruction is invalid"
		}
		if list >= 0 && (i.imm < 0 || int(i.imm) >= list) {
			return "operand is out of range"
		}
		if slots.n > window || slots.p > window {
			return "too many slots are moved at once"
		}
	}

	// Between a call and whatever came before it, gas must have been paid.
	paid := false
	for pc, i := range f.code {
		if free[pc] {
			paid = false
		}
		switch i.op {
		case opGas:
			paid = true
		case opCall, opCallV:
			if !paid {
				return "call costs no gas"
			}
			paid = false
		}
	}
	if len(f.code) == 0 {
		return "function is empty"
	}
	switch f.code[len(f.code)-1].op {
	case opJmp, opRet, opPanic, opSwitch, opSwitchStr:
	default:
		return "function has no end"
	}
	return ""
}
