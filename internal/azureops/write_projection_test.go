package azureops

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestProjectManagedClusterRemovesServerFields(t *testing.T) {
	raw := []byte(`{"id":"/subscriptions/s/resourceGroups/r/providers/Microsoft.ContainerService/managedClusters/c","name":"c","type":"Microsoft.ContainerService/managedClusters","location":"eastus","etag":"etag","tags":{"env":"prod"},"identity":{"type":"SystemAssigned","principalId":"secret","tenantId":"tenant"},"properties":{"kubernetesVersion":"1.30","currentKubernetesVersion":"1.29.4","provisioningState":"Succeeded","networkProfile":{"networkPlugin":"azure","unknownResponseField":"drop"},"agentPoolProfiles":[{"name":"node","count":3,"currentOrchestratorVersion":"1.29","vmSize":"Standard_D4s_v5"}],"unknownResponseField":true}}`)
	out, err := projectAKSWrite(raw, false)
	if err != nil {
		t.Fatal(err)
	}
	if out["location"] != "eastus" || out["tags"].(map[string]any)["env"] != "prod" {
		t.Fatalf("metadata lost: %#v", out)
	}
	if _, ok := out["id"]; ok {
		t.Fatal("id leaked")
	}
	if _, ok := out["etag"]; ok {
		t.Fatal("etag leaked")
	}
	p := out["properties"].(map[string]any)
	if _, ok := p["currentKubernetesVersion"]; ok {
		t.Fatal("read-only version leaked")
	}
	if _, ok := p["unknownResponseField"]; ok {
		t.Fatal("unknown field leaked")
	}
	if p["networkProfile"].(map[string]any)["networkPlugin"] != "azure" {
		t.Fatal("writable network field lost")
	}
	identity := out["identity"].(map[string]any)
	if identity["type"] != "SystemAssigned" {
		t.Fatal("identity type was lost")
	}
	if _, ok := identity["principalId"]; ok {
		t.Fatal("read-only identity leaked")
	}
	network := p["networkProfile"].(map[string]any)
	if _, ok := network["unknownResponseField"]; ok {
		t.Fatal("unknown nested field leaked")
	}
	pools := p["agentPoolProfiles"].([]any)
	pool := pools[0].(map[string]any)
	if pool["name"] != "node" || pool["vmSize"] != "Standard_D4s_v5" {
		t.Fatal("writable nested pool fields lost")
	}
	if _, ok := pool["currentOrchestratorVersion"]; ok {
		t.Fatal("read-only nested state leaked")
	}
	b, _ := json.Marshal(out)
	if string(b) == "" {
		t.Fatal("empty projection")
	}
}

func TestProjectAgentPoolKeepsWritableFields(t *testing.T) {
	raw := []byte(`{"id":"bad","name":"pool","type":"bad","properties":{"count":3,"vmSize":"Standard_D4s_v5","orchestratorVersion":"1.30","currentOrchestratorVersion":"1.29","nodeImageVersion":"x","tags":{"team":"a"},"unknown":true}}`)
	out, err := projectAKSWrite(raw, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := out["name"]; ok {
		t.Fatal("read-only resource name retained")
	}
	p := out["properties"].(map[string]any)
	if p["count"] != float64(3) && p["count"] != 3 {
		t.Fatal("count lost")
	}
	if _, ok := p["currentOrchestratorVersion"]; ok {
		t.Fatal("current version leaked")
	}
	if _, ok := p["nodeImageVersion"]; ok {
		t.Fatal("image version leaked")
	}
	if _, ok := p["unknown"]; ok {
		t.Fatal("unknown leaked")
	}
	if p["tags"].(map[string]any)["team"] != "a" {
		t.Fatal("tags lost")
	}
}

func TestProjectRejectsMalformedOrMissingIdentity(t *testing.T) {
	for _, raw := range []string{`[]`, `{"properties":{}}`, `{"location":""}`, `{"name":"pool"}`} {
		if _, err := projectAKSWrite([]byte(raw), false); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	if _, err := projectAKSWrite([]byte(`{"properties":42}`), true); err == nil {
		t.Fatal("accepted malformed properties")
	}
	if _, err := projectAKSWrite([]byte(`{"properties":{"count":"three"}}`), true); err == nil {
		t.Fatal("accepted wrong scalar type")
	}
}

func TestCreationProjectionRejectsUnknownWithoutEchoingField(t *testing.T) {
	_, err := projectAKSWriteMode([]byte(`{"location":"eastus","properties":{"unknown_attacker_field":"secret"}}`), false, true)
	if err == nil || strings.Contains(err.Error(), "unknown_attacker_field") || strings.Contains(err.Error(), "secret") {
		t.Fatalf("unexpected strict projection error: %v", err)
	}
}

func TestFleetUpdateRunProfileRequiresExactlyOneStrategy(t *testing.T) {
	for _, raw := range []string{
		`{"properties":{"managedClusterUpdate":{"upgrade":{"type":"Full"}}}}`,
		`{"properties":{"managedClusterUpdate":{"upgrade":{"type":"Full"}},"updateStrategyId":"id","strategy":{"stages":[{"name":"a"}]}}}`,
	} {
		if _, err := fleetCreateBody([]byte(raw), "fleet/update_run"); err == nil {
			t.Fatalf("accepted invalid strategy selection: %s", raw)
		}
	}
	for _, raw := range []string{
		`{"properties":{"managedClusterUpdate":{"upgrade":{"type":"Full"}},"updateStrategyId":"id"}}`,
		`{"properties":{"managedClusterUpdate":{"upgrade":{"type":"Full"}},"strategy":{"stages":[{"name":"a"}]}}}`,
	} {
		if _, err := fleetCreateBody([]byte(raw), "fleet/update_run"); err != nil {
			t.Fatalf("rejected valid strategy selection: %v", err)
		}
	}
}
