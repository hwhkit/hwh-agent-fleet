package adapters

import (
	"context"
	"fmt"
	"sort"

	"agentfleet/proto"
)

// AgentSpec defines an agent that a driver can run (V0.8 design §4.1).
// Specs come from the built-in catalog or from the node's local policy
// ("agents" in policy.json). The hub can only refer to them by kind: a
// command line is never accepted from the hub.
type AgentSpec struct {
	Kind    proto.AgentKind `json:"kind"`
	Name    string          `json:"name,omitempty"`    // display name
	Driver  string          `json:"driver"`            // acp | cli | a driver registered by a package
	Command string          `json:"command,omitempty"` // executable, looked up in PATH / extra_paths
	Args    []string        `json:"args,omitempty"`    // fixed arguments, e.g. an ACP mode switch
	Version []string        `json:"version,omitempty"` // arguments that print the version, e.g. ["--version"]
	Status  []string        `json:"status,omitempty"`  // optional: login status command arguments
	Login   []string        `json:"login,omitempty"`   // optional: login command arguments (login wizard)
	CLI     *CLITemplate    `json:"cli,omitempty"`     // cli driver only
	// GatedEnv / FullAutoEnv ("KEY=VALUE") are added to the agent's
	// environment by autonomy. For ACP agents that do not ask before
	// editing by default, GatedEnv is what makes them ask (e.g. OpenCode's
	// OPENCODE_CONFIG_CONTENT permission settings).
	GatedEnv    []string `json:"gated_env,omitempty"`
	FullAutoEnv []string `json:"full_auto_env,omitempty"`
	// MaxAutonomy is full_auto for agents that cannot pause for approvals;
	// the hub then refuses gated dispatches instead of silently downgrading.
	MaxAutonomy proto.Autonomy `json:"max_autonomy,omitempty"`
}

// CLITemplate describes a one-shot command line agent (design §4.4).
// Placeholders: {prompt}, {prompt_file}, {workdir}, {state_dir}, {model}.
type CLITemplate struct {
	First     []string `json:"first"`                // arguments for the first turn
	Resume    []string `json:"resume,omitempty"`     // arguments for follow-ups; empty = carry a transcript instead
	PromptVia string   `json:"prompt_via,omitempty"` // arg (default) | stdin | file ({prompt_file})
	Output    string   `json:"output,omitempty"`     // text
	// NonRepo is appended when the working directory is not in a git
	// repository (e.g. Aider's --no-git, so it does not create one).
	NonRepo []string `json:"non_repo,omitempty"`
	// LoginRequired is a regular expression; output matching it means the
	// agent has no credentials (and may be waiting for a browser login):
	// the run is stopped and reported as "not logged in".
	LoginRequired string `json:"login_required,omitempty"`
}

// Validate checks the parts every driver relies on.
func (s AgentSpec) Validate() error {
	if !proto.ValidAgentKind(s.Kind) {
		return fmt.Errorf("agent kind %q: use lowercase letters, digits and underscores", s.Kind)
	}
	if s.Driver == "" {
		return fmt.Errorf("agent %s: driver is required", s.Kind)
	}
	switch s.MaxAutonomy {
	case "", proto.AutonomyFullAuto, proto.AutonomyGated:
	default:
		return fmt.Errorf("agent %s: max_autonomy must be full_auto or gated", s.Kind)
	}
	return nil
}

// Driver builds an adapter from a spec.
type Driver func(AgentSpec) (Adapter, error)

var drivers = map[string]Driver{}

// RegisterDriver is called from driver packages' init.
func RegisterDriver(name string, d Driver) {
	regMu.Lock()
	defer regMu.Unlock()
	if _, dup := drivers[name]; dup {
		panic("adapters: duplicate driver " + name)
	}
	drivers[name] = d
}

