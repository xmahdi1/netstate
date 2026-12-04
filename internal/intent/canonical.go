package intent

import (
	"cmp"
	"fmt"
	"net/netip"
)

// ResourceRef identifies a resource relative to a workspace.
type ResourceRef struct {
	Kind  Kind `json:"kind"`
	Scope Name `json:"scope,omitempty"`
	Name  Name `json:"name"`
}

type ResourceID struct {
	Workspace Name `json:"workspace"`
	ResourceRef
}

type CanonicalWorkspace struct {
	APIVersion       APIVersion                 `json:"apiVersion"`
	ID               ResourceID                 `json:"id"`
	Devices          []CanonicalDevice          `json:"devices"`
	Sites            []CanonicalSite            `json:"sites,omitempty"`
	Links            []CanonicalLink            `json:"links,omitempty"`
	Interfaces       []CanonicalInterface       `json:"interfaces,omitempty"`
	Segments         []CanonicalSegment         `json:"segments,omitempty"`
	RoutingInstances []CanonicalRoutingInstance `json:"routingInstances,omitempty"`
	StaticRoutes     []CanonicalStaticRoute     `json:"staticRoutes,omitempty"`
	Management       CanonicalManagement        `json:"management"`
	Extensions       []CanonicalExtension       `json:"extensions,omitempty"`
}

type CanonicalDevice struct {
	ID                ResourceID         `json:"id"`
	Driver            DriverRef          `json:"driver"`
	ManagementAddress netip.Addr         `json:"managementAddress,omitzero"`
	CredentialRef     CredentialRef      `json:"credentialRef,omitempty"`
	Site              *ResourceID        `json:"site,omitempty"`
	Interfaces        []InterfaceBinding `json:"interfaces,omitempty"`
}

type InterfaceBinding struct {
	Name   Name            `json:"name"`
	Native NativeInterface `json:"native"`
}

type CanonicalSite struct {
	ID     ResourceID  `json:"id"`
	Parent *ResourceID `json:"parent,omitempty"`
}

type CanonicalLink struct {
	ID        ResourceID           `json:"id"`
	Endpoints [2]CanonicalEndpoint `json:"endpoints"`
}

type CanonicalEndpoint struct {
	Device    ResourceID       `json:"device"`
	Interface InterfaceBinding `json:"interface"`
}

// ObservationState separates missing evidence from evidence that a resource is absent.
type ObservationState uint8

const (
	ObservationUnknown ObservationState = iota
	ObservationAbsent
	ObservationPresent
)

// LoadCanonicalWorkspace loads and normalizes desired state without consulting devices.
func LoadCanonicalWorkspace(filename string, schemas ...ExtensionSchema) (CanonicalWorkspace, error) {
	loaded, err := LoadWorkspace(filename)
	if err != nil {
		return CanonicalWorkspace{}, err
	}
	return loaded.Canonicalize(schemas...)
}

// Canonicalize validates and normalizes a previously loaded workspace.
func (loaded LoadedWorkspace) Canonicalize(schemas ...ExtensionSchema) (CanonicalWorkspace, error) {
	filename := loaded.filename
	if loaded.Workspace.Spec == nil {
		return CanonicalWorkspace{}, &InputError{File: filename, Path: "/spec", Err: fmt.Errorf("workspace spec is required")}
	}
	workspaceName := loaded.Workspace.Metadata.Name
	sites, siteParents, err := canonicalSites(workspaceName, loaded.Sites)
	if err != nil {
		return CanonicalWorkspace{}, &InputError{File: filename, Path: "/sites", Err: err}
	}
	devices, knownDevices, err := canonicalDevices(workspaceName, loaded.Devices, siteParents)
	if err != nil {
		return CanonicalWorkspace{}, &InputError{File: filename, Path: "/devices", Err: err}
	}
	links, err := canonicalLinks(workspaceName, loaded.Links, knownDevices)
	if err != nil {
		return CanonicalWorkspace{}, &InputError{File: filename, Path: "/links", Err: err}
	}
	segments, knownSegments, err := canonicalSegments(workspaceName, loaded.segments, knownDevices)
	if err != nil {
		return CanonicalWorkspace{}, &InputError{File: filename, Path: "/segments", Err: err}
	}
	instances, knownInstances, err := canonicalRoutingInstances(workspaceName, loaded.instances, knownDevices)
	if err != nil {
		return CanonicalWorkspace{}, &InputError{File: filename, Path: "/routingInstances", Err: err}
	}
	network := networkResources{segments: knownSegments, instances: knownInstances}
	interfaces, err := composeInterfaces(filename, workspaceName, loaded.Workspace.Spec.Defaults.Interfaces, loaded.profiles, knownDevices, network)
	if err != nil {
		return CanonicalWorkspace{}, &InputError{Path: "/interfaces", Err: err}
	}
	if err := validateDeviceVLANs(interfaces, knownSegments); err != nil {
		return CanonicalWorkspace{}, &InputError{File: filename, Path: "/interfaces", Err: err}
	}
	routes, err := canonicalStaticRoutes(workspaceName, loaded.routes, knownDevices, interfaces, network)
	if err != nil {
		return CanonicalWorkspace{}, &InputError{File: filename, Path: "/staticRoutes", Err: err}
	}
	management, err := canonicalManagement(workspaceName, loaded.Workspace.Spec.Management, knownDevices, knownSegments, routes)
	if err != nil {
		return CanonicalWorkspace{}, &InputError{File: filename, Path: "/spec/management", Err: fmt.Errorf("spec.management: %w", err)}
	}
	extensions, err := canonicalExtensions(workspaceName, loaded.extensions, knownDevices, schemas)
	if err != nil {
		return CanonicalWorkspace{}, &InputError{File: filename, Path: "/extensions", Err: err}
	}
	return CanonicalWorkspace{
		APIVersion:       loaded.Workspace.APIVersion,
		ID:               documentID(workspaceName, loaded.Workspace.Document),
		Devices:          devices,
		Sites:            sites,
		Links:            links,
		Interfaces:       interfaces,
		Segments:         segments,
		RoutingInstances: instances,
		StaticRoutes:     routes,
		Management:       management,
		Extensions:       extensions,
	}, nil
}

func documentID(workspace Name, document Document) ResourceID {
	return ResourceID{
		Workspace: workspace,
		ResourceRef: ResourceRef{
			Kind:  document.Kind,
			Scope: document.Metadata.Scope,
			Name:  document.Metadata.Name,
		},
	}
}

func (ref NamedReference) resourceID(workspace Name, kind Kind) (ResourceID, error) {
	if !namePattern.MatchString(string(ref.Name)) || (ref.Scope != "" && !namePattern.MatchString(string(ref.Scope))) {
		return ResourceID{}, fmt.Errorf("expected an explicit %s name and an optional scope", kind)
	}
	return ResourceID{Workspace: workspace, ResourceRef: ResourceRef{Kind: kind, Name: ref.Name, Scope: ref.Scope}}, nil
}

// compareScopeAndName orders resources of the same kind in one workspace.
func compareScopeAndName(a, b ResourceID) int {
	return cmp.Or(cmp.Compare(a.Scope, b.Scope), cmp.Compare(a.Name, b.Name))
}
