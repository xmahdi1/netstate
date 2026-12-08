package intent

import (
	"bytes"
	json "encoding/json/v2"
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

// ReadConfiguration decodes one strict YAML or JSON configuration object.
func ReadConfiguration(filename string, target any) error {
	root, err := os.OpenRoot(filepath.Dir(filename))
	if err != nil {
		return err
	}
	defer root.Close()
	_, err = loadFile(root, filepath.Base(filename), maxFileBytes, false, func(data []byte, _ int) error {
		if !bytes.HasPrefix(bytes.TrimSpace(data), []byte("{")) {
			return errors.New("expected a configuration object")
		}
		return json.Unmarshal(data, target, json.RejectUnknownMembers(true))
	})
	return err
}

type LoadedWorkspace struct {
	Workspace     Workspace
	Devices       []Device
	Sites         []Site
	Links         []Link
	profiles      []InterfaceProfile
	segments      []workspaceDocument[SegmentSpec]
	instances     []workspaceDocument[RoutingInstanceSpec]
	routes        []workspaceDocument[StaticRouteSpec]
	extensions    []workspaceDocument[VendorExtensionSpec]
	filename      string
	deviceSources map[ResourceRef]SourceLocation
}

type SourceLocation struct {
	File string `json:"file"`
	Line int    `json:"line"`
}

// DeviceSource returns a location relative to the workspace manifest.
func (workspace LoadedWorkspace) DeviceSource(id ResourceID) SourceLocation {
	return workspace.deviceSources[id.ResourceRef]
}

// LoadWorkspace reads a manifest and its listed source documents in file order.
// Each source path is relative to the manifest's directory.
func LoadWorkspace(filename string) (LoadedWorkspace, error) {
	directory := filepath.Dir(filename)
	root, err := os.OpenRoot(directory)
	if err != nil {
		return LoadedWorkspace{}, &InputError{File: filename, Path: "/", Err: err}
	}
	defer root.Close()

	result := LoadedWorkspace{filename: filename, deviceSources: make(map[ResourceRef]SourceLocation)}
	usedBytes, err := loadFile(root, filepath.Base(filename), maxWorkspaceBytes, false, func(data []byte, _ int) error {
		var err error
		result.Workspace, err = decodeWorkspace(data)
		return err
	})
	if err != nil {
		return LoadedWorkspace{}, &InputError{File: filename, Err: err}
	}
	sources := result.Workspace.Spec.Sources
	if len(sources) > maxSourceFiles {
		return LoadedWorkspace{}, &InputError{File: filename, Path: "/spec/sources", Err: fmt.Errorf("spec.sources exceeds %d files", maxSourceFiles)}
	}
	for i, source := range sources {
		if !fs.ValidPath(source) || source == "." || strings.ContainsAny(source, "\\:") {
			return LoadedWorkspace{}, &InputError{File: filename, Path: fmt.Sprintf("/spec/sources/%d", i),
				Err: fmt.Errorf("spec.sources[%d] must be a relative file path within the workspace", i)}
		}
		local, err := filepath.Localize(source)
		if err != nil {
			return LoadedWorkspace{}, &InputError{File: filename, Path: fmt.Sprintf("/spec/sources/%d", i), Err: fmt.Errorf("spec.sources[%d]: %w", i, err)}
		}
		sourcePath := filepath.Join(directory, local)
		size, err := loadFile(root, local, maxWorkspaceBytes-usedBytes, true, func(data []byte, line int) error {
			return result.addSourceDocument(data, sourcePath, SourceLocation{File: source, Line: line})
		})
		if err != nil {
			return LoadedWorkspace{}, &InputError{File: sourcePath, Err: err}
		}
		usedBytes += size
	}
	return result, nil
}

func (workspace *LoadedWorkspace) addSourceDocument(data []byte, path string, location SourceLocation) error {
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
		workspace.deviceSources[documentID(workspace.Workspace.Metadata.Name, device.Document).ResourceRef] = location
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
		profile.source = fmt.Sprintf("%s:%d", path, location.Line)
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
