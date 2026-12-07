package api

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

const (
	redWorkspace  = "6610337f-9f8c-46ea-beb0-f3da95a78632"
	blueWorkspace = "ac21fc8c-ae34-4d6c-a714-1ba54d4e5e89"
)

func testToken(label string) (token, digest string) {
	bytes := sha256.Sum256([]byte("test token " + label))
	checksum := sha256.Sum256(bytes[:])
	return base64.RawURLEncoding.EncodeToString(bytes[:]), hex.EncodeToString(checksum[:])
}

func TestIdentityConfigurationRejectsUnsafeGrants(t *testing.T) {
	_, digest := testToken("primary")
	_, other := testToken("other")
	for _, test := range []struct {
		name       string
		identities []IdentityConfig
	}{
		{name: "missing identities"},
		{"missing token", []IdentityConfig{{ID: "alice"}}},
		{"plaintext token", []IdentityConfig{{ID: "alice", TokenDigests: []string{"secret-value"}}}},
		{"duplicate token", []IdentityConfig{
			{ID: "alice", TokenDigests: []string{digest}},
			{ID: "bob", TokenDigests: []string{digest}},
		}},
		{"duplicate identity", []IdentityConfig{
			{ID: "alice", TokenDigests: []string{digest}},
			{ID: "alice", TokenDigests: []string{other}},
		}},
		{"invalid actor", []IdentityConfig{{ID: "alice\nbob", TokenDigests: []string{digest}}}},
		{"workspace role as global grant", []IdentityConfig{{ID: "alice", TokenDigests: []string{digest}, Global: []Permission{PlanApply}}}},
		{"unknown global grant", []IdentityConfig{{ID: "alice", TokenDigests: []string{digest}, Global: []Permission{"*"}}}},
		{"workspace wildcard", []IdentityConfig{{ID: "alice", TokenDigests: []string{digest}, Workspaces: map[string][]Role{"*": {Admin}}}}},
		{"unknown role", []IdentityConfig{{ID: "alice", TokenDigests: []string{digest}, Workspaces: map[string][]Role{redWorkspace: {"owner"}}}}},
		{"empty workspace grant", []IdentityConfig{{ID: "alice", TokenDigests: []string{digest}, Workspaces: map[string][]Role{redWorkspace: {}}}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			auth, err := NewAuthorizer(test.identities)
			if auth != nil || !errors.Is(err, ErrInvalidIdentity) {
				t.Fatalf("unsafe configuration was accepted: %v", err)
			}
			if strings.Contains(err.Error(), "secret-value") {
				t.Fatal("configuration error disclosed a credential")
			}
		})
	}
}

