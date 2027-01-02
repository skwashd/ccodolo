package netpolicy

import "bytes"

// chunkSize is how much of a body is read, unpacked and decoded at a time. The
// search never holds more than a few chunks of a body, whatever its size.
const chunkSize = 64 << 10

// pctStage decodes percent escapes in a stream, a chunk at a time. An escape can
// straddle two chunks, so a '%' in the last two bytes of what it has is kept back
// until the next chunk. The rules are those of percentDecode: a valid %XX is
// decoded, and anything else is left as it is.
type pctStage struct {
	carry []byte
	work  []byte
	buf   []byte
}

// decode returns the decoded form of in, and whether it is the same as in. The result is valid until the next call.
// Input with no '%', and nothing held back, is returned as it is, with no copy.
func (p *pctStage) decode(in []byte) (out []byte, same bool) {
	if len(p.carry) == 0 && bytes.IndexByte(in, '%') < 0 {
		return in, true
	}
	held := len(p.carry) > 0
	p.work = append(p.work[:0], p.carry...)
	p.work = append(p.work, in...)
	p.carry = p.carry[:0]
	data := p.work
	hold := 0
	if n := len(data); n >= 1 && data[n-1] == '%' {
		hold = 1
	} else if n >= 2 && data[n-2] == '%' {
		hold = 2
	}
	body := data[:len(data)-hold]
	p.carry = append(p.carry, data[len(data)-hold:]...)
	p.buf = p.buf[:0]
	decoded := false
	for i := 0; i < len(body); i++ {
		if body[i] == '%' && i+2 < len(body) && unhex(body[i+1]) >= 0 && unhex(body[i+2]) >= 0 {
			p.buf = append(p.buf, byte(unhex(body[i+1])<<4|unhex(body[i+2])))
			i += 2
			decoded = true
			continue
		}
		p.buf = append(p.buf, body[i])
	}
	return p.buf, !held && hold == 0 && !decoded
}

// flush returns what was held back, as it is: it was not an escape. It is valid
// until the next call.
func (p *pctStage) flush() []byte {
	out := append(p.work[:0], p.carry...)
	p.carry = p.carry[:0]
	return out
}

// pipe is a search of one stream: the stream as it is, and the same stream with
// its percent escapes decoded once, twice and three times. Each of the four has
// its own state in the automaton, and all four carry across chunks, so the
// search holds a chunk at a time and finds a secret that straddles any edge.
type pipe struct {
	s     *SecretSet
	seen  []bool
	state [4]int32
	stage [3]pctStage
	plain bool // no '%' yet: all four streams are the same
	// synced[i] is true while stream i+1 is the same as stream i, so one scan of the
	// two is enough.
	synced [3]bool
}

func (s *SecretSet) newPipe() *pipe {
	return &pipe{s: s, seen: make([]bool, s.auto.npat), plain: true}
}

func (p *pipe) scan(level int, b []byte) {
	if len(b) > 0 {
		p.state[level] = p.s.auto.feed(p.state[level], b, p.seen)
	}
}

// write adds a chunk to the stream.
func (p *pipe) write(b []byte) {
	if p.plain {
		if bytes.IndexByte(b, '%') < 0 {
			p.scan(0, b)
			return
		}
		// The first '%': the deeper streams were the same as this one until now, so
		// they start from the state that this one is in.
		p.state[1], p.state[2], p.state[3] = p.state[0], p.state[0], p.state[0]
		p.plain = false
		p.synced = [3]bool{true, true, true}
	}
	p.scan(0, b)
	p.feed(0, b)
}

// feed passes b, which was scanned at level, to the decoder after it.
func (p *pipe) feed(level int, b []byte) {
	if level == 3 {
		return
	}
	out, same := p.stage[level].decode(b)
	if p.synced[level] && same {
		// Nothing changed, and the two streams were the same: the state of the next is the
		// state of this one, which has been advanced over the same bytes.
		p.state[level+1] = p.state[level]
	} else {
		p.synced[level] = false
		p.scan(level+1, out)
	}
	p.feed(level+1, out)
}

// close ends the stream: what the decoders held back is a literal.
func (p *pipe) close() {
	if p.plain {
		return
	}
	for level := 0; level < 3; level++ {
		out := p.stage[level].flush()
		if len(out) == 0 {
			continue
		}
		p.synced[level] = false
		p.scan(level+1, out)
		p.feed(level+1, out)
	}
}

// collect adds the entries that were found to into, and clears what was found.
func (p *pipe) collect(into map[int32]bool) {
	p.close()
	for id, ok := range p.seen {
		if !ok {
			continue
		}
		p.seen[id] = false
		for _, e := range p.s.owners[id] {
			into[e] = true
		}
	}
}

// scanBytes searches b, and the three decodings of it, and adds what it finds to
// into.
func (s *SecretSet) scanBytes(b []byte, into map[int32]bool) {
	if s == nil || s.auto == nil || len(b) < MinSecretLen/2 {
		return
	}
	p := s.newPipe()
	for len(b) > 0 {
		n := min(len(b), chunkSize)
		p.write(b[:n])
		b = b[n:]
	}
	p.collect(into)
}
