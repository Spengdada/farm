package main

import (
	"strings"
	"testing"
)

func TestServerInstructionsPreferUserAlias(t *testing.T) {
	for _, want := range []string{"显示名", "备注名", "alias", "node id"} {
		if !strings.Contains(serverInstructions, want) {
			t.Fatalf("server instructions 缺少 %q: %s", want, serverInstructions)
		}
	}
	for _, tl := range tools() {
		for k, v := range tl.InputSchema["properties"].(map[string]any) {
			if k == "node" {
				desc, _ := v.(map[string]any)["description"].(string)
				if !strings.Contains(desc, "显示名") {
					t.Fatalf("%s 的 node 参数应提醒优先用显示名: %q", tl.Name, desc)
				}
			}
		}
	}
}

func TestMatchNodeAcceptsAliasAndID(t *testing.T) {
	nodes := []nodeInfo{
		{ID: "node-a", Alias: "演示服务器"},
		{ID: "node-b", Alias: "构建服务器"},
		{ID: "node-c", Alias: "视频工位"},
	}
	byID, err := matchNode(nodes, "node-b")
	if err != nil || byID.ID != "node-b" {
		t.Fatalf("按 id 匹配失败: %+v %v", byID, err)
	}
	byAlias, err := matchNode(nodes, "构建服务器")
	if err != nil || byAlias.ID != "node-b" {
		t.Fatalf("按备注名匹配失败: %+v %v", byAlias, err)
	}
	if got := displayName(byAlias); got != "构建服务器" {
		t.Fatalf("显示名不对: %q", got)
	}
	if _, err := matchNode(nodes, "不存在"); err == nil {
		t.Fatal("不存在的设备应报错")
	}
}

func TestMatchNodeDuplicateAliasNeedsID(t *testing.T) {
	nodes := []nodeInfo{
		{ID: "node-c", Alias: "同名"},
		{ID: "node-d", Alias: "同名"},
	}
	if _, err := matchNode(nodes, "同名"); err == nil {
		t.Fatal("重复备注名应要求改用 node id")
	}
}

func TestToolsAreWellFormed(t *testing.T) {
	seen := make(map[string]bool)
	list := tools()
	if len(list) < 15 {
		t.Fatalf("工具数量少于 15: %d", len(list))
	}
	for _, tl := range list {
		if tl.Name == "" || tl.Description == "" {
			t.Fatalf("工具有空名字或空描述: %+v", tl)
		}
		if seen[tl.Name] {
			t.Fatalf("工具名重复: %s", tl.Name)
		}
		seen[tl.Name] = true
		if tl.InputSchema["type"] != "object" {
			t.Fatalf("%s 的 schema 不是 object: %v", tl.Name, tl.InputSchema)
		}
	}
	for _, want := range []string{"farm_health", "farm_metrics", "farm_audit", "farm_job_ls", "farm_job_resolve", "farm_gc"} {
		if !seen[want] {
			t.Fatalf("缺少工具 %s", want)
		}
	}
}

func TestFarmPathHonorsEnv(t *testing.T) {
	t.Setenv("FARM_BIN", `C:\tmp\farm.exe`)
	if got := farmPath(); got != `C:\tmp\farm.exe` {
		t.Fatalf("FARM_BIN 没生效: %q", got)
	}
}
