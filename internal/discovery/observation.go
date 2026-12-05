package discovery

import (
	"bytes"
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
)

type fieldKey struct {
	resource intent.ResourceID
	name     intent.ManagedField
}

func scopeFields(device intent.ResourceID, scopes []intent.ManagedResourceFields) (map[fieldKey]struct{}, error) {
	if len(scopes) == 0 {
		return nil, ErrDenied
	}
	fields := make(map[fieldKey]struct{})
	for _, scope := range scopes {
		resource := scope.Resource
		if scope.Device != device || resource.Workspace != device.Workspace || resource.Kind == "" ||
			resource.Kind == intent.WorkspaceKind || !resource.Name.Valid() ||
			(resource.Scope != "" && !resource.Scope.Valid()) || len(scope.Fields) == 0 {
			return nil, ErrDenied
		}
		for _, field := range scope.Fields {
			key := fieldKey{resource, field}
			if _, duplicate := fields[key]; duplicate || strings.TrimSpace(string(field)) == "" {
				return nil, ErrDenied
			}
			fields[key] = struct{}{}
		}
	}
	return fields, nil
}

func completeObservation(target driver.Target, fingerprint string, wanted map[fieldKey]struct{}, observed driver.Observation) (driver.Observation, error) {
	if observed.Device != (intent.ResourceID{}) && observed.Device != target.Device ||
		observed.Fingerprint != "" && observed.Fingerprint != fingerprint {
		return driver.Observation{}, ErrIdentityMismatch
	}
	byKey := make(map[fieldKey]driver.ObservedField, len(observed.Fields))
	for _, field := range observed.Fields {
		key := fieldKey{field.Resource, field.Field}
		if _, requested := wanted[key]; !requested {
			return driver.Observation{}, ErrInvalidObservation
		}
		if _, duplicate := byKey[key]; duplicate || !validField(field) {
			return driver.Observation{}, ErrInvalidObservation
		}
		field.Value = bytes.Clone(field.Value)
		byKey[key] = field
	}
	result := driver.Observation{
		Device:      target.Device,
		Fingerprint: fingerprint,
		ObservedAt:  time.Now().UTC(),
		Capability:  target.Capability,
		Complete:    true,
		Fields:      make([]driver.ObservedField, 0, len(wanted)),
	}
	for key := range wanted {
		field, found := byKey[key]
		if !found {
			field = driver.ObservedField{Resource: key.resource, Field: key.name, State: intent.ObservationUnknown}
		}
		if field.State == intent.ObservationUnknown {
			result.Complete = false
		}
		result.Fields = append(result.Fields, field)
	}
	slices.SortFunc(result.Fields, func(a, b driver.ObservedField) int {
		return cmp.Or(cmp.Compare(a.Resource.Kind, b.Resource.Kind), cmp.Compare(a.Resource.Scope, b.Resource.Scope),
			cmp.Compare(a.Resource.Name, b.Resource.Name), cmp.Compare(a.Field, b.Field))
	})
	return result, nil
}

func validField(field driver.ObservedField) bool {
	switch field.State {
	case intent.ObservationPresent:
		return json.Valid(field.Value)
	case intent.ObservationUnknown, intent.ObservationAbsent:
		return len(field.Value) == 0
	default:
		return false
	}
}
