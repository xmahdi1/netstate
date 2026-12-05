// Package intent owns the versioned workspace and inventory documents.
package intent

import (
	"errors"
	"fmt"
	"net/netip"
	"regexp"
)

type APIVersion string
type Kind string
type Name string
type DriverRef string
type CredentialRef string
type NativeInterface string

const (
	V1Alpha1             APIVersion = "netstate.io/v1alpha1"
	WorkspaceKind        Kind       = "Workspace"
	DeviceKind           Kind       = "Device"
	SiteKind             Kind       = "Site"
	LinkKind             Kind       = "Link"
	InterfaceProfileKind Kind       = "InterfaceProfile"
	InterfaceKind        Kind       = "Interface"
	SegmentKind          Kind       = "Segment"
	RoutingInstanceKind  Kind       = "RoutingInstance"
	StaticRouteKind      Kind       = "StaticRoute"
	VendorExtensionKind  Kind       = "VendorExtension"
)

type Metadata struct {
	Name  Name `json:"name"`
	Scope Name `json:"scope,omitempty"`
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
	Sources    []string                `json:"sources"`
	Defaults   WorkspaceDefaults       `json:"defaults,omitzero"`
	Management WorkspaceManagementSpec `json:"management,omitzero"`
}

type Device struct {
	Document
	Spec *DeviceSpec `json:"spec"`
}

type DeviceSpec struct {
	Driver     DriverRef                `json:"driver"`
	Management ManagementSpec           `json:"management,omitzero"`
	Site       *NamedReference          `json:"site,omitempty"`
	Interfaces map[Name]NativeInterface `json:"interfaces,omitempty"`
}

type ManagementSpec struct {
	Address       netip.Addr    `json:"address"`
	CredentialRef CredentialRef `json:"credentialRef,omitempty"`
}

type NamedReference struct {
	Scope Name `json:"scope,omitempty"`
	Name  Name `json:"name"`
}

type Site struct {
	Document
	Spec *SiteSpec `json:"spec"`
}

type SiteSpec struct {
	Parent *NamedReference `json:"parent,omitempty"`
}

type Link struct {
	Document
	Spec *LinkSpec `json:"spec"`
}

type LinkSpec struct {
	Endpoints []LinkEndpoint `json:"endpoints"`
}

type LinkEndpoint struct {
	Device    NamedReference `json:"device"`
	Interface Name           `json:"interface"`
}

var (
	namePattern   = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	driverPattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*(\.[a-z0-9]+(-[a-z0-9]+)*)*$`)
)

// Valid reports whether name has the syntax of a workspace or resource name.
func (name Name) Valid() bool {
	return namePattern.MatchString(string(name))
}

// ParseWorkspace decodes a JSON workspace without opening any listed sources.
func ParseWorkspace(data []byte) (Workspace, error) {
	if err := checkJSON(data); err != nil {
		return Workspace{}, err
	}
	return decodeWorkspace(data)
}

func decodeWorkspace(data []byte) (Workspace, error) {
	var workspace Workspace
	if err := decodeVersioned(data, &workspace); err != nil {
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
	if err := checkJSON(data); err != nil {
		return Device{}, err
	}
	return decodeDevice(data)
}

func decodeDevice(data []byte) (Device, error) {
	var device Device
	if err := decodeVersioned(data, &device); err != nil {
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
	if document.Kind != kind {
		return fmt.Errorf("kind must be %q", kind)
	}
	if !document.Metadata.Name.Valid() {
		return errors.New("metadata.name must contain lowercase letters or digits separated by optional hyphens")
	}
	if document.Metadata.Scope != "" {
		if kind == WorkspaceKind {
			return errors.New("metadata.scope must be omitted on a workspace")
		}
		if !document.Metadata.Scope.Valid() {
			return errors.New("metadata.scope must contain lowercase letters or digits separated by optional hyphens")
		}
	}
	return nil
}
