package intent

import (
	"cmp"
	"fmt"
	"net/netip"
	"slices"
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
	APIVersion APIVersion        `json:"apiVersion"`
	ID         ResourceID        `json:"id"`
	Devices    []CanonicalDevice `json:"devices"`
}

type CanonicalDevice struct {
	ID                ResourceID `json:"id"`
	Driver            DriverRef  `json:"driver"`
	ManagementAddress netip.Addr `json:"managementAddress,omitzero"`
}

// ObservationState separates missing evidence from evidence that a resource is absent.
type ObservationState uint8

const (
	ObservationUnknown ObservationState = iota
	ObservationAbsent
	ObservationPresent
)

// LoadCanonicalWorkspace loads and normalizes desired state without consulting devices.
func LoadCanonicalWorkspace(filename string) (CanonicalWorkspace, error) {
	loaded, err := LoadWorkspace(filename)
	if err != nil {
		return CanonicalWorkspace{}, err
	}
	workspaceName := loaded.Workspace.Metadata.Name
	result := CanonicalWorkspace{
		APIVersion: loaded.Workspace.APIVersion,
		ID:         ResourceID{Workspace: workspaceName, ResourceRef: ResourceRef{Kind: WorkspaceKind, Name: workspaceName}},
		Devices:    make([]CanonicalDevice, 0, len(loaded.Devices)),
	}
	for _, device := range loaded.Devices {
		ref := ResourceRef{Kind: DeviceKind, Scope: device.Metadata.Scope, Name: device.Metadata.Name}
		result.Devices = append(result.Devices, CanonicalDevice{
			ID:                ResourceID{Workspace: workspaceName, ResourceRef: ref},
			Driver:            device.Spec.Driver,
			ManagementAddress: device.Spec.Management.Address.Unmap(),
		})
	}
	slices.SortFunc(result.Devices, func(a, b CanonicalDevice) int {
		return cmp.Or(cmp.Compare(a.ID.Scope, b.ID.Scope), cmp.Compare(a.ID.Name, b.ID.Name))
	})
	for i := 1; i < len(result.Devices); i++ {
		id := result.Devices[i].ID
		if id == result.Devices[i-1].ID {
			return CanonicalWorkspace{}, fmt.Errorf("%s: duplicate device %q in workspace %q, scope %q", filename, id.Name, id.Workspace, id.Scope)
		}
	}
	return result, nil
}
