package state

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
)

type ownershipKey struct{}

type workspaceOwners struct {
	owner *WorkspaceOwnership
	next  *workspaceOwners
}

// WorkspaceOwnership reserves workspace writes across individual operations.
type WorkspaceOwnership struct {
	mu        sync.RWMutex
	path      string
	directory os.FileInfo
	lock      *os.File
}

// ReserveWorkspace holds write ownership until Close. Read-only inspection
// still uses the per-operation directory lock.
func ReserveWorkspace(ctx context.Context, path string) (*WorkspaceOwnership, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if path == "" {
		return nil, ErrInvalidRecord
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	dir, err := lockDirectory(absolute, false)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	info, err := dir.Stat()
	if err != nil {
		return nil, err
	}
	owner, err := lockWorkspaceWriter(dir)
	if err != nil {
		return nil, err
	}
	return &WorkspaceOwnership{path: absolute, directory: info, lock: owner}, nil
}

// Context allows operations on this reservation. Multiple owners can be added
// to the same context before starting the server.
func (o *WorkspaceOwnership) Context(ctx context.Context) context.Context {
	next, _ := ctx.Value(ownershipKey{}).(*workspaceOwners)
	return context.WithValue(ctx, ownershipKey{}, &workspaceOwners{owner: o, next: next})
}

// Close releases ownership after stores opened through this reservation close.
func (o *WorkspaceOwnership) Close() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.lock == nil {
		return nil
	}
	err := o.lock.Close()
	o.lock = nil
	return err
}

func workspaceWriter(ctx context.Context, dir *os.File) (func() error, error) {
	owners, _ := ctx.Value(ownershipKey{}).(*workspaceOwners)
	if owners != nil {
		info, err := dir.Stat()
		if err != nil {
			return nil, err
		}
		for match := owners; match != nil; match = match.next {
			owner := match.owner
			if !os.SameFile(info, owner.directory) {
				if dir.Name() == owner.path {
					return nil, ErrUnsafeLocation
				}
				continue
			}
			owner.mu.RLock()
			if owner.lock == nil {
				owner.mu.RUnlock()
				return nil, ErrBusy
			}
			return func() error {
				owner.mu.RUnlock()
				return nil
			}, nil
		}
	}
	file, err := lockWorkspaceWriter(dir)
	if err != nil {
		return nil, err
	}
	return file.Close, nil
}

func releaseStateDirectory(dir *os.File, writer func() error) error {
	if writer == nil {
		return dir.Close()
	}
	return errors.Join(writer(), dir.Close())
}
