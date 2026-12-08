package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/xmahdi1/netstate/internal/app"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/state"
)

const serverConfigVersion = "netstate.io/server/v1alpha1"

type serveConfig struct {
	APIVersion      string           `json:"apiVersion"`
	Listen          string           `json:"listen"`
	CertificateFile string           `json:"certificateFile"`
	PrivateKeyFile  string           `json:"privateKeyFile"`
	JobsDir         string           `json:"jobsDir"`
	Identities      []IdentityConfig `json:"identities"`
	Workspaces      []serveWorkspace `json:"workspaces"`
}

type serveWorkspace struct {
	ID            string      `json:"id"`
	Name          intent.Name `json:"name"`
	Revision      string      `json:"revision"`
	Manifest      string      `json:"manifest"`
	StateDir      string      `json:"stateDir"`
	KeyFile       string      `json:"keyFile"`
	LabEnrollment string      `json:"labEnrollment"`
}

// Serve validates operator configuration, keeps state reservations while it
// serves, and closes the queue and reservations after the server stops.
func Serve(ctx context.Context, service app.Service, filename string, logger *slog.Logger, ready func(string) error) (err error) {
	config, err := loadServeConfig(filename)
	if err != nil {
		return err
	}
	authorizer, err := NewAuthorizer(config.Identities)
	if err != nil {
		return err
	}
	server, err := NewServer(ServerConfig{Listen: config.Listen, CertificateFile: config.CertificateFile,
		PrivateKeyFile: config.PrivateKeyFile, Logger: logger}, authorizer)
	if err != nil {
		return fmt.Errorf("%w: check listen address and TLS files", err)
	}
	if server.http.TLSConfig != nil {
		cert := server.http.TLSConfig.Certificates[0].Leaf
		now := time.Now()
		if cert == nil || now.Before(cert.NotBefore) || now.After(cert.NotAfter) {
			return fmt.Errorf("%w: TLS certificate is outside its validity period", ErrInvalidServerConfig)
		}
	}

	revisions, plans, err := config.workspaceRoutes()
	if err != nil {
		return err
	}
	if err := server.RegisterReadRoutes(ctx, service, revisions); err != nil {
		return fmt.Errorf("%w: check workspace manifests and revisions", ErrInvalidServerConfig)
	}
	for _, plan := range plans {
		workspace := server.readRoutes.workspaces[plan.WorkspaceID]
		if !workspace.validation.Valid ||
			(plan.LabEnrollment != "" && workspace.prepared.ValidateLabEnrollment(plan.LabEnrollment) != nil) {
			return fmt.Errorf("%w: check stateful workspace intent and enrollment", ErrInvalidServerConfig)
		}
		key, keyErr := state.FileSnapshotKeys(plan.KeyFile)(ctx, workspace.metadata.Name)
		validKey := key != [32]byte{}
		clear(key[:])
		if keyErr != nil || !validKey {
			return fmt.Errorf("%w: check the workspace snapshot key file", ErrInvalidServerConfig)
		}
	}
	for _, plan := range plans {
		owner, err := state.ReserveWorkspace(ctx, plan.StateDir)
		if err != nil {
			return fmt.Errorf("reserve workspace %s: %w", plan.WorkspaceID, safeStoreError(err))
		}
		defer func() { err = errors.Join(err, owner.Close()) }()
		ctx = owner.Context(ctx)
		store, err := state.OpenReadOnly(ctx, plan.StateDir, server.readRoutes.workspaces[plan.WorkspaceID].metadata.Name)
		if err != nil {
			return fmt.Errorf("open workspace %s state: %w", plan.WorkspaceID, safeStoreError(err))
		}
		if err := store.Close(); err != nil {
			return fmt.Errorf("close workspace state: %w", safeStoreError(err))
		}
	}

	jobs, err := state.OpenJobStore(ctx, config.JobsDir)
	if err != nil {
		return fmt.Errorf("open server job queue: %w", safeStoreError(err))
	}
	defer func() { err = errors.Join(err, jobs.Close()) }()
	workers, err := server.RegisterJobRoutes(jobs)
	if err != nil {
		return err
	}
	if err := server.RegisterPlanRoutes(plans); err != nil {
		return err
	}
	return server.run(ctx, workers, ready)
}

