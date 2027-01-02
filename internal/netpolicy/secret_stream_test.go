package netpolicy

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"math/rand"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func found(set *SecretSet, text []byte) bool {
	into := map[int32]bool{}
	set.scanBytes(text, into)
	return len(into) > 0
}

// A secret that straddles the edge of two chunks is found, at every offset of the
// edge, in every form. The DFA's state is what carries across.
func TestSecretStraddlingAChunkEdgeIsFoundAtEveryOffset(t *testing.T) {
	v := fakeValue("straddle", "the", "chunk", "edge", "0123456789")
	set, err := NewSecretSet([]SecretInput{held("T", v)})
	if err != nil {
		t.Fatal(err)
	}
	forms := map[string][]byte{
		"plain":   v,
		"b64":     []byte(base64.StdEncoding.EncodeToString(append([]byte("xy"), v...))),
		"hex":     []byte(hex.EncodeToString(v)),
		"escaped": []byte(url.QueryEscape(url.QueryEscape(string(v)))),
		// Every byte escaped, so every % has its two digits next to it.
		"all escaped": []byte(percentAll(v, "0123456789ABCDEF")),
		"mixed":       []byte("straddle%2Dthe-chunk%2dedge-0123456789"),
	}
	filler := bytes.Repeat([]byte("z"), chunkSize*2)
	for name, f := range forms {
		for off := 0; off <= len(f); off++ {
			text := append(append(append([]byte{}, filler[:chunkSize-off]...), f...), filler[:100]...)
			if !found(set, text) {
				t.Fatalf("%s: not found when the form starts %d bytes before the edge", name, off)
			}
		}
	}
	// A percent escape split by the edge (the % is the last byte, or one before it) decodes.
	for _, cut := range []int{1, 2} {
		e := []byte("%73traddle%2Dthe%2Dchunk%2Dedge%2D0123456789")
		text := append(append([]byte{}, filler[:chunkSize-cut]...), e...)
		if !found(set, text) {
			t.Errorf("an escape split %d bytes from the edge was not found", cut)
		}
	}
}

func TestPercentStageMatchesPercentDecode(t *testing.T) {
	rng := rand.New(rand.NewSource(5))
	for i := 0; i < 500; i++ {
		in := make([]byte, rng.Intn(60))
		for j := range in {
			in[j] = "%%%0123456789abcdefABCDEFxyz+ "[rng.Intn(30)]
		}
		want, _ := percentDecode(in)
		var p pctStage
		var got []byte
		for len(in) > 0 {
			n := 1 + rng.Intn(5)
			n = min(n, len(in))
			o, _ := p.decode(in[:n])
			got = append(got, o...)
			in = in[n:]
		}
		got = append(got, p.flush()...)
		if !bytes.Equal(got, want) {
			t.Fatalf("chunks gave %q, whole gave %q", got, want)
		}
	}
}

// percentDecode is the whole input at once, which the stage must agree with. The
// search itself no longer uses it.
func percentDecode(b []byte) ([]byte, bool) {
	out := make([]byte, 0, len(b))
	changed := false
	for i := 0; i < len(b); i++ {
		if b[i] == '%' && i+2 < len(b)+0 && unhex(b[i+1]) >= 0 && unhex(b[i+2]) >= 0 {
			out = append(out, byte(unhex(b[i+1])<<4|unhex(b[i+2])))
			i += 2
			changed = true
			continue
		}
		out = append(out, b[i])
	}
	return out, changed
}

// Item 2: a gzip stream that fails part way is searched as far as it unpacked.
func TestBrokenGzipIsSearchedAsFarAsItUnpacked(t *testing.T) {
	r := newRig(t)
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	rng := rand.New(rand.NewSource(2))
	filler := make([]byte, 20000)
	_, _ = rng.Read(filler)
	_, _ = w.Write([]byte("header " + realGH + " trailer "))
	_, _ = w.Write(filler)
	_ = w.Close()
	good := buf.Bytes()

	badTrailer := append([]byte{}, good...)
	badTrailer[len(badTrailer)-5] ^= 0xff // the CRC
	short := good[:len(good)-4000]

	for name, body := range map[string][]byte{"bad trailer": badTrailer, "cut short": short} {
		d := func(host string) Decision {
			st := &State{Policy: r.policy, Secrets: r.set}
			return Decide(Request{Method: "POST", URL: "/", Host: host, SNI: host, Headers: map[string][]string{"Content-Encoding": {"gzip"}}, Body: body}, st)
		}
		for _, host := range []string{"example.com", "unlisted.test"} {
			if got := d(host); got.Allow || got.Code != CodeSecretLeak || got.Secret != "GH_TOKEN" {
				t.Errorf("%s to %s: %+v", name, host, got)
			}
		}
	}
	// Without the secret, the same failures pass an allowed host and are marked.
	var clean bytes.Buffer
	w = gzip.NewWriter(&clean)
	_, _ = w.Write(filler)
	_ = w.Close()
	b := clean.Bytes()[:clean.Len()-3000]
	st := &State{Policy: r.policy, Secrets: r.set}
	if d := Decide(Request{Method: "POST", URL: "/", Host: "example.com", SNI: "example.com", Headers: map[string][]string{"Content-Encoding": {"gzip"}}, Body: b}, st); !d.Allow || !d.Unreadable {
		t.Errorf("a cut stream with no secret: %+v", d)
	}
}

