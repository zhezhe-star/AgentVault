package main

import "testing"

// TestDeployFlagsDefaults: production (`make deploy`) takes the fast path —
// deploy returns once the old instance is signalled — so --wait-drain must
// be an opt-in, and the rollback binary stays opt-in via --prev-bin.
func TestDeployFlagsDefaults(t *testing.T) {
	cmd := deployCmd()
	wd := cmd.Flags().Lookup("wait-drain")
	if wd == nil || wd.DefValue != "false" || wd.Value.Type() != "bool" {
		t.Fatalf("--wait-drain must default to false (bool), got %+v", wd)
	}
	if pb := cmd.Flags().Lookup("prev-bin"); pb == nil || pb.DefValue != "" {
		t.Fatalf("--prev-bin must default to empty (rollback disabled unless given), got %+v", pb)
	}
}
