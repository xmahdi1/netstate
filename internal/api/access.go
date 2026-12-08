package api

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/xmahdi1/netstate/internal/compiler"
)

type requestKey struct{}

type requestIdentity struct {
	principal     Principal
	correlationID string
	workspace     string
	action        string
	logger        *slog.Logger
}

func PrincipalFrom(ctx context.Context) (Principal, bool) {
	request, ok := ctx.Value(requestKey{}).(requestIdentity)
	return request.principal, ok
}

func CorrelationID(ctx context.Context) string {
	request, _ := ctx.Value(requestKey{}).(requestIdentity)
	return request.correlationID
}

// Require protects a service route or a route with a workspaceId path value.
func (a *Authorizer) Require(permission Permission, next http.Handler) http.Handler {
	return a.protect(next, func(p Principal, r *http.Request) bool {
		workspace := r.PathValue("workspaceId")
		if isGlobal(permission) {
			return workspace == "" && p.Allows(permission, "")
		}
		return workspace != "" && p.Allows(permission, workspace)
	}, !isGlobal(permission), string(permission))
}

// RequireWorkspaceList protects the workspace collection. The handler uses
// the authenticated principal's WorkspaceIDs to select its results.
func (a *Authorizer) RequireWorkspaceList(next http.Handler) http.Handler {
	return a.protect(next, func(p Principal, r *http.Request) bool {
		return r.PathValue("workspaceId") == "" && len(p.workspaces) != 0
	}, false, "workspace:list")
}

func (a *Authorizer) protect(next http.Handler, allowed func(Principal, *http.Request) bool, workspaceRoute bool, action string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		principal, ok := a.authenticate(r.Header)
		identity := requestIdentity{
			principal: principal, correlationID: newCorrelationID(), workspace: r.PathValue("workspaceId"),
			action: action, logger: a.logger,
		}
		if !ok {
			w.Header().Set("WWW-Authenticate", "Bearer")
			identity.deny(w, r.Context(), http.StatusUnauthorized, "unauthenticated")
			return
		}
		if workspaceRoute && !principal.Allows(WorkspaceRead, identity.workspace) {
			identity.deny(w, r.Context(), http.StatusNotFound, "not_found")
			return
		}
		if !allowed(principal, r) {
			identity.deny(w, r.Context(), http.StatusForbidden, "forbidden")
			return
		}
		ctx := context.WithValue(r.Context(), requestKey{}, identity)
		safe := r.Clone(ctx)
		safe.Header.Del("Authorization")
		next.ServeHTTP(w, safe)
	})
}

func (identity requestIdentity) deny(w http.ResponseWriter, ctx context.Context, status int, code string) {
	if identity.logger != nil {
		attributes := []slog.Attr{
			slog.String("correlationId", identity.correlationID),
			slog.String("action", identity.action),
			slog.String("outcome", "denied"),
			slog.Int("status", status),
			slog.String("code", code),
		}
		if identity.principal.ID() != "" {
			attributes = append(attributes, slog.String("actor", identity.principal.ID()))
		}
		if validWorkspaceID(identity.workspace) && identity.principal.Allows(WorkspaceRead, identity.workspace) {
			attributes = append(attributes, slog.String("workspaceId", identity.workspace))
		}
		identity.logger.LogAttrs(ctx, slog.LevelWarn, "request denied", attributes...)
	}
	writeProblem(w, identity.correlationID, status, code)
}

func writeDenial(w http.ResponseWriter, r *http.Request, status int, code string) {
	identity, _ := r.Context().Value(requestKey{}).(requestIdentity)
	identity.deny(w, r.Context(), status, code)
}

type problem struct {
	Type          string                `json:"type"`
	Title         string                `json:"title"`
	Status        int                   `json:"status"`
	Code          string                `json:"code"`
	CorrelationID string                `json:"correlationId"`
	Diagnostics   []compiler.Diagnostic `json:"diagnostics,omitempty"`
}

func writeProblem(w http.ResponseWriter, correlation string, status int, code string) {
	writeProblemDetails(w, correlation, status, code, nil)
}

func writeProblemDetails(w http.ResponseWriter, correlation string, status int, code string, diagnostics []compiler.Diagnostic) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(problem{Type: "urn:netstate:problem:" + code, Title: http.StatusText(status),
		Status: status, Code: code, CorrelationID: correlation, Diagnostics: diagnostics})
}

func newCorrelationID() string {
	var id [16]byte
	rand.Read(id[:])
	id[6] = id[6]&0x0f | 0x40
	id[8] = id[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
}
