package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"agentfleet/proto"
)

// V0.7: one token can enroll a whole rollout; it is spent by its last use.
func TestMultiUseEnrollToken(t *testing.T) {
	ctx := context.Background()
	st, err := OpenSQLite(ctx, filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, _, err := st.CreateEnrollToken(ctx, proto.CreateEnrollTokenRequest{MaxUses: proto.MaxEnrollUses + 1}); err == nil {
		t.Fatal("max_uses above the cap must be refused")
	}
	tok, _, err := st.CreateEnrollToken(ctx, proto.CreateEnrollTokenRequest{MaxUses: 3, Labels: map[string]string{"role": "build"}})
	if err != nil {
		t.Fatal(err)
	}
	enroll := func(i int) error {
		_, err := st.Enroll(ctx, proto.EnrollRequest{Token: tok, PublicKey: "key-" + string(rune('a'+i)), Hostname: "host", OS: "linux", Arch: "amd64"})
		return err
	}
	for i := 0; i < 3; i++ {
		if err := enroll(i); err != nil {
			t.Fatalf("use %d: %v", i+1, err)
		}
	}
	var ae *proto.APIError
	if err := enroll(3); !errors.As(err, &ae) || ae.Code != proto.ErrUnauthorized {
		t.Fatalf("fourth use must be refused, got %v", err)
	}
	nodes, _ := st.ListNodes(ctx)
	if len(nodes) != 3 || nodes[0].Labels["role"] != "build" {
		t.Fatalf("nodes: %+v", nodes)
	}
	// Single-use stays the default.
	one, _, _ := st.CreateEnrollToken(ctx, proto.CreateEnrollTokenRequest{})
	if _, err := st.Enroll(ctx, proto.EnrollRequest{Token: one, PublicKey: "key-x", Hostname: "h", OS: "linux", Arch: "amd64"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Enroll(ctx, proto.EnrollRequest{Token: one, PublicKey: "key-y", Hostname: "h", OS: "linux", Arch: "amd64"}); err == nil {
		t.Fatal("a default token must be single use")
	}
}
