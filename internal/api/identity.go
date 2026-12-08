// Package api enforces request boundaries for the NetState REST API.
package api

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
)

const maxTokens = 256

var (
	ErrInvalidIdentity = errors.New("invalid API identity configuration")
	identityName       = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
	workspaceID        = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	tokenEncoding      = base64.RawURLEncoding.Strict()
)

type Permission string

const (
	ServerRead      Permission = "server:read"
	WorkspaceCreate Permission = "workspace:create"
	WorkspaceRead   Permission = "workspace:read"
	WorkspaceWrite  Permission = "workspace:write"
	WorkspaceAdopt  Permission = "workspace:adopt"
	DeviceDiscover  Permission = "device:discover"
	PlanCreate      Permission = "plan:create"
	PlanApprove     Permission = "plan:approve"
	PlanApply       Permission = "plan:apply"
	RunVerify       Permission = "run:verify"
	RunRecover      Permission = "run:recover"
	JobCancel       Permission = "job:cancel"
	AuditRead       Permission = "audit:read"
)

type Role string

const (
	Viewer   Role = "viewer"
	Planner  Role = "planner"
	Approver Role = "approver"
	Operator Role = "operator"
	Admin    Role = "admin"
)

var rolePermissions = map[Role][]Permission{
	Viewer:   {WorkspaceRead},
	Planner:  {WorkspaceRead, DeviceDiscover, PlanCreate},
	Approver: {WorkspaceRead, PlanApprove},
	Operator: {WorkspaceRead, DeviceDiscover, PlanApply, RunVerify, RunRecover, JobCancel},
	Admin:    {WorkspaceRead, WorkspaceWrite, WorkspaceAdopt, DeviceDiscover, PlanCreate, PlanApprove, PlanApply, RunVerify, RunRecover, JobCancel, AuditRead},
}

type permissions map[Permission]bool

// IdentityConfig is trusted server configuration. TokenDigests contain lowercase
// SHA-256 digests of the original 32 random token bytes. More than one digest
// can be configured temporarily during rotation.
type IdentityConfig struct {
	ID           string            `json:"id"`
	TokenDigests []string          `json:"tokenDigests"`
	Global       []Permission      `json:"global"`
	Workspaces   map[string][]Role `json:"workspaces"`
}

// Principal is a verified identity and its immutable permission grants.
type Principal struct {
	id         string
	global     permissions
	workspaces map[string]permissions
}

func (p Principal) ID() string { return p.id }

func (p Principal) Allows(permission Permission, workspace string) bool {
	if workspace == "" {
		return p.global[permission]
	}
	return p.workspaces[workspace][permission]
}

// WorkspaceIDs returns the visible workspace IDs in the contract's list order.
func (p Principal) WorkspaceIDs() []string {
	ids := make([]string, 0, len(p.workspaces))
	for id := range p.workspaces {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

type credential struct {
	digest    [sha256.Size]byte
	principal Principal
}

// Authorizer is built from trusted identity configuration at startup.
type Authorizer struct {
	credentials []credential
	logger      *slog.Logger
}

func NewAuthorizer(identities []IdentityConfig) (*Authorizer, error) {
	if len(identities) == 0 || len(identities) > maxTokens {
		return nil, ErrInvalidIdentity
	}
	authorizer := &Authorizer{}
	ids := make(map[string]bool)
	digests := make(map[[sha256.Size]byte]bool)
	for _, identity := range identities {
		if ids[identity.ID] || len(identity.TokenDigests) == 0 || len(identity.TokenDigests) > maxTokens-len(authorizer.credentials) {
			return nil, ErrInvalidIdentity
		}
		principal, err := buildPrincipal(identity)
		if err != nil {
			return nil, err
		}
		ids[identity.ID] = true
		for _, raw := range identity.TokenDigests {
			var digest [sha256.Size]byte
			if len(raw) != hex.EncodedLen(len(digest)) || raw != strings.ToLower(raw) {
				return nil, ErrInvalidIdentity
			}
			if _, err := hex.Decode(digest[:], []byte(raw)); err != nil || digest == [sha256.Size]byte{} || digests[digest] {
				return nil, ErrInvalidIdentity
			}
			digests[digest] = true
			authorizer.credentials = append(authorizer.credentials, credential{digest: digest, principal: principal})
		}
	}
	return authorizer, nil
}

func buildPrincipal(identity IdentityConfig) (Principal, error) {
	result := Principal{
		id: identity.ID, global: make(permissions), workspaces: make(map[string]permissions, len(identity.Workspaces)),
	}
	if !identityName.MatchString(identity.ID) {
		return Principal{}, ErrInvalidIdentity
	}
	for _, permission := range identity.Global {
		if !isGlobal(permission) {
			return Principal{}, ErrInvalidIdentity
		}
		result.global[permission] = true
	}
	for workspace, roles := range identity.Workspaces {
		if !validWorkspaceID(workspace) || len(roles) == 0 {
			return Principal{}, ErrInvalidIdentity
		}
		grants := make(permissions)
		for _, role := range roles {
			allowed, known := rolePermissions[role]
			if !known {
				return Principal{}, ErrInvalidIdentity
			}
			for _, permission := range allowed {
				grants[permission] = true
			}
		}
		result.workspaces[workspace] = grants
	}
	return result, nil
}

func isGlobal(permission Permission) bool {
	return permission == ServerRead || permission == WorkspaceCreate
}

func validWorkspaceID(id string) bool {
	return workspaceID.MatchString(id) && id != "00000000-0000-0000-0000-000000000000"
}

func (a *Authorizer) authenticate(header http.Header) (Principal, bool) {
	values := header.Values("Authorization")
	if len(values) != 1 {
		return Principal{}, false
	}
	scheme, token, ok := strings.Cut(values[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return Principal{}, false
	}
	token = strings.TrimLeft(token, " ")
	var secret [32]byte
	if len(token) != tokenEncoding.EncodedLen(len(secret)) {
		return Principal{}, false
	}
	if n, err := tokenEncoding.Decode(secret[:], []byte(token)); err != nil || n != len(secret) {
		clear(secret[:])
		return Principal{}, false
	}
	sum := sha256.Sum256(secret[:])
	clear(secret[:])
	matched := -1
	for i, entry := range a.credentials {
		matched = subtle.ConstantTimeSelect(subtle.ConstantTimeCompare(sum[:], entry.digest[:]), i, matched)
	}
	if matched < 0 {
		return Principal{}, false
	}
	return a.credentials[matched].principal, true
}
