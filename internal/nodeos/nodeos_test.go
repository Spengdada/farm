package nodeos

import "testing"

func TestLookupOnlyOffersOperatingSystems(t *testing.T) {
	for _, name := range []string{"windows", "Windows", "linux", "Linux"} {
		if _, ok := Lookup(name); !ok {
			t.Fatalf("Lookup(%q) 应命中", name)
		}
	}
	if _, ok := Lookup("server"); ok {
		t.Fatal("接入不再有设备类型选择，server 不应命中")
	}
}

func TestNextIDAndDefaultAlias(t *testing.T) {
	s, _ := Lookup("windows")
	if got := NextID(s, []string{"pc1", "pc2"}); got != "pc3" {
		t.Fatalf("NextID = %q, want pc3", got)
	}
	if got := DefaultAlias(s, "pc3"); got != "pc3" {
		t.Fatalf("DefaultAlias = %q", got)
	}
	linux, _ := Lookup("linux")
	if got := NextID(linux, []string{"work1", "work2", "work3"}); got != "work4" {
		t.Fatalf("NextID linux = %q", got)
	}
}
