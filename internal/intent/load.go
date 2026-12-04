package intent

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const (
	maxSourceFiles    = 128
	maxWorkspaceBytes = 16 << 20
)

type LoadedWorkspace struct {
	Workspace  Workspace
	Devices    []Device
	Sites      []Site
	Links      []Link
	profiles   []InterfaceProfile
	segments   []workspaceDocument[SegmentSpec]
	instances  []workspaceDocument[RoutingInstanceSpec]
	routes     []workspaceDocument[StaticRouteSpec]
	extensions []workspaceDocument[VendorExtensionSpec]
}

// LoadWorkspace reads a manifest and its listed source documents in file order.
// Each source path is relative to the manifest's directory.
func LoadWorkspace(filename string) (LoadedWorkspace, error) {
	directory := filepath.Dir(filename)
	root, err := os.OpenRoot(directory)
	if err != nil {
		return LoadedWorkspace{}, fmt.Errorf("%s: %w", filename, err)
	}
	defer root.Close()

	var result LoadedWorkspace
	usedBytes, err := loadFile(root, filepath.Base(filename), maxWorkspaceBytes, false, func(data []byte, _ int) error {
		var err error
		result.Workspace, err = decodeWorkspace(data)
		return err
	})
	if err != nil {
		return LoadedWorkspace{}, fmt.Errorf("%s: %w", filename, err)
	}
	sources := result.Workspace.Spec.Sources
	if len(sources) > maxSourceFiles {
		return LoadedWorkspace{}, fmt.Errorf("%s: spec.sources exceeds %d files", filename, maxSourceFiles)
	}
	for i, source := range sources {
		if !fs.ValidPath(source) || source == "." || strings.ContainsAny(source, "\\:") {
			return LoadedWorkspace{}, fmt.Errorf("%s: spec.sources[%d] must be a relative file path within the workspace", filename, i)
		}
		local, err := filepath.Localize(source)
		if err != nil {
			return LoadedWorkspace{}, fmt.Errorf("%s: spec.sources[%d]: %w", filename, i, err)
		}
		sourcePath := filepath.Join(directory, local)
		size, err := loadFile(root, local, maxWorkspaceBytes-usedBytes, true, func(data []byte, line int) error {
			return result.addSourceDocument(data, sourcePath, line)
		})
		if err != nil {
			return LoadedWorkspace{}, fmt.Errorf("%s: %w", sourcePath, err)
		}
		usedBytes += size
	}
	return result, nil
}

func (workspace *LoadedWorkspace) addSourceDocument(data []byte, path string, line int) error {
	header, err := readDocumentHeader(data)
	if err != nil {
		return err
	}
	switch header.Kind {
	case DeviceKind:
		device, err := decodeDevice(data)
		if err != nil {
			return err
		}
		workspace.Devices = append(workspace.Devices, device)
	case SiteKind:
		var site Site
		if err := decodeVersioned(data, &site); err != nil {
			return err
		}
		if err := site.Document.validate(SiteKind); err != nil {
			return err
		}
		if site.Spec == nil {
			return errors.New("spec is required")
		}
		workspace.Sites = append(workspace.Sites, site)
	case LinkKind:
		var link Link
		if err := decodeVersioned(data, &link); err != nil {
			return err
		}
		if err := link.Document.validate(LinkKind); err != nil {
			return err
		}
		if link.Spec == nil {
			return errors.New("spec is required")
		}
		workspace.Links = append(workspace.Links, link)
	case InterfaceProfileKind:
		var profile InterfaceProfile
		if err := decodeVersioned(data, &profile); err != nil {
			return err
		}
		if err := profile.Document.validate(InterfaceProfileKind); err != nil {
			return err
		}
		if profile.Spec == nil {
			return errors.New("spec is required")
		}
		profile.source = fmt.Sprintf("%s:%d", path, line)
		workspace.profiles = append(workspace.profiles, profile)
	case SegmentKind:
		return addTypedDocument(data, header.Kind, &workspace.segments)
	case RoutingInstanceKind:
		return addTypedDocument(data, header.Kind, &workspace.instances)
	case StaticRouteKind:
		return addTypedDocument(data, header.Kind, &workspace.routes)
	case VendorExtensionKind:
		return addTypedDocument(data, header.Kind, &workspace.extensions)
	default:
		return fmt.Errorf("unsupported workspace source kind %q", header.Kind)
	}
	return nil
}

func addTypedDocument[T any](data []byte, kind Kind, documents *[]workspaceDocument[T]) error {
	var document workspaceDocument[T]
	if err := decodeVersioned(data, &document); err != nil {
		return err
	}
	if err := document.Document.validate(kind); err != nil {
		return err
	}
	if document.Spec == nil {
		return errors.New("spec is required")
	}
	*documents = append(*documents, document)
	return nil
}

func loadFile(root *os.Root, name string, remaining int, multiDocument bool, visit func([]byte, int) error) (int, error) {
	extension := strings.ToLower(filepath.Ext(name))
	switch extension {
	case ".json", ".yaml", ".yml":
	default:
		return 0, errors.New("expected a .json, .yaml, or .yml file")
	}
	limit := min(maxFileBytes, remaining)
	data, err := readRegularFile(root, name, limit)
	if err != nil {
		return 0, err
	}
	if len(data) > limit {
		if limit < maxFileBytes {
			return 0, fmt.Errorf("workspace exceeds %d bytes", maxWorkspaceBytes)
		}
		return 0, fmt.Errorf("file exceeds %d bytes", maxFileBytes)
	}
	if extension == ".json" {
		if err := checkJSON(data); err != nil {
			return 0, err
		}
		leading := len(data) - len(bytes.TrimLeft(data, " \t\r\n"))
		return len(data), visit(data, 1+bytes.Count(data[:leading], []byte("\n")))
	}
	return len(data), readYAML(data, multiDocument, visit)
}

func readRegularFile(root *os.Root, name string, limit int) ([]byte, error) {
	info, err := root.Stat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("expected a regular file")
	}
	file, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("expected a regular file")
	}
	return io.ReadAll(io.LimitReader(file, int64(limit)+1))
}
