package docker

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestListSidecarsArgsAndParse(t *testing.T) {
	got := listSidecarsArgs(RuntimeDocker, RoleProxy)
	if !slices.Equal(got, []string{"ps", "--filter", "label=ccodolo.role=proxy", "--filter", "status=running", "--format", "{{.Names}}\t{{.Label \"ccodolo.project\"}}"}) {
		t.Errorf("docker: %v", got)
	}
	refs, err := parseSidecarList(RuntimeDocker, RoleProxy, []byte("ccodolosc-proxy-0a1b2c3d\ttriage\nccodolosc-proxy-zzzzzzzz\t\nccodolosc-git-0a1b2c3d\t\nother\nccodolosc-proxy-1a1a1a1a\n"))
	if err != nil || len(refs) != 2 || refs[0] != (SidecarRef{ID: "0a1b2c3d", Name: "ccodolosc-proxy-0a1b2c3d", Project: "triage"}) || refs[1].Project != "" {
		t.Errorf("%v %v", refs, err)
	}
	apple := []byte(`[
 {"id":"ccodolosc-proxy-aaaaaaaa","configuration":{"id":"ccodolosc-proxy-aaaaaaaa","labels":{"ccodolo.role":"proxy"}},"status":{"state":"running"}},
 {"id":"ccodolosc-proxy-bbbbbbbb","configuration":{"id":"ccodolosc-proxy-bbbbbbbb","labels":{"ccodolo.role":"proxy"}},"status":{"state":"stopped"}},
 {"id":"ccodolosc-git-cccccccc","configuration":{"id":"ccodolosc-git-cccccccc","labels":{"ccodolo.role":"git-gateway"}},"status":{"state":"running"}}
]`)
	refs, err = parseSidecarList(RuntimeApple, RoleProxy, apple)
	if err != nil || len(refs) != 1 || refs[0].ID != "aaaaaaaa" {
		t.Errorf("apple: %v %v", refs, err)
	}
	if _, err := parseSidecarList(RuntimeApple, RoleProxy, []byte("nope")); err == nil {
		t.Error("bad JSON was accepted")
	}
}

// The policy goes on standard input and never in argv, and the sidecar is not
// run as the agent's user.
func TestReloadAndStatusUseExecWithTheDocumentOnStandardInput(t *testing.T) {
	var got []Invocation
	b := Backend{Runtime: RuntimeDocker, Run: func(_ context.Context, inv Invocation) ([]byte, error) {
		got = append(got, inv)
		return []byte(`{"version":1}`), nil
	}}
	doc := []byte(`{"kind":"reload","policy":"SECRETISH"}`)
	if _, err := b.Reload(context.Background(), "ccodolosc-proxy-0a1b2c3d", "/usr/local/bin/ccodolo-proxy", doc); err != nil {
		t.Fatal(err)
	}
	if _, err := b.SidecarStatus(context.Background(), "ccodolosc-proxy-0a1b2c3d", "/usr/local/bin/ccodolo-proxy"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got[0].Args, []string{"exec", "-i", "ccodolosc-proxy-0a1b2c3d", "/usr/local/bin/ccodolo-proxy", "reload"}) || string(got[0].Stdin) != string(doc) {
		t.Errorf("reload: %+v", got[0])
	}
	if !slices.Equal(got[1].Args, []string{"exec", "ccodolosc-proxy-0a1b2c3d", "/usr/local/bin/ccodolo-proxy", "status"}) || got[1].Stdin != nil {
		t.Errorf("status: %+v", got[1])
	}
	for _, inv := range got {
		if strings.Contains(strings.Join(inv.Args, " "), "SECRETISH") || slices.Contains(inv.Args, "--user") {
			t.Errorf("argv: %v", inv.Args)
		}
	}
	// A refusal is the answer, and is not tried again.
	calls := 0
	b.Run = func(context.Context, Invocation) ([]byte, error) { calls++; return nil, errors.New("refused") }
	if _, err := b.Reload(context.Background(), "n", "p", doc); err == nil || calls != 1 {
		t.Errorf("calls = %d, err = %v", calls, err)
	}
}

// A sidecar started for a project is labelled with it, on both runtimes, and the
// list reads the label back. Without a project there is no label.
func TestSidecarsCarryTheProjectLabel(t *testing.T) {
	for _, rt := range []Runtime{RuntimeDocker, RuntimeApple} {
		spec := SidecarSpec{Role: RoleProxy, ID: "0a1b2c3d", Project: "triage", Image: "img", Network: "n"}
		args, err := sidecarRunArgs(rt, spec)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(args, "ccodolo.project=triage") {
			t.Errorf("%s: no project label: %v", rt, args)
		}
		spec.Project = ""
		args, _ = sidecarRunArgs(rt, spec)
		if strings.Contains(strings.Join(args, " "), "ccodolo.project") {
			t.Errorf("%s: a label with no project: %v", rt, args)
		}
	}
	apple := []byte(`[{"id":"ccodolosc-proxy-aaaaaaaa","configuration":{"id":"ccodolosc-proxy-aaaaaaaa","labels":{"ccodolo.role":"proxy","ccodolo.project":"triage"}},"status":{"state":"running"}}]`)
	refs, err := parseSidecarList(RuntimeApple, RoleProxy, apple)
	if err != nil || len(refs) != 1 || refs[0].Project != "triage" {
		t.Errorf("%v %v", refs, err)
	}
}
