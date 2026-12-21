package secure

import "testing"

func TestEqual(t *testing.T) {
	if !Equal("abc", "abc") {
		t.Fatal("相同字符串应相等")
	}
	if Equal("abc", "abd") {
		t.Fatal("不同字符串不该相等")
	}
	if Equal("abc", "abc ") {
		t.Fatal("长度不同不该相等")
	}
	if !Equal("", "") {
		t.Fatal("空串应相等")
	}
}
