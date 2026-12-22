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