// Drivers lists the registered driver names.
func Drivers() []string {
	regMu.RLock()
	defer regMu.RUnlock()
	out := make([]string, 0, len(drivers))
	for n := range drivers {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// FromSpec builds an adapter for spec without registering it. Runners use
// it to run an agent the daemon defined from its policy.
func FromSpec(spec AgentSpec) (Adapter, error) {
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	regMu.RLock()
	d, ok := drivers[spec.Driver]
	regMu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("agent %s: unknown driver %q", spec.Kind, spec.Driver)
	}
	a, err := d(spec)
	if err != nil {
		return nil, fmt.Errorf("agent %s: %w", spec.Kind, err)
	}
	return specAdapter{Adapter: a, spec: spec}, nil
}

var specs = map[proto.AgentKind]AgentSpec{}

// RegisterSpecs builds and registers adapters for specs. A kind that is
// already registered from an identical spec is skipped (daemons may be
// created more than once in a process); any other clash is an error, and
// the spec is ignored.
func RegisterSpecs(list []AgentSpec) []error {
	var errs []error
	for _, spec := range list {
		a, err := FromSpec(spec)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		regMu.Lock()
		if _, dup := registry[spec.Kind]; dup {
			prev, fromSpec := specs[spec.Kind]
			if !fromSpec || fmt.Sprint(prev) != fmt.Sprint(spec) {
				errs = append(errs, fmt.Errorf("agent %s is already defined", spec.Kind))
			}
		} else {
			registry[spec.Kind] = a
			specs[spec.Kind] = spec
		}
		regMu.Unlock()
	}
	return errs
}

var catalog []AgentSpec

// AddCatalog adds built-in agent definitions (driver packages call it from
// init). They are only registered by RegisterCatalog.
func AddCatalog(list ...AgentSpec) {
	regMu.Lock()
	defer regMu.Unlock()
	catalog = append(catalog, list...)
}

// Catalog lists the built-in agent definitions.
func Catalog() []AgentSpec {
	regMu.RLock()
	defer regMu.RUnlock()
	return append([]AgentSpec(nil), catalog...)
}

// RegisterCatalog registers the built-in definitions whose kind is not
// taken yet, so a node's own definition of the same kind wins. Call it
// after RegisterSpecs(policy agents).
func RegisterCatalog() {
	for _, spec := range Catalog() {
		if _, taken := Get(spec.Kind); !taken {
			_ = RegisterSpecs([]AgentSpec{spec})
		}
	}
}

// Closer is implemented by adapters that hold a process across turns; the
// runner calls Close when it exits.
type Closer interface{ Close() error }

// SpecOf returns the spec a registered kind was built from, if any.
func SpecOf(k proto.AgentKind) (AgentSpec, bool) {
	regMu.RLock()
	defer regMu.RUnlock()
	s, ok := specs[k]
	return s, ok
}

// specAdapter carries the spec's name, driver and autonomy ceiling.
type specAdapter struct {
	Adapter
	spec AgentSpec
}

func (a specAdapter) Kind() proto.AgentKind { return a.spec.Kind }

func (a specAdapter) Info() Info {
	return Info{Name: a.spec.Name, Driver: a.spec.Driver, Login: a.spec.Login}
}

// LoginArgs returns an adapter's login command arguments, if it has one.
func LoginArgs(a Adapter) []string {
	if d, ok := a.(Describer); ok {
		return d.Info().Login
	}
	return nil
}

func (a specAdapter) Capabilities() Capabilities {
	c := a.Adapter.Capabilities()
	if a.spec.MaxAutonomy == proto.AutonomyFullAuto {
		c.Approvals, c.FullAutoOnly = ApprovalsNone, true
	}
	return c
}

func (a specAdapter) Detect(ctx context.Context) (*proto.AgentInstall, error) {
	inst, err := a.Adapter.Detect(ctx)
	if inst != nil {
		inst.Kind = a.spec.Kind
	}
	return inst, err
}

// Transcript forwards to the wrapped adapter when it can read transcripts.
func (a specAdapter) Transcript(ctx context.Context, nativeID string, from int64, max int) ([]proto.ObservedMessage, int64, error) {
	if t, ok := a.Adapter.(Transcriber); ok {
		return t.Transcript(ctx, nativeID, from, max)
	}
	return nil, from, ErrUnsupported
}

// Close forwards to the wrapped adapter when it holds resources.
func (a specAdapter) Close() error {
	if c, ok := a.Adapter.(Closer); ok {
		return c.Close()
	}
	return nil
}

// Info is optional adapter metadata reported in node.inventory.
type Info struct {
	Name   string // display name; empty = the console's own label for the kind
	Driver string // empty = native
	// Login is the agent's own login command arguments (after the
	// executable), run in a PTY by the login wizard (V0.8 §5.3).
	Login []string
}

// Describer is implemented by adapters that report Info.
type Describer interface{ Info() Info }

// Caps lists the capabilities as proto.AgentCap* names.
func (c Capabilities) Caps() []string {
	out := []string{}
	add := func(ok bool, name string) {
		if ok {
			out = append(out, name)
		}
	}
	add(c.Resume, proto.AgentCapResume)
	add(c.Interrupt, proto.AgentCapInterrupt)
	add(c.Approvals != ApprovalsNone && c.Approvals != "", proto.AgentCapApprovals)
	add(c.PlanUpdates, proto.AgentCapPlan)
	add(c.Usage, proto.AgentCapUsage)
	add(c.Observe, proto.AgentCapObserve)
	return out
}

// Describe fills the V0.8 inventory fields of inst from the adapter: name,
// driver, capabilities and the autonomy ceiling.
func Describe(a Adapter, inst *proto.AgentInstall) {
	info := Info{}
	if d, ok := a.(Describer); ok {
		info = d.Info()
	}
	if info.Driver == "" {
		info.Driver = proto.DriverNative
	}
	if inst.Name == "" {
		inst.Name = info.Name
	}
	inst.Driver = info.Driver
	inst.CanLogin = len(info.Login) > 0
	c := a.Capabilities()
	inst.Caps = c.Caps()
	if c.FullAutoOnly {
		inst.MaxAutonomy = proto.AutonomyFullAuto
	}
}
