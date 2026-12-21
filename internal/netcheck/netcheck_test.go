package netcheck

import "testing"

func TestSummarizePrefersDefaultInterface(t *testing.T) {
	rep := summarize([]Address{
		{Interface: "docker0", IPv4: "172.17.0.1", Verdict: Unknown},
		{Interface: "eth0", IPv4: "10.0.0.5", Default: true, Verdict: Static, Evidence: "ifcfg BOOTPROTO=none"},
	})
	if !rep.OK() {
		t.Fatalf("默认出口是静态地址时应该通过，实际 %+v", rep)
	}
	if rep.Verdict != Static {
		t.Fatalf("verdict = %q, want static", rep.Verdict)
	}
}

func TestSummarizeDynamicFails(t *testing.T) {
	rep := summarize([]Address{
		{Interface: "eth0", IPv4: "10.0.0.5", Default: true, Verdict: Dynamic, Evidence: "ifcfg BOOTPROTO=dhcp"},
	})
	if rep.OK() {
		t.Fatalf("DHCP 地址不应该通过：%+v", rep)
	}
	if rep.Verdict != Dynamic {
		t.Fatalf("verdict = %q", rep.Verdict)
	}
}

func TestSummarizeEmpty(t *testing.T) {
	rep := summarize(nil)
	if rep.OK() || rep.Verdict != Unknown {
		t.Fatalf("空结果应该是 unknown：%+v", rep)
	}
	if rep.Summary == "" {
		t.Fatal("空结果也要有 summary")
	}
}

func TestSummarizeUnknownStaysUnknown(t *testing.T) {
	rep := summarize([]Address{{Interface: "eth0", IPv4: "10.0.0.5", Default: true, Verdict: Unknown}})
	if rep.OK() || rep.Verdict != Unknown {
		t.Fatalf("unknown 不能当成通过：%+v", rep)
	}
}

func TestIsLoopbackHost(t *testing.T) {
	for _, h := range []string{"127.0.0.1", "::1", "[::1]", "localhost"} {
		if !IsLoopbackHost(h) {
			t.Errorf("%q 应该算回环", h)
		}
	}
	for _, h := range []string{"", "0.0.0.0", "::", "10.144.0.1", "example.com"} {
		if IsLoopbackHost(h) {
			t.Errorf("%q 不应该算回环", h)
		}
	}
}
