// Package state stores local workspace records in SQLite.
package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync"

	"github.com/xmahdi1/netstate/internal/intent"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

const databaseName = "state.db"

var (
	ErrBusy                = errors.New("workspace state already has a writer")
	ErrUnsafeLocation      = errors.New("workspace state requires a private directory and private regular files")
	ErrUnsupportedPlatform = errors.New("local state storage requires Linux")
	ErrCorrupt             = errors.New("workspace state database is corrupt")
	ErrForeignDatabase     = errors.New("database is not a NetState state database")
	ErrUnsupportedVersion  = errors.New("unsupported state schema version")
	ErrWorkspaceMismatch   = errors.New("state belongs to another workspace")
	ErrInvalidRecord       = errors.New("invalid state record")
	ErrNotFound            = errors.New("state record not found")
	ErrConflict            = errors.New("state record conflicts with an existing record")
	ErrSnapshotKey         = errors.New("snapshot key unavailable or unable to decrypt snapshot")
	ErrInvalidApproval     = errors.New("adoption approval does not match the proposal")
	ErrReadOnly            = errors.New("workspace state is open for inspection only")
	ErrUnobservedField     = errors.New("adoption requires a present observation for every requested field")
)

// Store holds the single writer lock for its workspace directory until Close.
type Store struct {
	mu            sync.RWMutex
	directory     *os.File
	db            *sql.DB
	workspace     intent.Name
	readOnly      bool
	releaseWriter func() error
}

// Open creates or opens a state directory under a trusted local parent. The
// directory is dedicated to one workspace and must not be moved while open.
func Open(ctx context.Context, path string, workspace intent.Name) (*Store, error) {
	return openStore(ctx, path, workspace, false, true)
}

// OpenExisting opens workspace state for updates without creating a directory or database.
func OpenExisting(ctx context.Context, path string, workspace intent.Name) (*Store, error) {
	return openStore(ctx, path, workspace, false, false)
}

// OpenReadOnly inspects an existing workspace. It never creates a database or
// runs a schema migration. It takes the directory lock to coordinate with writers.
func OpenReadOnly(ctx context.Context, path string, workspace intent.Name) (*Store, error) {
	return openStore(ctx, path, workspace, true, false)
}

func openStore(ctx context.Context, path string, workspace intent.Name, readOnly, create bool) (*Store, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !workspace.Valid() {
		return nil, ErrInvalidRecord
	}
	store, err := openLockedDatabase(ctx, path, readOnly, create, !readOnly, func(ctx context.Context, db *sql.DB, fresh bool) error {
		return prepareSchema(ctx, db, workspace, fresh, readOnly)
	})
	if err != nil {
		return nil, err
	}
	store.workspace = workspace
	return store, nil
}

type prepareDatabase func(context.Context, *sql.DB, bool) error

func openLockedDatabase(ctx context.Context, path string, readOnly, create, reserveWriter bool, prepare prepareDatabase) (*Store, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if path == "" {
		return nil, ErrInvalidRecord
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	directory, err := lockDirectory(path, create)
	if err != nil {
		return nil, fmt.Errorf("open workspace state directory: %w", err)
	}
	var releaseWriter func() error
	if reserveWriter {
		releaseWriter, err = workspaceWriter(ctx, directory)
		if err != nil {
			directory.Close()
			return nil, fmt.Errorf("reserve workspace writer: %w", err)
		}
	}
	db, err := openDatabase(ctx, directory, readOnly, create, prepare)
	if err != nil {
		_ = releaseStateDirectory(directory, releaseWriter)
		return nil, fmt.Errorf("open workspace state: %w", classify(err))
	}
	return &Store{directory: directory, db: db, readOnly: readOnly, releaseWriter: releaseWriter}, nil
}

func openDatabase(ctx context.Context, directory *os.File, readOnly, create bool, prepare prepareDatabase) (*sql.DB, error) {
	exists, err := checkDatabaseFiles(directory)
	if err != nil {
		return nil, err
	}
	if !exists {
		if !create {
			return nil, ErrNotFound
		}
		if err := initialize(ctx, directory, prepare); err != nil {
			return nil, err
		}
	}
	db, err := connectDatabase(filepath.Join(directory.Name(), databaseName), readOnly)
	if err != nil {
		return nil, err
	}
	if err := prepare(ctx, db, false); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func initialize(ctx context.Context, directory *os.File, prepare prepareDatabase) error {
	file, err := os.CreateTemp(directory.Name(), ".state-*.db")
	if err != nil {
		return err
	}
	path := file.Name()
	defer os.Remove(path)
	if err := errors.Join(file.Chmod(0600), file.Close()); err != nil {
		return err
	}
	db, err := connect(path)
	if err != nil {
		return err
	}
	if err := errors.Join(prepare(ctx, db, true), db.Close()); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return publishDatabase(directory, path)
}

func connect(path string) (*sql.DB, error) {
	return connectDatabase(path, false)
}

func connectDatabase(path string, readOnly bool) (*sql.DB, error) {
	options := url.Values{
		"mode":    {"rw"},
		"_txlock": {"immediate"},
		"_pragma": {"foreign_keys(ON)", "trusted_schema(OFF)", "synchronous(FULL)"},
	}
	if readOnly {
		options.Set("mode", "ro")
		options.Set("_txlock", "deferred")
		options.Set("_pragma", "trusted_schema(OFF)")
	}
	uri := url.URL{Scheme: "file", Path: path, RawQuery: options.Encode()}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

// Close releases the writer lock after outstanding database operations return.
// Execution callers must stop and join their dispatch workers before closing.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.directory == nil {
		return nil
	}
	err := errors.Join(s.db.Close(), releaseStateDirectory(s.directory, s.releaseWriter))
	s.directory = nil
	return err
}

// Update commits a group of state changes together. Use only the Write value
// inside the callback, and return any error that should abort the transaction.
func (s *Store) Update(ctx context.Context, update func(*Write) error) error {
	if s.readOnly {
		return ErrReadOnly
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return classify(err)
	}
	defer tx.Rollback()
	if err := update(&Write{tx: tx, ctx: ctx, workspace: s.workspace}); err != nil {
		return classify(err)
	}
	return classify(tx.Commit())
}

func classify(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	var dbError *sqlite.Error
	if !errors.As(err, &dbError) {
		return err
	}
	switch dbError.Code() & 0xff {
	case sqlite3.SQLITE_BUSY, sqlite3.SQLITE_LOCKED:
		return ErrBusy
	case sqlite3.SQLITE_CORRUPT, sqlite3.SQLITE_NOTADB:
		return ErrCorrupt
	}
	switch dbError.Code() {
	case sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY, sqlite3.SQLITE_CONSTRAINT_UNIQUE:
		return ErrConflict
	case sqlite3.SQLITE_CONSTRAINT_FOREIGNKEY:
		return ErrNotFound
	}
	return err
}
