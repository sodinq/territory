package resource

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/storage"
)

// GetLease reads a node's heartbeat document.
func (c *Client) GetLease(ctx context.Context, nodeName string) (*v1alpha1.Lease, int64, error) {
	node, err := c.nodeKind()
	if err != nil {
		return nil, 0, err
	}
	record, err := c.store.Get(ctx, c.ref(node, nodeName, storage.SectionLease))
	if err != nil {
		return nil, 0, err
	}
	lease := &v1alpha1.Lease{}
	if err := json.Unmarshal(record.Data, lease); err != nil {
		return nil, 0, fmt.Errorf("resource: decode lease of %s: %w", nodeName, err)
	}
	return lease, record.Revision, nil
}

// PutLease writes a node's heartbeat. It touches only the lease document, so a
// renewal never contends with the controller writing the node's status.
func (c *Client) PutLease(ctx context.Context, nodeName string, lease *v1alpha1.Lease) (int64, error) {
	node, err := c.nodeKind()
	if err != nil {
		return 0, err
	}
	data, err := json.Marshal(lease)
	if err != nil {
		return 0, fmt.Errorf("resource: encode lease of %s: %w", nodeName, err)
	}
	record, err := c.store.Put(ctx, c.ref(node, nodeName, storage.SectionLease), data, storage.PutOptions{})
	if err != nil {
		return 0, err
	}
	return record.Revision, nil
}

// deleteLease removes a node's lease, ignoring one that was never written.
func (c *Client) deleteLease(ctx context.Context, nodeName string) error {
	node, err := c.nodeKind()
	if err != nil {
		return err
	}
	err = c.store.Delete(ctx, c.ref(node, nodeName, storage.SectionLease), storage.DeleteOptions{})
	if err != nil && !errors.Is(err, storage.ErrNotFound) {
		return err
	}
	return nil
}