func TestBearerAuthenticationUsesOnlyVerifiedHeader(t *testing.T) {
	token, digest := testToken("valid")
	unknown, _ := testToken("unknown")
	auth, err := NewAuthorizer([]IdentityConfig{{ID: "alice", TokenDigests: []string{digest}, Global: []Permission{ServerRead}}})
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	handler := auth.Require(ServerRead, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen++
		actor, ok := PrincipalFrom(r.Context())
		if !ok || actor.ID() != "alice" || r.Header.Get("Authorization") != "" ||
			!workspaceID.MatchString(CorrelationID(r.Context())) {
			t.Error("handler did not receive a verified identity and redacted request")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	for _, test := range []struct {
		name    string
		headers []string
		status  int
	}{
		{"missing", nil, http.StatusUnauthorized},
		{"basic scheme", []string{"Basic " + token}, http.StatusUnauthorized},
		{"unknown token", []string{"Bearer " + unknown}, http.StatusUnauthorized},
		{"padded token", []string{"Bearer " + token + "="}, http.StatusUnauthorized},
		{"combined tokens", []string{"Bearer " + token + ", Bearer " + token}, http.StatusUnauthorized},
		{"duplicate headers", []string{"Bearer " + token, "Bearer " + token}, http.StatusUnauthorized},
		{"bare token", []string{token}, http.StatusUnauthorized},
		{"valid header", []string{"bearer  " + token}, http.StatusNoContent},
	} {
		t.Run(test.name, func(t *testing.T) {
			target := "/api/v1/healthz"
			if test.headers == nil {
				target += "?access_token=" + token
			}
			request := httptest.NewRequest(http.MethodGet, target, nil)
			request.Header["Authorization"] = test.headers
			request.Header.Set("X-Actor", "unverified-operator")
			request.Header.Set("X-Correlation-ID", "unverified-correlation")
			record := httptest.NewRecorder()
			handler.ServeHTTP(record, request)
			if record.Code != test.status || record.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("response status = %d, want %d", record.Code, test.status)
			}
			if test.status == http.StatusUnauthorized {
				assertProblem(t, record, "unauthenticated")
				if record.Header().Get("WWW-Authenticate") != "Bearer" {
					t.Fatal("missing bearer challenge")
				}
			}
			body := record.Body.String()
			for _, secret := range []string{token, unknown, digest, "unverified-operator", "unverified-correlation"} {
				if strings.Contains(body, secret) {
					t.Fatal("response contains request or credential details")
				}
			}
		})
	}
	if seen != 1 {
		t.Fatalf("authenticated handler called %d times", seen)
	}
}

func TestWorkspacePermissionsAndVisibility(t *testing.T) {
	viewToken, viewDigest := testToken("viewer")
	approveToken, approveDigest := testToken("approver")
	operateToken, operateDigest := testToken("operator")
	adminToken, adminDigest := testToken("admin")
	ungrantedToken, ungrantedDigest := testToken("ungranted")
	auth, err := NewAuthorizer([]IdentityConfig{
		{ID: "viewer", TokenDigests: []string{viewDigest}, Workspaces: map[string][]Role{redWorkspace: {Viewer}}},
		{ID: "approver", TokenDigests: []string{approveDigest}, Workspaces: map[string][]Role{redWorkspace: {Approver}}},
		{ID: "operator", TokenDigests: []string{operateDigest}, Workspaces: map[string][]Role{redWorkspace: {Operator}, blueWorkspace: {Planner}}},
		{ID: "admin", TokenDigests: []string{adminDigest}, Workspaces: map[string][]Role{redWorkspace: {Admin}}},
		{ID: "ungranted", TokenDigests: []string{ungrantedDigest}},
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	handled := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, _ := PrincipalFrom(r.Context())
		w.Header().Set("Test-Actor", actor.ID())
		w.WriteHeader(http.StatusNoContent)
	})
	mux.Handle("GET /api/v1/workspaces/{workspaceId}", auth.Require(WorkspaceRead, handled))
	mux.Handle("POST /api/v1/workspaces/{workspaceId}/plans/{planId}/approvals", auth.Require(PlanApprove, handled))
	mux.Handle("POST /api/v1/workspaces/{workspaceId}/plans/{planId}/applies", auth.Require(PlanApply, handled))
	mux.Handle("POST /api/v1/workspaces/{workspaceId}/plans", auth.Require(PlanCreate, handled))
	mux.Handle("GET /api/v1/workspaces/{workspaceId}/audit-events", auth.Require(AuditRead, handled))
	mux.Handle("GET /api/v1/workspaces/{workspaceId}/unsupported", auth.Require(Permission("unrecognized:action"), handled))
	mux.Handle("POST /api/v1/workspaces", auth.Require(WorkspaceCreate, handled))
	mux.Handle("GET /api/v1/workspaces", auth.RequireWorkspaceList(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, _ := PrincipalFrom(r.Context())
		_ = json.NewEncoder(w).Encode(actor.WorkspaceIDs())
	})))
	base := "/api/v1/workspaces/"
	approval := base + redWorkspace + "/plans/plan-a/approvals"
	apply := base + redWorkspace + "/plans/plan-a/applies"
	for _, test := range []struct {
		name, method, path, token, actor, code string
		status                                 int
	}{
		{"viewer reads their workspace", "GET", base + redWorkspace, viewToken, "viewer", "", 204},
		{"other workspace is hidden", "GET", base + blueWorkspace, viewToken, "", "not_found", 404},
		{"unassigned workspace is hidden", "GET", base + redWorkspace, ungrantedToken, "", "not_found", 404},
		{"query cannot switch workspace", "GET", base + blueWorkspace + "?workspaceId=" + redWorkspace, viewToken, "", "not_found", 404},
		{"route requires approver", "POST", approval, viewToken, "", "forbidden", 403},
		{"approver approves", "POST", approval, approveToken, "approver", "", 204},
		{"approver cannot apply", "POST", apply, approveToken, "", "forbidden", 403},
		{"operator applies", "POST", apply, operateToken, "operator", "", 204},
		{"operator cannot approve", "POST", approval, operateToken, "", "forbidden", 403},
		{"operator can plan where granted planner", "POST", base + blueWorkspace + "/plans", operateToken, "operator", "", 204},
		{"planner grant is scoped", "POST", base + redWorkspace + "/plans", operateToken, "", "forbidden", 403},
		{"workspace admin can read audit", "GET", base + redWorkspace + "/audit-events", adminToken, "admin", "", 204},
		{"unknown permission is denied", "GET", base + redWorkspace + "/unsupported", adminToken, "", "forbidden", 403},
		{"workspace admin has no global creation grant", "POST", strings.TrimSuffix(base, "/"), adminToken, "", "forbidden", 403},
		{"workspace admin has no access to the other workspace", "GET", base + blueWorkspace, adminToken, "", "not_found", 404},
		{"workspace list needs a grant", "GET", strings.TrimSuffix(base, "/"), ungrantedToken, "", "forbidden", 403},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(test.method, test.path, nil)
			request.Header.Set("Authorization", "Bearer "+test.token)
			request.Header.Set("X-Actor", "admin")
			record := httptest.NewRecorder()
			mux.ServeHTTP(record, request)
			if record.Code != test.status || record.Header().Get("Test-Actor") != test.actor {
				t.Fatalf("status = %d, actor = %q", record.Code, record.Header().Get("Test-Actor"))
			}
			if test.code != "" {
				assertProblem(t, record, test.code)
			}
		})
	}

	for _, test := range []struct {
		token string
		want  []string
	}{{viewToken, []string{redWorkspace}}, {operateToken, []string{redWorkspace, blueWorkspace}}} {
		request := httptest.NewRequest(http.MethodGet, strings.TrimSuffix(base, "/"), nil)
		request.Header.Set("Authorization", "Bearer "+test.token)
		record := httptest.NewRecorder()
		mux.ServeHTTP(record, request)
		var ids []string
		if record.Code != http.StatusOK || json.Unmarshal(record.Body.Bytes(), &ids) != nil || !slices.Equal(ids, test.want) {
			t.Fatalf("workspace list exposed unexpected IDs: %v", ids)
		}
	}
}

