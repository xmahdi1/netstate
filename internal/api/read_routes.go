package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/xmahdi1/netstate/internal/app"
	"github.com/xmahdi1/netstate/internal/compiler"
	"github.com/xmahdi1/netstate/internal/intent"
)

// WorkspaceRevision is a stored revision supplied by the server operator.
// Manifest is local to the server and is read when the routes are registered.
type WorkspaceRevision struct {
	ID        string      `json:"id"`
	Name      intent.Name `json:"name"`
	Revision  string      `json:"revision"`
	CreatedAt time.Time   `json:"createdAt"`
	UpdatedAt time.Time   `json:"updatedAt"`
	Manifest  string      `json:"-"`
}

type deviceView struct {
	ID     intent.ResourceID `json:"id"`
	Driver intent.DriverRef  `json:"driver"`
}

type workspaceView struct {
	metadata   WorkspaceRevision
	devices    []deviceView
	validation app.ValidationReport
	prepared   app.PreparedWorkspace
	digest     [32]byte
}

type readRoutes struct {
	workspaces map[string]workspaceView
	cursorKey  [32]byte
}

var revisionPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)

// RegisterReadRoutes loads a fixed set of workspace revisions before serving.
func (s *Server) RegisterReadRoutes(ctx context.Context, service app.Service, revisions []WorkspaceRevision) error {
	if s.readRoutes != nil {
		return ErrInvalidServerConfig
	}
	routes := readRoutes{workspaces: make(map[string]workspaceView, len(revisions))}
	drivers, err := service.DriverProfiles()
	if err != nil {
		return err
	}
	for _, revision := range revisions {
		if !validWorkspaceID(revision.ID) || !revision.Name.Valid() || !revisionPattern.MatchString(revision.Revision) ||
			revision.CreatedAt.IsZero() || revision.UpdatedAt.Before(revision.CreatedAt) || !filepath.IsAbs(revision.Manifest) {
			return ErrInvalidServerConfig
		}
		if _, exists := routes.workspaces[revision.ID]; exists {
			return ErrInvalidServerConfig
		}
		prepared, err := service.PrepareWorkspace(ctx, revision.Manifest)
		if err != nil {
			return err
		}
		workspace, validation := prepared.Intent(), prepared.Validation()
		if validation.Valid && revision.Name != workspace.ID.Name {
			return ErrInvalidServerConfig
		}
		devices := make([]deviceView, 0, len(workspace.Devices))
		for _, device := range workspace.Devices {
			devices = append(devices, deviceView{ID: device.ID, Driver: device.Driver})
		}
		canonical, err := json.Marshal(workspace)
		if err != nil {
			return err
		}
		revision.Manifest = ""
		validation.Diagnostics = safeValidationDiagnostics(validation.Diagnostics)
		routes.workspaces[revision.ID] = workspaceView{
			metadata: revision, devices: devices, validation: validation, prepared: prepared, digest: sha256.Sum256(canonical),
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	rand.Read(routes.cursorKey[:])
	s.Handle("GET /api/v1/healthz", ServerRead, statusHandler("ok"))
	s.Handle("GET /api/v1/readyz", ServerRead, statusHandler("ready"))
	s.Handle("GET /api/v1/drivers", ServerRead, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writePage(w, r, drivers, routes.cursorKey, "")
	}))
	s.HandleWorkspaceList(http.HandlerFunc(routes.listWorkspaces))
	s.Handle("GET /api/v1/workspaces/{workspaceId}", WorkspaceRead, routes.workspace(getWorkspace))
	s.Handle("GET /api/v1/workspaces/{workspaceId}/devices", WorkspaceRead, routes.workspace(routes.listDevices))
	s.Handle("POST /api/v1/workspaces/{workspaceId}/validations", WorkspaceRead, routes.workspace(validateWorkspace))
	s.readRoutes = &routes
	return nil
}

func statusHandler(status string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]string{"status": status})
	}
}

func (routes readRoutes) listWorkspaces(w http.ResponseWriter, r *http.Request) {
	principal, _ := PrincipalFrom(r.Context())
	ids := principal.WorkspaceIDs()
	items := make([]WorkspaceRevision, 0, len(ids))
	for _, id := range ids {
		if workspace, exists := routes.workspaces[id]; exists {
			items = append(items, workspace.metadata)
		}
	}
	writePage(w, r, items, routes.cursorKey, "")
}

func (routes readRoutes) workspace(handle func(http.ResponseWriter, *http.Request, workspaceView)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		workspace, exists := routes.workspaces[r.PathValue("workspaceId")]
		if !exists {
			writeProblem(w, CorrelationID(r.Context()), http.StatusNotFound, "not_found")
			return
		}
		handle(w, r, workspace)
	}
}

func getWorkspace(w http.ResponseWriter, _ *http.Request, workspace workspaceView) {
	w.Header().Set("ETag", strconv.Quote(workspace.metadata.Revision))
	writeJSON(w, workspace.metadata)
}

func (routes readRoutes) listDevices(w http.ResponseWriter, r *http.Request, workspace workspaceView) {
	if !workspace.validation.Valid {
		writeProblemDetails(w, CorrelationID(r.Context()), http.StatusUnprocessableEntity, "invalid_intent", workspace.validation.Diagnostics)
		return
	}
	writePage(w, r, workspace.devices, routes.cursorKey, workspace.metadata.Revision)
}

func validateWorkspace(w http.ResponseWriter, r *http.Request, workspace workspaceView) {
	var request struct {
		Revision string `json:"revision"`
	}
	if !DecodeRequest(w, r, &request) {
		return
	}
	correlation := CorrelationID(r.Context())
	switch {
	case !revisionPattern.MatchString(request.Revision):
		writeProblem(w, correlation, http.StatusBadRequest, "invalid_request")
	case request.Revision != workspace.metadata.Revision:
		writeProblem(w, correlation, http.StatusConflict, "revision_conflict")
	case !workspace.validation.Valid:
		writeProblemDetails(w, correlation, http.StatusUnprocessableEntity, "invalid_intent", workspace.validation.Diagnostics)
	default:
		writeJSON(w, workspace.validation)
	}
}

func safeValidationDiagnostics(diagnostics []compiler.Diagnostic) []compiler.Diagnostic {
	safe := make([]compiler.Diagnostic, 0, min(len(diagnostics), 100))
	for _, diagnostic := range diagnostics[:min(len(diagnostics), 100)] {
		path := "/"
		// Parser errors can contain arbitrary input keys and absolute paths.
		if slices.Contains([]string{"/spec", "/spec/sources", "/spec/management", "/devices", "/sites", "/links",
			"/segments", "/routingInstances", "/interfaces", "/staticRoutes", "/extensions"}, diagnostic.Path) {
			path = diagnostic.Path
		}
		safe = append(safe, compiler.Diagnostic{Code: diagnostic.Code, Path: path, Message: "Check the stored workspace intent."})
	}
	return safe
}

func writeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}
