package api

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

// RBACAuthorizer grants or denies by role. Built-in roles are attached to
// certificate groups when a certificate is issued; user-defined Roles are
// looked up from storage on every decision so a Role update takes effect
// without a server restart.
type RBACAuthorizer struct {
	resources *resource.Client
}

// Role names carried as certificate organizations.
const (
	GroupClusterAdmin = "system:masters"
	GroupOperator     = "territory:operators"
	GroupViewer       = "territory:viewers"
	GroupNodes        = "system:nodes"
)

// NewRBACAuthorizer returns the built-in role model without stored Roles.
func NewRBACAuthorizer() *RBACAuthorizer { return &RBACAuthorizer{} }

// NewRBACAuthorizerWithResources consults stored Role objects named by
// `territory:role:<name>` organizations on the caller's certificate.
func NewRBACAuthorizerWithResources(resources *resource.Client) *RBACAuthorizer {
	return &RBACAuthorizer{resources: resources}
}

func (a *RBACAuthorizer) Authorize(ctx context.Context, attrs Attributes) error {
	roles, custom := rolesOf(attrs.User)
	if len(roles) == 0 && len(custom) == 0 {
		return ErrForbidden(fmt.Sprintf("%q has no role in this cluster", attrs.User.Name))
	}
	for _, role := range roles {
		if role.allows(attrs) {
			return nil
		}
	}
	// Audit records are cluster-admin only: a custom Role cannot read them
	// even if it names the AuditRecord kind.
	if attrs.Kind != v1.KindAuditRecord {
		for _, name := range custom {
			allowed, err := a.customRoleAllows(ctx, name, attrs)
			if err != nil {
				return ErrForbidden(fmt.Sprintf("cannot load role %q: %v", name, err))
			}
			if allowed {
				return nil
			}
		}
	}
	return ErrForbidden(fmt.Sprintf("%q may not %s %s %s", attrs.User.Name, attrs.Verb, attrs.Kind, attrs.Name))
}

func (a *RBACAuthorizer) customRoleAllows(ctx context.Context, name string, attrs Attributes) (bool, error) {
	if a.resources == nil {
		return false, nil
	}
	snapshot, err := a.resources.Get(ctx, v1.KindRole, name)
	if errors.Is(err, storage.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	role, ok := snapshot.Object.(*v1.Role)
	if !ok {
		return false, nil
	}
	for _, rule := range role.Spec.Rules {
		if roleRuleAllows(rule, attrs) {
			return true, nil
		}
	}
	return false, nil
}

func roleRuleAllows(rule v1.RoleRule, attrs Attributes) bool {
	verb := string(attrs.Verb)
	if !slices.Contains(rule.Verbs, verb) && !slices.Contains(rule.Verbs, "*") {
		return false
	}
	if !slices.Contains(rule.Kinds, attrs.Kind) && !slices.Contains(rule.Kinds, "*") {
		return false
	}
	if len(rule.Names) == 0 {
		return true
	}
	if attrs.Name == "" {
		return false
	}
	for _, pattern := range rule.Names {
		if matched, err := path.Match(pattern, attrs.Name); err == nil && matched {
			return true
		}
	}
	return false
}

type role string

const (
	roleClusterAdmin role = "cluster-admin"
	roleOperator     role = "operator"
	roleViewer       role = "viewer"
	roleAgent        role = "agent"
)

func rolesOf(user UserInfo) (builtin []role, custom []string) {
	for _, group := range user.Groups {
		switch group {
		case GroupClusterAdmin:
			builtin = append(builtin, roleClusterAdmin)
		case GroupOperator:
			builtin = append(builtin, roleOperator)
		case GroupViewer:
			builtin = append(builtin, roleViewer)
		case GroupNodes:
			builtin = append(builtin, roleAgent)
		default:
			if name, ok := strings.CutPrefix(group, v1.RoleGroupPrefix); ok && v1.ValidateRoleName(name) == nil {
				custom = append(custom, name)
			}
		}
	}
	return builtin, custom
}

func (r role) allows(attrs Attributes) bool {
	switch r {
	case roleClusterAdmin:
		return true
	case roleViewer:
		if attrs.Kind == v1.KindAuditRecord {
			return false
		}
		return attrs.Verb == VerbGet || attrs.Verb == VerbList || attrs.Verb == VerbWatch
	case roleOperator:
		if attrs.Kind == v1.KindAuditRecord {
			return false
		}
		if attrs.Verb == VerbGet || attrs.Verb == VerbList || attrs.Verb == VerbWatch {
			return true
		}
		// Credentials are cluster-admin work: an operator runs servers, it
		// does not enrol machines.
		switch attrs.Kind {
		case v1.KindWorkload, v1.KindAllocation, v1.KindNode:
			return true
		}
		return false
	case roleAgent:
		return agentAllows(attrs)
	default:
		return false
	}
}

// agentAllows scopes a node agent to its own node and its own allocations.
func agentAllows(attrs Attributes) bool {
	identity := strings.TrimPrefix(attrs.User.Name, "system:node:")
	if identity == attrs.User.Name || identity == "" {
		return false
	}
	switch attrs.Kind {
	case v1.KindNode:
		if attrs.Name != identity {
			return false
		}
		return attrs.Subresource == "" && (attrs.Verb == VerbGet) ||
			attrs.Subresource == "status" && attrs.Verb == VerbUpdate
	case v1.KindExtension:
		// A node reads the Extension list to know which runtime packages the
		// control plane expects, and downloads their packages.
		if attrs.Subresource == "package" {
			return attrs.Verb == VerbGet
		}
		return attrs.Verb == VerbGet || attrs.Verb == VerbList || attrs.Verb == VerbWatch
	}
	// Allocations reach an agent through the gRPC session, which filters by
	// node. Over HTTP an agent may only read itself: a list cannot be
	// filtered by owner here, and an unfiltered one leaks other nodes.
	return false
}
