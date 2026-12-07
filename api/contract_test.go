package api

import (
	"os"
	"slices"
	"testing"

	"github.com/xmahdi1/netstate/internal/state"
	"go.yaml.in/yaml/v4"
)

type reference struct {
	Ref string `yaml:"$ref"`
}

type operation struct {
	ID          string   `yaml:"operationId"`
	Permissions []string `yaml:"x-netstate-permissions"`
	Security    *[]map[string][]string
	Parameters  []reference
	Responses   map[string]reference
}

type pathItem struct {
	Get  *operation
	Post *operation
	Put  *operation
}

type schema struct {
	Enum                 []string
	Required             []string
	AdditionalProperties *bool `yaml:"additionalProperties"`
}

type contract struct {
	OpenAPI    string `yaml:"openapi"`
	Servers    []struct{ URL string }
	Security   []map[string][]string
	Paths      map[string]pathItem
	Components struct {
		Schemas   map[string]schema
		Responses map[string]struct {
			Headers map[string]reference
		}
	}
}

func readContract(t *testing.T) contract {
	t.Helper()
	data, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var document contract
	if err := yaml.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	return document
}

func TestRESTAccessAndDurableSubmission(t *testing.T) {
	document := readContract(t)
	if document.OpenAPI != "3.1.1" || len(document.Servers) != 1 || document.Servers[0].URL != "/api/v1" {
		t.Fatal("expected the versioned REST contract")
	}
	if len(document.Security) != 1 || len(document.Security[0]) != 1 {
		t.Fatal("every route must inherit bearer authentication")
	}
	if _, ok := document.Security[0]["bearerAuth"]; !ok {
		t.Fatal("missing bearer authentication")
	}
	for path, item := range document.Paths {
		for _, endpoint := range []*operation{item.Get, item.Post, item.Put} {
			if endpoint == nil {
				continue
			}
			if endpoint.Security != nil || len(endpoint.Permissions) == 0 {
				t.Errorf("%s %s must require authentication and authorization", path, endpoint.ID)
			}
			if response, queued := endpoint.Responses["202"]; queued {
				if response.Ref != "#/components/responses/JobAccepted" ||
					!slices.Contains(endpoint.Parameters, reference{Ref: "#/components/parameters/IdempotencyKey"}) {
					t.Errorf("%s must return the durable job and require an idempotency key", endpoint.ID)
				}
			}
		}
	}
	if document.Components.Responses["JobAccepted"].Headers["Location"].Ref != "#/components/headers/Location" {
		t.Fatal("accepted jobs must return their status location")
	}
	mutations := []struct{ path, permission string }{
		{"/adoptions", "workspace:adopt"},
		{"/plans/{planId}/approvals", "plan:approve"},
		{"/plans/{planId}/applies", "plan:apply"},
		{"/runs/{runId}/recovery-plans", "run:recover"},
		{"/runs/{runId}/reconciliations", "run:recover"},
	}
	for _, mutation := range mutations {
		endpoint := document.Paths["/workspaces/{workspaceId}"+mutation.path].Post
		if endpoint == nil || !slices.Equal(endpoint.Permissions, []string{mutation.permission}) {
			t.Errorf("%s must require %s", mutation.path, mutation.permission)
		}
	}
	apply := document.Components.Schemas["ApplyRequest"]
	if !slices.Equal(apply.Required, []string{"planId", "approvalId"}) ||
		apply.AdditionalProperties == nil || *apply.AdditionalProperties {
		t.Fatal("apply must accept only the exact plan and approval")
	}
}

func TestOperationStatusesMatchExecutionJournal(t *testing.T) {
	document := readContract(t)
	want := []string{
		string(state.OperationPending),
		string(state.OperationStarted),
		string(state.OperationApplied),
		string(state.OperationNotApplied),
		string(state.OperationUnknown),
		string(state.OperationPartial),
		string(state.OperationSkipped),
	}
	if got := document.Components.Schemas["OperationStatus"].Enum; !slices.Equal(got, want) {
		t.Fatalf("REST operation statuses = %v, want journal statuses %v", got, want)
	}
}