// The memory of the search does not depend on the size of the body: many large
// gzip bodies at once, at most MaxUnpacking at a time, keep the heap small.
func TestManyLargeGzipBodiesAtOnceKeepTheHeapSmall(t *testing.T) {
	if testing.Short() {
		t.Skip("NOT RUN: slow test, skipped with -short")
	}
	r := newRig(t)
	rng := rand.New(rand.NewSource(3))
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	chunk := make([]byte, 1<<20)
	for i := 0; i < 24; i++ { // 24 MiB unpacked, a few hundred KiB packed
		_, _ = rng.Read(chunk[:64])
		_, _ = w.Write(chunk)
	}
	_ = w.Close()
	body := buf.Bytes()

	oldWait := unpackWait
	unpackWait = 30 * time.Second
	defer func() { unpackWait = oldWait }()

	runtime.GC()
	var base runtime.MemStats
	runtime.ReadMemStats(&base)
	var peak atomic.Uint64
	stop := make(chan struct{})
	go func() {
		var m runtime.MemStats
		for {
			select {
			case <-stop:
				return
			default:
			}
			runtime.ReadMemStats(&m)
			if m.HeapAlloc > peak.Load() {
				peak.Store(m.HeapAlloc)
			}
			time.Sleep(2 * time.Millisecond)
		}
	}()
	var wg sync.WaitGroup
	var passed atomic.Int32
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			st := &State{Policy: r.policy, Secrets: r.set}
			d := Decide(Request{Method: "POST", URL: "/", Host: "example.com", SNI: "example.com", Headers: map[string][]string{"Content-Encoding": {"gzip"}}, Body: body}, st)
			if d.Allow {
				passed.Add(1)
			}
		}()
	}
	wg.Wait()
	close(stop)
	if passed.Load() != 16 {
		t.Errorf("%d of 16 passed", passed.Load())
	}
	// 16 requests of 24 MiB unpacked would be 384 MiB if each were held. Four at a
	// time, a chunk each in four streams, is a few MiB.
	growth := int64(peak.Load()) - int64(base.HeapAlloc)
	t.Logf("peak heap growth %d KiB for 16 bodies of 24 MiB unpacked (%d KiB packed each)", growth>>10, len(body)>>10)
	const bound = 48 << 20
	if growth > bound {
		t.Errorf("the heap grew by %d MiB, over the %d MiB bound", growth>>20, bound>>20)
	}
}

func TestUnpackingWaitsAndThenRefuses(t *testing.T) {
	r := newRig(t)
	oldWait := unpackWait
	unpackWait = 50 * time.Millisecond
	defer func() { unpackWait = oldWait }()
	for i := 0; i < MaxUnpacking; i++ {
		r.set.slots <- struct{}{}
	}
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	_, _ = w.Write([]byte("hello"))
	_ = w.Close()
	st := &State{Policy: r.policy, Secrets: r.set}
	d := Decide(Request{Method: "POST", URL: "/", Host: "example.com", SNI: "example.com", Headers: map[string][]string{"Content-Encoding": {"gzip"}}, Body: buf.Bytes()}, st)
	if d.Allow || d.Code != CodeTimeout {
		t.Errorf("with no place to unpack: %+v", d)
	}
	<-r.set.slots
	if d := Decide(Request{Method: "POST", URL: "/", Host: "example.com", SNI: "example.com", Headers: map[string][]string{"Content-Encoding": {"gzip"}}, Body: buf.Bytes()}, st); !d.Allow {
		t.Errorf("with a free place: %+v", d)
	}
}

// Item 4: the table has a size that does not grow with a long value, and a whole
// value in any form is still found by the window.
func TestTableSizeForLongValuesAndTheWindowFindsTheWhole(t *testing.T) {
	for _, n := range []int{1 << 10, 10 << 10, 50 << 10} {
		v, ph := pemLike(n, 1), pemLike(n, 2)
		set, err := NewSecretSet([]SecretInput{{Name: "KEY", Value: v, Credential: true, Placeholder: ph, Hosts: []string{"a.test"}}})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("value of %6d bytes, and a placeholder as long: table %7d bytes", n, set.TableBytes())
		if set.TableBytes() > 2<<20 {
			t.Errorf("%d bytes: table %d", n, set.TableBytes())
		}
		if got := set.Shortened(); len(got) != 1 || got[0] != "KEY" {
			t.Errorf("shortened = %v", got)
		}
		whole := map[string][]byte{
			"plain": v, "url": []byte(url.QueryEscape(string(v))), "hex": []byte(hex.EncodeToString(v)),
			"b64":  []byte(base64.StdEncoding.EncodeToString(v)),
			"b64@": []byte(base64.StdEncoding.EncodeToString(append([]byte("ab"), v...))),
		}
		for name, f := range whole {
			if !found(set, append([]byte("x="), f...)) {
				t.Errorf("%d bytes: the whole value as %s was not found", n, name)
			}
		}
		if found(set, []byte("nothing to see here, nothing at all")) {
			t.Error("found in unrelated text")
		}
	}
}

