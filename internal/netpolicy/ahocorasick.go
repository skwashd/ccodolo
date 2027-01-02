package netpolicy

// A small Aho-Corasick automaton, written here so that the proxy sidecar needs
// no dependency for it. It finds every pattern in one pass over the input, in
// time that depends on the length of the input and not on the number of
// patterns, which is what a body of 8 MiB searched for a few dozen forms of a
// few secrets needs.
//
// The automaton is a complete DFA. Bytes are folded into classes first: only the
// bytes that occur in some pattern have a class of their own, and every other
// byte shares one. The table is then nodes by classes, and not nodes by 256,
// which is a quarter of the memory or less, and fits the cache better.
//
// It holds patterns, which are secrets in their several forms. It lives in the
// memory of the proxy sidecar and is never written anywhere. See SecretSet.

type automaton struct {
	class  [256]uint8
	nc     int
	next   []int32   // state*nc + class -> state
	out    [][]int32 // pattern ids that end at a state, fail links included
	npat   int
	states int
}

// buildAutomaton makes the automaton for patterns. A pattern may be any bytes
// and must not be empty. The id of a pattern is its index in the slice.
func buildAutomaton(patterns [][]byte) *automaton {
	a := &automaton{npat: len(patterns)}
	var used [256]bool
	for _, p := range patterns {
		for _, b := range p {
			used[b] = true
		}
	}
	// Class 0 is every byte that no pattern has. It never leaves the start
	// state's own row, so it needs no node of its own.
	nc := 1
	for b := 0; b < 256; b++ {
		if used[b] {
			a.class[b] = uint8(nc)
			nc++
		}
	}
	a.nc = nc

	// The trie, with children as rows of the table. -1 is no child yet.
	row := func() []int32 {
		r := make([]int32, nc)
		for i := range r {
			r[i] = -1
		}
		return r
	}
	next := row()
	out := [][]int32{nil}
	for id, p := range patterns {
		s := int32(0)
		for _, b := range p {
			c := int(a.class[b])
			if next[int(s)*nc+c] < 0 {
				next[int(s)*nc+c] = int32(len(out))
				next = append(next, row()...)
				out = append(out, nil)
			}
			s = next[int(s)*nc+c]
		}
		out[s] = append(out[s], int32(id))
	}
	a.states = len(out)

	// Failure links, breadth first, and the DFA in the same table: a missing
	// child is the child of the failure state.
	fail := make([]int32, a.states)
	queue := make([]int32, 0, a.states)
	for c := 0; c < nc; c++ {
		if next[c] < 0 {
			next[c] = 0
		} else {
			queue = append(queue, next[c])
		}
	}
	for len(queue) > 0 {
		s := queue[0]
		queue = queue[1:]
		if f := fail[s]; len(out[f]) > 0 {
			out[s] = append(out[s], out[f]...)
		}
		for c := 0; c < nc; c++ {
			t := next[int(s)*nc+c]
			if t < 0 {
				next[int(s)*nc+c] = next[int(fail[s])*nc+c]
				continue
			}
			fail[t] = next[int(fail[s])*nc+c]
			queue = append(queue, t)
		}
	}
	a.next = next
	a.out = out
	return a
}

// scan reads b and calls found with the id of each pattern that ends at each
// byte. found may be called many times for one pattern.
func (a *automaton) scan(b []byte, found func(id int32, end int)) {
	s := int32(0)
	nc := a.nc
	next, out, class := a.next, a.out, &a.class
	for i, c := range b {
		s = next[int(s)*nc+int(class[c])]
		if o := out[s]; o != nil {
			for _, id := range o {
				found(id, i+1)
			}
		}
	}
}

// scanSet sets seen[id] for each pattern that occurs in b, and reports whether
// there was any. It does not call a function for each match, which is faster.
func (a *automaton) scanSet(b []byte, seen []bool) bool {
	s := int32(0)
	nc := a.nc
	next, out, class := a.next, a.out, &a.class
	any := false
	for _, c := range b {
		s = next[int(s)*nc+int(class[c])]
		if o := out[s]; o != nil {
			for _, id := range o {
				seen[id] = true
			}
			any = true
		}
	}
	return any
}

// feed continues a scan from state s over b, and marks seen. It returns the state
// to continue from with the next chunk, so a pattern that straddles two chunks is
// found: the DFA's state is all that is carried.
func (a *automaton) feed(s int32, b []byte, seen []bool) int32 {
	nc := a.nc
	next, out, class := a.next, a.out, &a.class
	for _, c := range b {
		s = next[int(s)*nc+int(class[c])]
		if o := out[s]; o != nil {
			for _, id := range o {
				seen[id] = true
			}
		}
	}
	return s
}
