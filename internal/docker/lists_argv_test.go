package docker

import (
	"reflect"
	"strings"
	"testing"
)

// With no lists the sidecars' argv is what it was: no argument and no mount. With lists the
// proxy has the cache directory writable and the gateway has it read only, on both runtimes.
func TestListsMountsAreOnlyWhenThereAreLists(t *testing.T) {
	gwOff := gatewayStartSpec("a1b2c3d4", "", "img", "net", "/h/sidecar/logs/a1b2c3d4", "")
	if !reflect.DeepEqual(gwOff.Args, []string{"-log-dir", gatewayLogDir, "-session", "a1b2c3d4"}) || len(gwOff.Mounts) != 1 {
		t.Errorf("a gateway with no lists: %+v", gwOff)
	}
	var proxyOff SidecarSpec
	proxyOff.addLists("")
	if len(proxyOff.Args) != 0 || len(proxyOff.Mounts) != 0 {
		t.Errorf("a proxy with no lists: %+v", proxyOff)
	}

	gw := gatewayStartSpec("a1b2c3d4", "", "img", "net", "/h/sidecar/logs/a1b2c3d4", "/h/sidecar/cache")
	proxy := SidecarSpec{Args: []string{"-log-dir", proxyLogDir}, Mounts: []SidecarMount{{Host: "/h/sidecar/logs/a1b2c3d4", Container: proxyLogDir}}}
	proxy.addLists("/h/sidecar/cache")
	for _, rt := range []Runtime{RuntimeDocker, RuntimeApple} {
		g, err := sidecarRunArgs(rt, gw)
		if err != nil {
			t.Fatal(err)
		}
		p, err := sidecarRunArgs(rt, proxy)
		if err != nil {
			t.Fatal(err)
		}
		gj, pj := strings.Join(g, " "), strings.Join(p, " ")
		// Docker writes a mount as --mount with keys, and Apple's runtime as -v.
		ro, rw := "source=/h/sidecar/cache,target="+ListsCacheDir+",readonly", "source=/h/sidecar/cache,target="+ListsCacheDir
		if rt == RuntimeApple {
			ro, rw = "-v /h/sidecar/cache:"+ListsCacheDir+":ro", "-v /h/sidecar/cache:"+ListsCacheDir
		}
		if !strings.Contains(gj, "-cache-dir "+ListsCacheDir) || !strings.Contains(gj, ro) {
			t.Errorf("%v gateway: %s", rt, gj)
		}
		if !strings.Contains(pj, "-cache-dir "+ListsCacheDir) || !strings.Contains(pj, rw) || strings.Contains(pj, ro) {
			t.Errorf("%v proxy: %s", rt, pj)
		}
	}
}
