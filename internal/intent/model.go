// Package intent owns the versioned Workspace and Device document types.
package intent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
)

type APIVersion string
type Kind string
type Name string
type DriverRef string

const (
	V1Alpha1      APIVersion = "netstate.io/v1alpha1"
	WorkspaceKind Kind       = "Workspace"
	DeviceKind    Kind       = "Device"
)

type Metadata struct {
	Name Name `json:"name"`
}

type Document struct {
	APIVersion APIVersion `json:"apiVersion"`
	Kind       Kind       `json:"kind"`
	Metadata   Metadata   `json:"metadata"`
}

type Workspace struct {
	Document
	Spec *WorkspaceSpec `json:"spec"`
}

type WorkspaceSpec struct {
	Sources []string `json:"sources"`
}

type Device struct {
	Document
	Spec *DeviceSpec `json:"spec"`
}

type DeviceSpec struct {
	Driver DriverRef `json:"driver"`
}

var (
	namePattern   = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	driverPattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*(\.[a-z0-9]+(-[a-z0-9]+)*)*$`)
)

// ParseWorkspace decodes a JSON workspace without opening any listed sources.
func ParseWorkspace(data []byte) (Workspace, error) {
	var workspace Workspace
	if err := decodeDocument(data, &workspace); err != nil {
		return Workspace{}, err
	}
	if err := workspace.Document.validate(WorkspaceKind); err != nil {
		return Workspace{}, err
	}
	if workspace.Spec == nil {
		return Workspace{}, errors.New("spec is required")
	}
	return workspace, nil
}

// ParseDevice decodes a JSON device and checks its driver reference syntax.
func ParseDevice(data []byte) (Device, error) {
	var device Device
	if err := decodeDocument(data, &device); err != nil {
		return Device{}, err
	}
	if err := device.Document.validate(DeviceKind); err != nil {
		return Device{}, err
	}
	if device.Spec == nil {
		return Device{}, errors.New("spec is required")
	}
	if !driverPattern.MatchString(string(device.Spec.Driver)) {
		return Device{}, errors.New("spec.driver must be a lowercase driver name, optionally dotted")
	}
	return device, nil
}

func (document Document) validate(kind Kind) error {
	if document.APIVersion != V1Alpha1 {
		return fmt.Errorf("apiVersion must be %q", V1Alpha1)
	}
	if document.Kind != kind {
		return fmt.Errorf("kind must be %q", kind)
	}
	if !namePattern.MatchString(string(document.Metadata.Name)) {
		return errors.New("metadata.name must contain lowercase letters or digits separated by optional hyphens")
	}
	return nil
}

func decodeDocument(data []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("decode intent: %w", err)
	}
	if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
		return errors.New("expected a single JSON document")
	}
	return nil
}
