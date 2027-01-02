package proxymem

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/netpolicy"
)

// The default is the baseline and half of the connections each holding a body, in
// whole MiB. The table fixes the numbers, so a change to a limit or to a measured
// part shows up here and in the docs.
func TestDefaultMiB(t *testing.T) {
	if BaselineMiB != 131+310+10+50 {
		t.Errorf("baseline = %d", BaselineMiB)
	}
	if got := BodyMiB(); got != 120 {
		t.Errorf("one body of %d MiB costs %d MiB, want 120 (7.5 copies of 16 MiB)", netpolicy.DefaultBodyLimit>>20, got)
	}
	if got := DefaultMiB(); got != 501+64*120/2 {
		t.Errorf("default = %d MiB, want %d", got, 501+64*120/2)
	}
	if got := DefaultMiB(); got != 4341 {
		t.Errorf("default = %d MiB, want 4341", got)
	}
}

// The memory follows the number of connections: the baseline and 60 MiB for each, which is half
// of a body of 120 MiB. The numbers are the worked examples of docs/network.md, which a test below
// reads back. At the default it is the default.
func TestMiBForFollowsTheConnections(t *testing.T) {
	for conns, want := range map[int]int64{MinConns: 981, 16: 1461, 32: 2421, DefaultConns: 4341, MaxConnsLimit: 15861} {
		if got := MiBFor(conns); got != want {
			t.Errorf("MiBFor(%d) = %d, want %d", conns, got, want)
		}
		if conns != DefaultConns && MiBFor(conns) == DefaultMiB() {
			t.Errorf("MiBFor(%d) is the default", conns)
		}
	}
	if MiBFor(DefaultConns) != DefaultMiB() {
		t.Errorf("MiBFor(%d) = %d, and DefaultMiB() = %d", DefaultConns, MiBFor(DefaultConns), DefaultMiB())
	}
	if Conns(0) != DefaultConns || Conns(16) != 16 {
		t.Errorf("Conns: %d %d", Conns(0), Conns(16))
	}
	// More connections never give less memory, and every step is the same size.
	for n := MinConns; n < MaxConnsLimit; n++ {
		if d := MiBFor(n+1) - MiBFor(n); d < 59 || d > 61 {
			t.Fatalf("from %d to %d connections the memory grows by %d MiB", n, n+1, d)
		}
	}
	// The limits hold what the docs say: the memory at the top is a machine's worth, and the
	// bottom is more than the baseline.
	if MiBFor(MinConns) <= BaselineMiB || MiBFor(MaxConnsLimit) > 16<<10 {
		t.Errorf("the limits give %d and %d MiB", MiBFor(MinConns), MiBFor(MaxConnsLimit))
	}
}

// RoomForBodies counts full size bodies above the baseline.
func TestRoomForBodies(t *testing.T) {
	for _, tc := range []struct{ mib, want int64 }{
		{0, 0}, {BaselineMiB - 1, 0}, {BaselineMiB, 0}, {BaselineMiB + 119, 0}, {BaselineMiB + 120, 1},
		{1024, 4}, {DefaultMiB(), DefaultConns / 2}, {DefaultMiB() - 1, DefaultConns/2 - 1},
	} {
		if got := RoomForBodies(tc.mib); got != tc.want {
			t.Errorf("RoomForBodies(%d) = %d, want %d", tc.mib, got, tc.want)
		}
	}
}

// The default is a whole number of MiB, and not under what the formula says.
func TestDefaultIsRoundedUp(t *testing.T) {
	exact := float64(BaselineMiB) + float64(DefaultConns)*float64(netpolicy.DefaultBodyLimit)*BodyCopies/MiB/2
	if float64(DefaultMiB()) < exact {
		t.Errorf("default %d is under the formula's %.2f", DefaultMiB(), exact)
	}
	if float64(DefaultMiB())-exact >= float64(DefaultConns) {
		t.Errorf("default %d is far over the formula's %.2f", DefaultMiB(), exact)
	}
}

// docs/network.md states the default and the parts, and fails here when they change.
func TestDocsStateTheDefault(t *testing.T) {
	b, err := os.ReadFile("../../docs/network.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	i := strings.Index(doc, "## The Proxy's Memory")
	if i < 0 {
		t.Fatal("docs/network.md has no section The Proxy's Memory")
	}
	sec := doc[i:]
	if j := strings.Index(sec[3:], "\n## "); j >= 0 {
		sec = sec[:j+3]
	}
	for _, want := range []int64{SearchMiB, ListsMiB, BudgetMiB, RuntimeMiB, BaselineMiB, BodyMiB(), DefaultMiB(), DefaultConns, MinConns, MaxConnsLimit, int64(netpolicy.DefaultBodyLimit >> 20)} {
		if !strings.Contains(sec, strconv.FormatInt(want, 10)) {
			t.Errorf("the section does not say %d", want)
		}
	}
	for _, want := range []string{"max_connections", "proxy_memory"} {
		if !strings.Contains(sec, want) {
			t.Errorf("the section does not name %s", want)
		}
	}
	// The worked examples are a table, and each row is what MiBFor gives. It has the
	// examples that the maintainer asked for and the two ends.
	rows := regexp.MustCompile(`(?m)^\|\s*(\d+)(?: \(the default\))?\s*\|\s*(\d+) MiB\s*\|\s*(\d+) MiB\s*\|`).FindAllStringSubmatch(sec, -1)
	seen := map[int]bool{}
	for _, r := range rows {
		n, _ := strconv.Atoi(r[1])
		extra, _ := strconv.ParseInt(r[2], 10, 64)
		total, _ := strconv.ParseInt(r[3], 10, 64)
		if total != MiBFor(n) || extra != MiBFor(n)-BaselineMiB {
			t.Errorf("the table says %d connections need %d MiB over the baseline and %d in all, and the code says %d and %d", n, extra, total, MiBFor(n)-BaselineMiB, MiBFor(n))
		}
		seen[n] = true
	}
	for _, n := range []int{16, 32, DefaultConns, MinConns, MaxConnsLimit} {
		if !seen[n] {
			t.Errorf("the table has no row for %d connections", n)
		}
	}
}
