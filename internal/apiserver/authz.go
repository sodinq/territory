package apiserver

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

// DenyAll rejects every request. It is the safe default when no
// authorisation policy has been configured.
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
