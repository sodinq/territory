package api

import (
	"context"
	"net/http"
	"strings"
)

type UserInfo struct {
	Name   string
	Groups []string
}

var Anonymous = UserInfo{Name: "system:anonymous"}

type Verb string

const (
	VerbGet    Verb = "get"
	VerbList   Verb = "list"
	VerbWatch  Verb = "watch"
	VerbCreate Verb = "create"
	VerbUpdate Verb = "update"
	VerbDelete Verb = "delete"
	// Backup and restore sit outside the read/write set: only cluster-admin
	// holds them, so operators and viewers cannot export or replace cluster
	// state.
	VerbBackup  Verb = "backup"
	VerbRestore Verb = "restore"
	// Migrate rewrites stored records to another stored API version; like
	// backup and restore it is cluster-admin only.
	VerbMigrate Verb = "migrate"
)

type Attributes struct {
	User        UserInfo
	Verb        Verb
	Kind        string
	Name        string
	Subresource string
}

type Authorizer interface {
	Authorize(ctx context.Context, attrs Attributes) error
}

// AllowAll authorises every request. It is the dev-mode default and must
// never be used on a reachable address.
type AllowAll struct{}

func (AllowAll) Authorize(context.Context, Attributes) error { return nil }

type DenyAll struct{}

func (DenyAll) Authorize(context.Context, Attributes) error {
	return ErrForbidden("this API server has no authorisation policy configured")
}

func userFromRequest(r *http.Request) UserInfo {
	if r.TLS != nil && len(r.TLS.PeerCertificates) > 0 {
		cert := r.TLS.PeerCertificates[0]
		return UserInfo{Name: cert.Subject.CommonName, Groups: cert.Subject.Organization}
	}
	return Anonymous
}

func groupMatches(groups, wanted []string) bool {
	for _, g := range groups {
		for _, w := range wanted {
			if strings.EqualFold(g, w) {
				return true
			}
		}
	}
	return false
}
