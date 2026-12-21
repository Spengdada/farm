package pathx

import "testing"

func TestNormalize(t *testing.T) {
	cases := []struct{ in, want string }{
		{`D:\work\a`, "d:/work/a"},
		{`  d:/work/./b/../c  `, "d:/work/c"},
		{`/var/lib/farm/work/`, "/var/lib/farm/work"},
		{"", ""},
		{`C:\`, "c:"},
	}
	for _, c := range cases {
		if got := Normalize(c.in); got != c.want {
			t.Errorf("Normalize(%q)=%q want %q", c.in, got, c.want)
		}
	}
}

func TestWithin(t *testing.T) {
	cases := []struct {
		root, p string
		want    bool
	}{
		{`D:\farm-work`, `D:\farm-work\a.txt`, true},
		{`D:\farm-work`, `d:/farm-work/a/b`, true},
		{`D:\farm-work`, `D:\farm-work`, true},
		{`D:\farm-work`, `D:\farm-work2\a`, false},
		{`D:\farm-work`, `D:\other\a`, false},
		{`/var/lib/farm/work`, `/var/lib/farm/work/x`, true},
		{`/var/lib/farm/work`, `/var/lib/farm/workshop/x`, false},
		{`/`, `/etc/passwd`, true},
		{`D:\farm-work`, ``, false},
		{``, `D:\x`, false},
		// 归一后才做比较：跨分隔符不能逃逸
		{`D:\farm-work`, `D:/farm-work/../secret`, false},
	}
	for _, c := range cases {
		if got := Within(c.root, c.p); got != c.want {
			t.Errorf("Within(%q,%q)=%v want %v", c.root, c.p, got, c.want)
		}
	}
}
