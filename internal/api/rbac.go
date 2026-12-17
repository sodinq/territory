package api

import (
	"context"
	"fmt"
	"strings"

	"github.com/sodinq/territory/api/v1alpha1"
)

// RBACAuthorizer grants or denies by role. Roles are attached to certificate
// groups when a certificate is issued, so a role cannot be self-assigned.
type RBACAuthorizer struct{}

// Role names carried as certificate organizations.
const (
	GroupClusterAdmin = "system:masters"
	GroupOperator     = "territory:operators"
	GroupViewer       = "territory:viewers"
	GroupNodes        = "system:nodes"
)

// NewRBACAuthorizer returns the built-in role model.
func NewRBACAuthorizer() *RBACAuthorizer { return &RBACAuthorizer{} }

func (a *RBACAuthorizer) Authorize(_ context.Context, attrs Attributes) error {
	roles := rolesOf(attrs.User)
	if len(roles) == 0 {
		return ErrForbidden(fmt.Sprintf("%q has no role in this cluster", attrs.User.Name))
	}
	for _, role := range roles {
		if role.allows(attrs) {
			return nil
		}
	}
	return ErrForbidden(fmt.Sprintf("%q may not %s %s %s", attrs.User.Name, attrs.Verb, attrs.Kind, attrs.Name))
}

type role string

const (
	roleClusterAdmin role = "cluster-admin"
	roleOperator     role = "operator"
	roleViewer       role = "viewer"
	roleAgent        role = "agent"
)

func rolesOf(user UserInfo) []role {
	var roles []role
	for _, group := range user.Groups {
		switch group {
		case GroupClusterAdmin:
			roles = append(roles, roleClusterAdmin)
		case GroupOperator:
			roles = append(roles, roleOperator)
		case GroupViewer:
			roles = append(roles, roleViewer)
		case GroupNodes:
			roles = append(roles, roleAgent)
		}
	}
	return roles
}

func (r role) allows(attrs Attributes) bool {
	switch r {
	case roleClusterAdmin:
		return true
	case roleViewer:
		return attrs.Verb == VerbGet || attrs.Verb == VerbList || attrs.Verb == VerbWatch
	case roleOperator:
		if attrs.Verb == VerbGet || attrs.Verb == VerbList || attrs.Verb == VerbWatch {
			return true
		}
		// Credentials are cluster-admin work: an operator runs servers, it
		// does not enrol machines.
		switch attrs.Kind {
		case v1alpha1.KindWorkload, v1alpha1.KindAllocation, v1alpha1.KindNode:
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
	case v1alpha1.KindNode:
		if attrs.Name != identity {
			return false
		}
		return attrs.Subresource == "" && (attrs.Verb == VerbGet) ||
			attrs.Subresource == "status" && attrs.Verb == VerbUpdate
	case v1alpha1.KindExtension:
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
