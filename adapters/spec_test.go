package adapters

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"agentfleet/proto"
)

type stubAdapter struct{ caps Capabilities }

func (stubAdapter) Kind() proto.AgentKind        { return "stub" }
func (s stubAdapter) Capabilities() Capabilities { return s.caps }
func (stubAdapter) Detect(context.Context) (*proto.AgentInstall, error) {
	return &proto.AgentInstall{Kind: "stub", Version: "1"}, nil
}
func (stubAdapter) RunTurn(context.Context, TurnSpec, EventSink, <-chan Control) (TurnResult, error) {
	return TurnResult{}, nil
}
func (stubAdapter) Discover(context.Context) ([]proto.ObservedSession, error) { return nil, nil }

func init() {
	RegisterDriver("stub_test", func(AgentSpec) (Adapter, error) {
		return stubAdapter{caps: Capabilities{Resume: true, Interrupt: true, Approvals: ApprovalsNative}}, nil
	})
}

func TestSpecValidate(t *testing.T) {
	for _, s := range []AgentSpec{
		{Kind: "Bad-Kind", Driver: "acp"},
		{Kind: "ok_kind"},
		{Kind: "ok_kind", Driver: "acp", MaxAutonomy: "sometimes"},
	} {
		if s.Validate() == nil {
			t.Errorf("%+v: want an error", s)
		}
	}
	if err := (AgentSpec{Kind: "gemini_cli", Driver: "acp", MaxAutonomy: proto.AutonomyFullAuto}).Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestRegisterSpecs(t *testing.T) {
	spec := AgentSpec{Kind: "spec_test_auto", Name: "Auto", Driver: "stub_test", MaxAutonomy: proto.AutonomyFullAuto}
	if errs := RegisterSpecs([]AgentSpec{spec, {Kind: "spec_test_x", Driver: "no_such_driver"}}); len(errs) != 1 ||
		!strings.Contains(errs[0].Error(), "unknown driver") {
		t.Fatalf("errs = %v", errs)
	}
	// Same spec again (a second daemon in the process) is fine; a different one clashes.
	if errs := RegisterSpecs([]AgentSpec{spec}); len(errs) != 0 {
		t.Fatalf("re-register: %v", errs)
	}
	other := spec
	other.Name = "Other"
	if errs := RegisterSpecs([]AgentSpec{other}); len(errs) != 1 {
		t.Fatalf("clash: %v", errs)
	}
	a, ok := Get("spec_test_auto")
	if !ok || a.Kind() != "spec_test_auto" {
		t.Fatalf("not registered: %v", a)
	}
	if got, ok := SpecOf("spec_test_auto"); !ok || got.Name != "Auto" {
		t.Fatalf("SpecOf = %+v %v", got, ok)
	}

	inst, err := a.Detect(context.Background())
	if err != nil || inst.Kind != "spec_test_auto" {
		t.Fatalf("detect: %+v %v", inst, err)
	}
	Describe(a, inst)
	want := proto.AgentInstall{Kind: "spec_test_auto", Version: "1", Name: "Auto", Driver: "stub_test",
		Caps: []string{proto.AgentCapResume, proto.AgentCapInterrupt}, MaxAutonomy: proto.AutonomyFullAuto}
	if !reflect.DeepEqual(*inst, want) {
		t.Fatalf("describe:\n got %+v\nwant %+v", *inst, want)
	}
}

func TestDescribeNative(t *testing.T) {
	inst := &proto.AgentInstall{Kind: "stub"}
	Describe(stubAdapter{caps: Capabilities{Usage: true, Approvals: ApprovalsNone}}, inst)
	if inst.Driver != proto.DriverNative || inst.MaxAutonomy != "" || !reflect.DeepEqual(inst.Caps, []string{proto.AgentCapUsage}) {
		t.Fatalf("%+v", inst)
	}
	inst = &proto.AgentInstall{Kind: "stub"}
	Describe(stubAdapter{}, inst)
	if inst.Caps == nil || len(inst.Caps) != 0 {
		t.Fatalf("no capabilities must report [], got %#v", inst.Caps)
	}
}
