package driver

import (
	"fmt"
	"strings"

	"github.com/xmahdi1/netstate/internal/intent"
)

type Platform string
type OSRelease string
type Transport string
type Operation string
type EvidenceKind string

const (
	TransportOffline   Transport = "offline"
	FeatureInterface   Feature   = "interface"
	FeatureVLAN        Feature   = "segment.vlan"
	FeatureRouting     Feature   = "routing-instance"
	FeatureStaticRoute Feature   = "static-route"

	OperationRender   Operation = "render"
	OperationDiscover Operation = "discover"
	OperationPlan     Operation = "plan"
	OperationApply    Operation = "apply"
	OperationVerify   Operation = "verify"
	OperationRecover  Operation = "recover"

	EvidenceFixture EvidenceKind = "fixture"
	EvidenceLab     EvidenceKind = "lab"
)

type CapabilityRequest struct {
	Platform  Platform              `json:"platform"`
	OSRelease OSRelease             `json:"osRelease"`
	Feature   Feature               `json:"feature"`
	Transport Transport             `json:"transport"`
	Operation Operation             `json:"operation"`
	Mode      intent.ManagementMode `json:"mode"`
}

type Capability struct {
	CapabilityRequest
	Evidence    EvidenceKind `json:"evidence"`
	EvidenceRef string       `json:"evidenceRef"`
}

type Profile struct {
	Platform  Platform  `json:"platform"`
	OSRelease OSRelease `json:"osRelease"`
	Transport Transport `json:"transport"`
}

func (request CapabilityRequest) validate() error {
	if request.Platform == "" || request.OSRelease == "" || request.Feature == "" || request.Transport == "" {
		return fmt.Errorf("%w: capability requires platform, OS release, feature, and transport", ErrUnsupportedFeature)
	}
	if request.Mode != intent.ModeScoped && request.Mode != intent.ModeAuthoritative {
		return fmt.Errorf("%w: capability requires a management mode", ErrUnsupportedFeature)
	}
	switch request.Operation {
	case OperationRender:
		if request.Transport != TransportOffline {
			return fmt.Errorf("%w: rendering requires the offline transport", ErrUnsupportedFeature)
		}
	case OperationPlan:
	case OperationDiscover, OperationApply, OperationVerify, OperationRecover:
		if request.Transport == TransportOffline {
			return fmt.Errorf("%w: %q requires a live transport", ErrUnsupportedFeature, request.Operation)
		}
	default:
		return fmt.Errorf("%w: unknown operation %q", ErrUnsupportedFeature, request.Operation)
	}
	return nil
}

func (entry Capability) validateEvidence() error {
	fixtureRender := entry.Evidence == EvidenceFixture && entry.Operation == OperationRender && entry.Transport == TransportOffline
	if strings.TrimSpace(entry.EvidenceRef) == "" || (entry.Evidence != EvidenceLab && !fixtureRender) {
		return fmt.Errorf("%w: %q has no matching evidence for %s", ErrUnverifiedCapability, entry.Feature, entry.Operation)
	}
	return nil
}

// Require checks the exact capability tuple. Render summaries are informational.
func (capabilities Capabilities) Require(request CapabilityRequest) error {
	if err := request.validate(); err != nil {
		return err
	}
	var match *Capability
	for i := range capabilities.Entries {
		entry := &capabilities.Entries[i]
		if entry.CapabilityRequest != request {
			continue
		}
		if match != nil {
			return fmt.Errorf("%w: more than one declaration for %q", ErrAmbiguousCapability, request.Feature)
		}
		match = entry
	}
	if match == nil {
		return fmt.Errorf("%w: no %s capability for %q on %s %s over %s in %s mode", ErrUnsupportedFeature,
			request.Operation, request.Feature, request.Platform, request.OSRelease, request.Transport, request.Mode)
	}
	return match.validateEvidence()
}
