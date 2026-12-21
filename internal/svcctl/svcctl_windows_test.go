//go:build windows

package svcctl

import "testing"

// 不存在的服务必须返回 not_installed，而不是把 access denied / 空指针抛给面板。
func TestQueryMissingService(t *testing.T) {
	st := Query("farm-svcctl-test-does-not-exist")
	if st.Installed {
		t.Fatalf("missing service reported as installed: %+v", st)
	}
	if st.State != "not_installed" {
		t.Fatalf("state = %q, want not_installed", st.State)
	}
}