func TestTheLargestSetFitsAndTooManyAreRefusedByName(t *testing.T) {
	var in []SecretInput
	for i := 0; i < 20; i++ {
		in = append(in, SecretInput{Name: fmt.Sprintf("CRED_%d", i), Credential: true, Hosts: []string{"a.test"}, Value: pemLike(50<<10, int64(i)), Placeholder: pemLike(50<<10, int64(100+i))})
	}
	for i := 0; i < MaxSecrets-20; i++ {
		in = append(in, held(fmt.Sprintf("HELD_%02d", i), pemLike(50<<10, int64(200+i))))
	}
	set, err := NewSecretSet(in)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("20 credentials and 44 held secrets of 50 KB: table %d MiB", set.TableBytes()>>20)
	if set.TableBytes() > MaxTableBytes {
		t.Errorf("table %d", set.TableBytes())
	}
	if len(set.Shortened()) != MaxSecrets {
		t.Errorf("shortened = %d", len(set.Shortened()))
	}
	// More is an error that names the ones over, and not a quiet drop.
	in = append(in, held("ONE_TOO_MANY", fakeValue("value", "aaaaaaaa")))
	if _, err := NewSecretSet(in); err == nil || !strings.Contains(err.Error(), "ONE_TOO_MANY") {
		t.Errorf("err = %v", err)
	}
	var creds []SecretInput
	for i := 0; i <= MaxSecrets; i++ {
		creds = append(creds, SecretInput{Name: fmt.Sprintf("C%d", i), Credential: true, Hosts: []string{"a.test"}, Value: fakeValue("value", fmt.Sprint(i), "aaaaaaaa"), Placeholder: fakeValue("place", fmt.Sprint(i), "bbbbbbbb")})
	}
	if _, err := NewSecretSet(creds); err == nil {
		t.Error("too many credentials was accepted")
	}
}

func TestTwoHeldValuesWithTheSameBytesAreSearchedOnceAndNamedTogether(t *testing.T) {
	v := []byte("same-value-in-both-0123456789")
	set, err := NewSecretSet([]SecretInput{held("A", v), held("B", v)})
	if err != nil {
		t.Fatal(err)
	}
	// The value's forms once, and the two placeholders' forms: a form that two names
	// share is one pattern with two owners.
	if want := len(secretForms(v)) + len(secretForms(held("A", nil).Placeholder)) + len(secretForms(held("B", nil).Placeholder)); set.auto.npat != want {
		t.Errorf("%d patterns, want %d: a form was searched twice", set.auto.npat, want)
	}
	names := map[string]bool{}
	for _, m := range set.Find(v) {
		names[m.Name] = true
	}
	if !names["A"] || !names["B"] {
		t.Errorf("names = %v", names)
	}
	if strings.Contains(fmt.Sprint(set), string(v)) {
		t.Error("printed")
	}
}

// The streaming search finds what the whole text, decoded up to three times and
// searched each time, would hold, whatever the chunks are.
func TestStreamingAgreesWithDecodingTheWhole(t *testing.T) {
	v := []byte("stream-secret-value-0123")
	set, err := NewSecretSet([]SecretInput{held("T", v)})
	if err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewSource(11))
	pieces := []string{string(v), url.QueryEscape(string(v)), percentAll(v, "0123456789abcdef"), "%25" + percentAll(v[:6], "0123456789ABCDEF") + string(v[6:]),
		"%", "%2", "%4", "x", "%zz", "abc", "%25", "%2525"}
	for i := 0; i < 3000; i++ {
		var text []byte
		for j := 0; j < 1+rng.Intn(8); j++ {
			text = append(text, pieces[rng.Intn(len(pieces))]...)
		}
		// Reference: the whole text, then decoded up to three times.
		want := false
		cur := text
		for r := 0; r < 4; r++ {
			if len(set.Find(cur)) > 0 {
				want = true
			}
			var ch bool
			if cur, ch = percentDecode(cur); !ch {
				break
			}
		}
		p := set.newPipe()
		for rest := text; len(rest) > 0; {
			n := min(1+rng.Intn(7), len(rest))
			p.write(rest[:n])
			rest = rest[n:]
		}
		into := map[int32]bool{}
		p.collect(into)
		if got := len(into) > 0; got != want {
			t.Fatalf("text %q: streaming found=%v, whole found=%v", text, got, want)
		}
	}
}
