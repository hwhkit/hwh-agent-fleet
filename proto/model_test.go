package proto

import (
	"encoding/json"
	"testing"
)

func TestValidAgentKind(t *testing.T) {
	for _, k := range []AgentKind{"claude_code", "codex", "pi", "gemini_cli", "qwen_code2"} {
		if !ValidAgentKind(k) {
			t.Errorf("%q should be valid", k)
		}
	}
	for _, k := range []AgentKind{"", "Claude", "2fast", "gemini-cli", "a b", "x/../y", "abcdefghijklmnopqrstuvwxyz0123456"} {
		if ValidAgentKind(k) {
			t.Errorf("%q should be invalid", k)
		}
	}
}

func TestAgentInstallLacks(t *testing.T) {
	var old AgentInstall // older daemon: nothing reported, nothing gated
	if err := json.Unmarshal([]byte(`{"kind":"codex","version":"1","path":"x"}`), &old); err != nil {
		t.Fatal(err)
	}
	if old.Lacks(AgentCapResume) {
		t.Fatal("unreported capabilities must not gate")
	}
	none := AgentInstall{Kind: "aider", Caps: []string{}}
	b, _ := json.Marshal(none)
	var back AgentInstall
	if err := json.Unmarshal(b, &back); err != nil || !back.Lacks(AgentCapResume) {
		t.Fatalf("empty caps must survive JSON and gate: %s %+v", b, back)
	}
	full := AgentInstall{Caps: []string{AgentCapResume}}
	if full.Lacks(AgentCapResume) || !full.Lacks(AgentCapInterrupt) {
		t.Fatal("Lacks")
	}
}

func TestMergeProfiles(t *testing.T) {
	if MergeProfiles(nil) != nil {
		t.Fatal("no layers, no profile")
	}
	ep := MergeProfiles([]ProfileLayer{
		{Source: "默认 v1", Body: ProfileBody{Model: "m1", Instructions: "base", Env: map[string]string{"A": "1", "B": "1"},
			MCPServers: map[string]MCPServer{"x": {Command: "x1"}}, Plugins: []string{"/p"}}},
		{Source: "构建机 v2", Body: ProfileBody{Model: "m2", Env: map[string]string{"B": "2"}, MCPServers: map[string]MCPServer{"y": {Command: "y"}},
			Plugins: []string{"/p", "/q"}, IsolateUserConfig: true}},
		{Source: "项目说明", Body: ProfileBody{Instructions: "project"}},
	})
	b := ep.Body
	if b.Model != "m2" || b.Instructions != "base\n\nproject" || b.Env["A"] != "1" || b.Env["B"] != "2" ||
		len(b.MCPServers) != 2 || len(b.Plugins) != 2 || !b.IsolateUserConfig || ep.Label() != "默认 v1 + 构建机 v2 + 项目说明" || len(ep.SHA256) != 64 {
		t.Fatalf("%+v", ep)
	}
	again := MergeProfiles([]ProfileLayer{{Source: "x", Body: b}})
	if again.SHA256 != ep.SHA256 {
		t.Fatal("the content hash must not depend on the sources or map order")
	}
	if (ProfileBody{Env: map[string]string{"BAD-NAME": "x"}}).Validate() == nil ||
		(ProfileBody{MCPServers: map[string]MCPServer{"m": {}}}).Validate() == nil {
		t.Fatal("validation")
	}
}
