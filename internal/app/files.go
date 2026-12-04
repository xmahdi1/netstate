package app

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/xmahdi1/netstate/internal/compiler"
)

const ManifestName = "netstate.yaml"

const starterManifest = `apiVersion: netstate.io/v1alpha1
kind: Workspace
metadata: {name: example-lab}
spec:
  sources: [device.yaml]
`

const starterDevice = `apiVersion: netstate.io/v1alpha1
kind: Device
metadata: {name: example-switch}
spec:
  driver: example.mock
`

//go:embed workspace.schema.json
var workspaceSchema string

func (s Service) Schema() string {
	return workspaceSchema
}

func (s Service) Init(ctx context.Context, directory string) ([]string, error) {
	return publishFiles(ctx, directory, []newFile{
		{name: "device.yaml", contents: []byte(starterDevice)},
		{name: ManifestName, contents: []byte(starterManifest)},
	})
}

func (s Service) SaveCompileReport(ctx context.Context, directory string, report compiler.Report) (string, error) {
	if report.Output == nil || len(report.Diagnostics) != 0 {
		return "", errors.New("only successful compile reports can be saved")
	}
	contents, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return "", err
	}
	paths, err := publishFiles(ctx, directory, []newFile{{name: "compile.json", contents: append(contents, '\n')}})
	if err != nil {
		return "", err
	}
	return paths[0], nil
}

type newFile struct {
	name     string
	contents []byte
}

// Publish complete files using exclusive links. Publish the manifest last so
// readers cannot open a starter workspace before its source is available.
func publishFiles(ctx context.Context, directory string, files []newFile) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(directory, 0700); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	paths := make([]string, len(files))
	staged := make([]string, len(files))
	for i, entry := range files {
		paths[i] = filepath.Join(directory, entry.name)
		_, err := root.Lstat(entry.name)
		switch {
		case err == nil:
			return nil, fileConflict(paths[i])
		case !errors.Is(err, os.ErrNotExist):
			return nil, err
		}
	}
	for i, entry := range files {
		temp := ".netstate-" + rand.Text()
		file, err := root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return nil, err
		}
		staged[i] = temp
		defer root.Remove(temp)
		_, writeErr := file.Write(entry.contents)
		if err := errors.Join(writeErr, file.Close()); err != nil {
			return nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for i, entry := range files {
		if err := root.Link(staged[i], entry.name); err != nil {
			if errors.Is(err, os.ErrExist) {
				err = fileConflict(paths[i])
			}
			for j := 0; j < i; j++ {
				// Leave in place anything another process has since replaced.
				source, sourceErr := root.Lstat(staged[j])
				destination, destinationErr := root.Lstat(files[j].name)
				if sourceErr == nil && destinationErr == nil && os.SameFile(source, destination) {
					err = errors.Join(err, root.Remove(files[j].name))
				}
			}
			return nil, err
		}
	}
	return paths, nil
}

func fileConflict(path string) error {
	return &os.PathError{Op: "create", Path: path, Err: os.ErrExist}
}
