package cli

// `--json` 必须能被任何代码页读对。这一条是踩出来的：中文 Windows 上
// powershell.exe（5.1）按 GBK 解码子进程 stdout，UTF-8 的别名被拆成乱码并吞掉
// 后面的引号，ConvertFrom-Json 报 `':' or '}' expected`。同一个别名在 pwsh 7 下没事。

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestAsciiJSON_EscapesNonASCII(t *testing.T) {
	got := string(asciiJSON([]byte(`{"alias":"示例节点A","ascii":"ok"}`)))
	want := `{"alias":"\u793a\u4f8b\u8282\u70b9A","ascii":"ok"}`
	if got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
	for _, r := range got {
		if r > 0x7e {
			t.Fatalf("输出里还有非 ASCII 字符: %q", r)
		}
	}
}

// 别名里的每个中文字都要能被任何解码器原样还原。
func TestAsciiJSON_RoundTripsAliases(t *testing.T) {
	names := []string{"工位甲", "工位乙", "机房丙", "测试机丁", "备用机戊"}
	for _, n := range names {
		b, err := json.Marshal(map[string]string{"alias": n})
		if err != nil {
			t.Fatal(err)
		}
		var back map[string]string
		if err := json.Unmarshal(asciiJSON(b), &back); err != nil {
			t.Fatalf("%s 还原失败: %v", n, err)
		}
		if back["alias"] != n {
			t.Fatalf("往返丢字: %q -> %q", n, back["alias"])
		}
		if strings.ContainsRune(string(asciiJSON(b)), '工') &&
			!strings.Contains(string(asciiJSON(b)), `\u5de5`) {
			t.Fatal("中文应当被转义")
		}
	}
}

// BMP 外的字符要拆成代理对，否则 Unmarshal 会得到 U+FFFD。
func TestAsciiJSON_SurrogatePair(t *testing.T) {
	b, _ := json.Marshal(map[string]string{"s": "🦀"})
	out := asciiJSON(b)
	if !strings.Contains(string(out), `\ud83e\udd80`) {
		t.Fatalf("期望代理对，实得 %s", out)
	}
	var back map[string]string
	if err := json.Unmarshal(out, &back); err != nil {
		t.Fatal(err)
	}
	if back["s"] != "🦀" {
		t.Fatalf("往返丢字: %q", back["s"])
	}
}
