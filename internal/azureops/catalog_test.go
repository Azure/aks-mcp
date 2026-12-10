package azureops

import "testing"

func TestCatalogContainsOnlyBoundedTools(t *testing.T) {
	if len(ToolNames) != 16 {
		t.Fatalf("got %d tools, want 16", len(ToolNames))
	}
	for _, name := range ToolNames {
		if !IsKnownTool(name) {
			t.Errorf("catalog rejected itself: %s", name)
		}
	}
	for _, name := range []string{"call_az", "call_kubectl", "az_fleet", "az_aks_operations"} {
		if IsKnownTool(name) {
			t.Errorf("legacy tool remains known: %s", name)
		}
	}
}
func TestInputValidationRejectsPathInjection(t *testing.T) {
	if err := (NodePoolInput{Cluster: "prod", NodePool: "pool/../../secret"}).Validate(); err == nil {
		t.Fatal("path injection accepted")
	}
	if err := (FleetMemberInput{Fleet: "prod", Member: "member?x"}).Validate(); err == nil {
		t.Fatal("query injection accepted")
	}
	if err := ValidateChildName("name", "foo/bar"); err == nil {
		t.Fatal("path segment accepted")
	}
}
func TestNetworkInput(t *testing.T) {
	if err := (NetworkInput{Cluster: "prod", ResourceType: NetworkResourceType("raw")}).Validate(); err == nil {
		t.Fatal("unknown network type accepted")
	}
	if err := (NetworkInput{Cluster: "prod", ResourceType: NetworkVNet}).Validate(); err != nil {
		t.Fatal(err)
	}
}