func loadServeConfig(filename string) (serveConfig, error) {
	var config serveConfig
	absolute, err := filepath.Abs(filename)
	if err != nil || intent.ReadConfiguration(absolute, &config) != nil {
		return config, fmt.Errorf("%w: expected one YAML or JSON file with supported fields", ErrInvalidServerConfig)
	}
	if config.APIVersion != serverConfigVersion || config.JobsDir == "" || len(config.Workspaces) == 0 {
		return config, fmt.Errorf("%w: expected apiVersion %s, jobsDir, and workspaces", ErrInvalidServerConfig, serverConfigVersion)
	}
	directory := filepath.Dir(absolute)
	resolve := func(path string) string {
		if path == "" || filepath.IsAbs(path) {
			return path
		}
		return filepath.Join(directory, path)
	}
	config.JobsDir = resolve(config.JobsDir)
	config.CertificateFile = resolve(config.CertificateFile)
	config.PrivateKeyFile = resolve(config.PrivateKeyFile)
	for _, file := range []struct {
		path string
		mask os.FileMode
	}{{config.CertificateFile, 0022}, {config.PrivateKeyFile, 0077}} {
		if file.path == "" {
			continue
		}
		info, err := os.Lstat(file.path)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&file.mask != 0 {
			return config, fmt.Errorf("%w: use regular TLS files and restrict access to the private key", ErrInvalidServerConfig)
		}
	}
	for i := range config.Workspaces {
		workspace := &config.Workspaces[i]
		workspace.Manifest = resolve(workspace.Manifest)
		workspace.StateDir = resolve(workspace.StateDir)
		workspace.KeyFile = resolve(workspace.KeyFile)
		workspace.LabEnrollment = resolve(workspace.LabEnrollment)
	}
	return config, nil
}

func (config serveConfig) workspaceRoutes() ([]WorkspaceRevision, []PlanWorkspace, error) {
	revisions := make([]WorkspaceRevision, 0, len(config.Workspaces))
	var plans []PlanWorkspace
	ids := make(map[string]bool, len(config.Workspaces))
	var directories []os.FileInfo
	if jobInfo, err := os.Stat(config.JobsDir); err == nil {
		directories = append(directories, jobInfo)
	}
	for _, workspace := range config.Workspaces {
		if !validWorkspaceID(workspace.ID) || ids[workspace.ID] {
			return nil, nil, fmt.Errorf("%w: workspaces require unique UUIDs", ErrInvalidServerConfig)
		}
		ids[workspace.ID] = true
		info, err := os.Stat(workspace.Manifest)
		if err != nil || !info.Mode().IsRegular() {
			return nil, nil, fmt.Errorf("%w: check the workspace manifest path", ErrInvalidServerConfig)
		}
		updatedAt := info.ModTime().UTC()
		revisions = append(revisions, WorkspaceRevision{
			ID: workspace.ID, Name: workspace.Name, Revision: workspace.Revision,
			Manifest: workspace.Manifest, CreatedAt: updatedAt, UpdatedAt: updatedAt,
		})
		if workspace.StateDir == "" && workspace.KeyFile == "" && workspace.LabEnrollment == "" {
			continue
		}
		dir, err := os.Stat(workspace.StateDir)
		if err != nil || !dir.IsDir() || workspace.KeyFile == "" {
			return nil, nil, fmt.Errorf("%w: provide existing stateDir and keyFile together", ErrInvalidServerConfig)
		}
		if slices.ContainsFunc(directories, func(existing os.FileInfo) bool { return os.SameFile(existing, dir) }) {
			return nil, nil, fmt.Errorf("%w: workspaces and the job queue need distinct directories", ErrInvalidServerConfig)
		}
		directories = append(directories, dir)
		plans = append(plans, PlanWorkspace{
			WorkspaceID: workspace.ID, StateDir: workspace.StateDir, KeyFile: workspace.KeyFile, LabEnrollment: workspace.LabEnrollment,
		})
	}
	for _, identity := range config.Identities {
		for id := range identity.Workspaces {
			if !ids[id] {
				return nil, nil, fmt.Errorf("%w: identity refers to an unconfigured workspace", ErrInvalidServerConfig)
			}
		}
	}
	return revisions, plans, nil
}

func safeStoreError(err error) error {
	for _, known := range []error{state.ErrBusy, state.ErrUnsafeLocation, state.ErrNotFound,
		state.ErrCorrupt, state.ErrUnsupportedPlatform, state.ErrForeignDatabase, state.ErrUnsupportedVersion,
		state.ErrWorkspaceMismatch, context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, known) {
			return known
		}
	}
	return errors.New("check state directory permissions and database")
}