func TestTokenRotationKeepsOnePrincipalAndCopiesGrants(t *testing.T) {
	oldToken, oldDigest := testToken("old")
	newToken, newDigest := testToken("new")
	config := IdentityConfig{ID: "alice", TokenDigests: []string{oldDigest, newDigest},
		Workspaces: map[string][]Role{redWorkspace: {Viewer}}}
	auth, err := NewAuthorizer([]IdentityConfig{config})
	if err != nil {
		t.Fatal(err)
	}
	config.Workspaces[redWorkspace][0] = Admin
	config.Workspaces[blueWorkspace] = []Role{Admin}
	config.TokenDigests[0] = newDigest
	for _, token := range []string{oldToken, newToken} {
		actor, ok := auth.authenticate(http.Header{"Authorization": {"Bearer " + token}})
		if !ok || actor.ID() != "alice" || !actor.Allows(WorkspaceRead, redWorkspace) ||
			actor.Allows(PlanApply, redWorkspace) || actor.Allows(WorkspaceRead, blueWorkspace) {
			t.Fatal("credential rotation or later configuration mutation changed the principal's grants")
		}
	}
	auth, err = NewAuthorizer([]IdentityConfig{{ID: "alice", TokenDigests: []string{newDigest}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := auth.authenticate(http.Header{"Authorization": {"Bearer " + oldToken}}); ok {
		t.Fatal("retired credential remained valid")
	}
}

func assertProblem(t *testing.T, record *httptest.ResponseRecorder, code string) {
	t.Helper()
	var response problem
	if record.Header().Get("Content-Type") != "application/problem+json" ||
		json.Unmarshal(record.Body.Bytes(), &response) != nil || response.Code != code || response.Status != record.Code ||
		response.Type != "urn:netstate:problem:"+code || !workspaceID.MatchString(response.CorrelationID) {
		t.Fatalf("invalid problem response for %s", code)
	}
}
