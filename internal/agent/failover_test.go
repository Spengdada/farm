package agent

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

var (
	testFP1 = strings.Repeat("AA", 32)
	testFP2 = strings.Repeat("BB", 32)
	testFP3 = strings.Repeat("CC", 32)
)

func TestNewSplitsHubList(t *testing.T) {
	a, err := New(Options{
		NodeID:      "n1",
		Token:       "tok",
		Hub:         "10.144.0.1:8710, 10.144.0.2:8710 ,10.144.0.1:8710",
		Fingerprint: testFP1,
		WorkDir:     t.TempDir(),
	}, testLog())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"10.144.0.1:8710", "10.144.0.2:8710"}
	if !reflect.DeepEqual(a.opt.Hubs, want) {
		t.Fatalf("逗号串没拆对，得到 %v", a.opt.Hubs)
	}
}

func TestNewRejectsEmptyHub(t *testing.T) {
	if _, err := New(Options{NodeID: "n1", Token: "tok", Fingerprint: testFP1, WorkDir: t.TempDir()}, testLog()); err == nil {
		t.Fatal("没有 hub 地址也该报错")
	}
}

// 默认安全：不配指纹必须启动失败；只有显式 --insecure 才能进调试模式。
func TestNewRequiresFingerprintUnlessExplicitInsecure(t *testing.T) {
	if _, err := New(Options{NodeID: "n1", Token: "tok", Hub: "10.144.0.1:8710", WorkDir: t.TempDir()}, testLog()); err == nil {
		t.Fatal("缺少指纹时应启动失败")
	}
	if _, err := New(Options{NodeID: "n1", Token: "tok", Hub: "10.144.0.1:8710", Fingerprint: "not-a-fp", WorkDir: t.TempDir()}, testLog()); err == nil {
		t.Fatal("非法指纹应启动失败")
	}
	if _, err := New(Options{NodeID: "n1", Token: "tok", Hub: "10.144.0.1:8710", Fingerprint: "AA:BB", WorkDir: t.TempDir()}, testLog()); err == nil {
		t.Fatal("长度不对的指纹应启动失败")
	}

	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	a, err := New(Options{NodeID: "n1", Token: "tok", Hub: "10.144.0.1:8710", Insecure: true, WorkDir: t.TempDir()}, log)
	if err != nil {
		t.Fatalf("显式 --insecure 应允许启动: %v", err)
	}
	if !a.opt.Insecure {
		t.Fatal("insecure 标志丢了")
	}
	if !strings.Contains(strings.ToLower(buf.String()), "insecure") {
		t.Fatalf("调试模式必须输出醒目警告，日志: %s", buf.String())
	}
}

// hubs.txt 是运行期的地址表：改它不用重装 agent，下一次拨号就生效。
func TestHubsFileOverridesHubFlag(t *testing.T) {
	dir := t.TempDir()
	a, err := New(Options{NodeID: "n1", Token: "tok", Hub: "10.144.0.1:8710", Fingerprint: testFP1, WorkDir: dir}, testLog())
	if err != nil {
		t.Fatal(err)
	}
	body := "# 主 hub 挂了以后先试这条\n10.144.0.2:8710\n\n  10.144.0.18:8710  \n"
	if err := os.WriteFile(filepath.Join(dir, hubsFile), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	want := []string{"10.144.0.2:8710", "10.144.0.18:8710"}
	if got := a.hubList(); !reflect.DeepEqual(got, want) {
		t.Fatalf("hubs.txt 没生效，得到 %v", got)
	}
}

// 文件被清空 / 只剩注释时要退回命令行那份，不能让 agent 断了地址。
func TestHubsFileEmptyFallsBackToFlags(t *testing.T) {
	dir := t.TempDir()
	a, err := New(Options{NodeID: "n1", Token: "tok", Hub: "10.144.0.1:8710", Fingerprint: testFP1, WorkDir: dir}, testLog())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, hubsFile), []byte("# 全注释掉\n\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := a.hubList(); !reflect.DeepEqual(got, []string{"10.144.0.1:8710"}) {
		t.Fatalf("空文件没退回命令行地址，得到 %v", got)
	}
}

// 各 hub 用各自的证书时，指纹按地址顺序对齐；只给一个则全体共用。
func TestFingerprintAlignsWithHubs(t *testing.T) {
	fp1, _ := canonicalFP(testFP1)
	fp2, _ := canonicalFP(testFP2)
	fp3, _ := canonicalFP(testFP3)
	a, err := New(Options{
		NodeID:      "n1",
		Token:       "tok",
		Hub:         "10.144.0.1:8710,10.144.0.2:8710",
		Fingerprint: testFP1 + "," + testFP2,
		WorkDir:     t.TempDir(),
	}, testLog())
	if err != nil {
		t.Fatal(err)
	}
	if got := a.fpFor("10.144.0.1:8710"); got != fp1 {
		t.Fatalf("第一个 hub 的指纹应是 %q，得到 %q", fp1, got)
	}
	if got := a.fpFor("10.144.0.2:8710"); got != fp2 {
		t.Fatalf("第二个 hub 的指纹应是 %q，得到 %q", fp2, got)
	}

	// 三台 hub 共用同一张证书时只写一个指纹，这是现在的实际部署方式。
	b, err := New(Options{
		NodeID:      "n1",
		Token:       "tok",
		Hub:         "10.144.0.1:8710,10.144.0.2:8710",
		Fingerprint: testFP3,
		WorkDir:     t.TempDir(),
	}, testLog())
	if err != nil {
		t.Fatal(err)
	}
	if got := b.fpFor("10.144.0.2:8710"); got != fp3 {
		t.Fatalf("单指纹应全体共用 %q，得到 %q", fp3, got)
	}
}

func TestCanonicalFingerprintFormat(t *testing.T) {
	got, ok := canonicalFP("  sha256:" + strings.ToLower(testFP1) + " ")
	if !ok {
		t.Fatal("合法指纹应通过")
	}
	if strings.Count(got, ":") != 31 || !strings.HasPrefix(got, "AA:") {
		t.Fatalf("归一格式不对: %s", got)
	}
	for _, bad := range []string{"", "AA", "zz" + testFP1[2:], testFP1 + "00"} {
		if _, ok := canonicalFP(bad); ok {
			t.Fatalf("非法指纹 %q 不应通过", bad)
		}
	}
}
