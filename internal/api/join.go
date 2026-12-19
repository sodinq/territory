package api

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"time"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/bootstrap"
	"github.com/sodinq/territory/internal/pki"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

// joinRequest is what a node sends to redeem a bootstrap token.
type joinRequest struct {
	Token    string            `json:"token"`
	NodeName string            `json:"nodeName"`
	Labels   map[string]string `json:"labels,omitempty"`
	Region   string            `json:"region,omitempty"`
	Zone     string            `json:"zone,omitempty"`
}

// joinResponse is the credential a node keeps.
type joinResponse struct {
	NodeName    string `json:"nodeName"`
	CACert      string `json:"caCert"`
	Certificate string `json:"certificate"`
	Key         string `json:"key"`
}

// handleJoin exchanges a bootstrap token for a client certificate, and
// registers or refreshes the Node. The token is the only authentication: the
// caller has no certificate yet, which is why this one endpoint is exempt from
// mTLS and authorisation.
func (s *Server) handleJoin(w http.ResponseWriter, r *http.Request) {
	if s.opts.PKI == nil {
		writeError(w, newError(http.StatusServiceUnavailable, "JoinDisabled", "this control plane has no cluster CA; run `trctl init` first", nil))
		return
	}
	var request joinRequest
	r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, ErrInvalid("cannot decode join request: "+err.Error()))
		return
	}
	if request.Token == "" || request.NodeName == "" {
		writeError(w, ErrInvalid("join requires token and nodeName"))
		return
	}
	if err := v1.ValidateName(request.NodeName); err != nil {
		writeError(w, ErrInvalid("nodeName: "+err.Error()))
		return
	}

	ctx := r.Context()
	tokenName, err := bootstrap.Name(request.Token)
	if err != nil {
		writeError(w, newError(http.StatusUnauthorized, reasonUnauthorized, err.Error(), nil))
		return
	}
	tokenSnapshot, err := s.opts.Resources.Get(ctx, v1.KindBootstrapToken, tokenName)
	if errors.Is(err, storage.ErrNotFound) {
		writeError(w, newError(http.StatusUnauthorized, reasonUnauthorized, "unknown bootstrap token", nil))
		return
	}
	if err != nil {
		writeError(w, err)
		return
	}
	token := tokenSnapshot.Object.(*v1.BootstrapToken)
	if err := bootstrap.Validate(token, request.Token, v1.UsageJoinAgent, s.now()); err != nil {
		writeError(w, newError(http.StatusUnauthorized, reasonUnauthorized, err.Error(), nil))
		return
	}
	if token.Spec.NodeName != "" && token.Spec.NodeName != request.NodeName {
		writeError(w, newError(http.StatusUnauthorized, reasonUnauthorized,
			fmt.Sprintf("token %q is bound to node %q", tokenName, token.Spec.NodeName), nil))
		return
	}

	organizations := []string{"system:nodes"}
	if token.Spec.Role != "" {
		if err := v1.ValidateRoleName(token.Spec.Role); err != nil {
			writeError(w, newError(http.StatusUnauthorized, reasonUnauthorized,
				fmt.Sprintf("token %q carries an invalid role: %v", tokenName, err), nil))
			return
		}
		if _, err := s.opts.Resources.Get(ctx, v1.KindRole, token.Spec.Role); err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				writeError(w, newError(http.StatusUnprocessableEntity, reasonInvalid,
					fmt.Sprintf("token %q names role %q, which does not exist; apply the Role before joining", tokenName, token.Spec.Role), nil))
				return
			}
			writeError(w, err)
			return
		}
		organizations = append(organizations, v1.RoleGroup(token.Spec.Role))
	}

	node, err := s.registerNode(ctx, request, token)
	if err != nil {
		writeError(w, err)
		return
	}

	certificate, err := s.opts.PKI.Issue(pki.IssueOptions{
		CommonName:    "system:node:" + request.NodeName,
		Organizations: organizations,
		Usage:         x509.ExtKeyUsageClientAuth,
	})
	if err != nil {
		writeError(w, newError(http.StatusInternalServerError, reasonInternal, "issue node certificate", err))
		return
	}

	token.Status.Uses++
	token.Status.UsedBy = request.NodeName
	if token.Status.UsedAt == nil {
		token.Status.UsedAt = v1.NewTimestamp(s.now())
	}
	if _, err := s.opts.Resources.UpdateStatus(ctx, token, tokenSnapshot.StatusRevision); err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusCreated, joinResponse{
		NodeName:    node.Name,
		CACert:      string(s.opts.PKI.CertPEM()),
		Certificate: string(certificate.CertPEM),
		Key:         string(certificate.KeyPEM),
	})
}

// registerNode creates or updates the Node a token redeems.
func (s *Server) registerNode(ctx context.Context, request joinRequest, token *v1.BootstrapToken) (*v1.Node, error) {
	labels := map[string]string{}
	maps.Copy(labels, token.Spec.NodeLabels)
	maps.Copy(labels, request.Labels)
	if len(labels) == 0 {
		labels = nil
	}

	existing, err := s.opts.Resources.Get(ctx, v1.KindNode, request.NodeName)
	if err != nil && !errors.Is(err, storage.ErrNotFound) {
		return nil, err
	}
	if errors.Is(err, storage.ErrNotFound) {
		node := &v1.Node{}
		node.ObjectMeta.Name = request.NodeName
		node.ObjectMeta.Labels = labels
		node.Spec.Region = firstNonEmpty(request.Region, token.Spec.NodeRegion)
		node.Spec.Zone = firstNonEmpty(request.Zone, token.Spec.NodeZone)
		node.Spec.LeaseDurationSeconds = 40
		if _, err := s.opts.Resources.Create(ctx, node); err != nil {
			return nil, err
		}
		return node, nil
	}

	node := existing.Object.(*v1.Node)
	node.ObjectMeta.Labels = labels
	node.Spec.Region = firstNonEmpty(request.Region, token.Spec.NodeRegion)
	node.Spec.Zone = firstNonEmpty(request.Zone, token.Spec.NodeZone)
	if _, err := s.opts.Resources.Update(ctx, node, existing.Revision); err != nil {
		return nil, err
	}
	return node, nil
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// now is the server clock. Leases and token expiry never trust a caller's.
func (s *Server) now() time.Time {
	if s.opts.Now != nil {
		return s.opts.Now()
	}
	return time.Now()
}

var _ = resource.ListOptions{}
