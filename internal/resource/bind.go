package resource

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/registry"
	"github.com/sodinq/territory/internal/storage"
)

// BindRequest is one object in an atomic batch create.
type BindRequest struct {
	Object v1alpha1.Object
}

// CreateAll creates every object in the batch or none of them. Identical to
// Create per object (identity, validation, generation), but one storage
// transaction, so a replica set never exists half written.
func (c *Client) CreateAll(ctx context.Context, requests []BindRequest) error {
	if len(requests) == 0 {
		return nil
	}
	puts := make([]storage.TxnPut, 0, len(requests))
	for _, request := range requests {
		obj := request.Object
		info, data, err := c.prepareNew(obj)
		if err != nil {
			return err
		}
		puts = append(puts, storage.TxnPut{
			Ref:  c.ref(info, obj.GetObjectMeta().Name, storage.SectionObject),
			Data: data,
		})
	}
	records, err := c.store.CreateAll(ctx, puts)
	if err != nil {
		return err
	}
	for i, record := range records {
		requests[i].Object.GetObjectMeta().ResourceVersion = record.Revision
	}
	return nil
}

// prepareNew validates a new object and assigns its identity, returning the
// kind and the document to store.
func (c *Client) prepareNew(obj v1alpha1.Object) (registry.Kind, []byte, error) {
	info, err := c.kindOf(obj)
	if err != nil {
		return registry.Kind{}, nil, err
	}
	if err := c.validate(info, obj); err != nil {
		return registry.Kind{}, nil, err
	}
	meta := obj.GetObjectMeta()
	if err := v1alpha1.ValidateObjectMeta(meta); err != nil {
		return registry.Kind{}, nil, invalid(err)
	}
	meta.UID = c.newUID()
	meta.CreationTimestamp = v1alpha1.NewTimestamp(c.now())
	meta.DeletionTimestamp = nil
	meta.Generation = 1
	obj.GetTypeMeta().APIVersion = info.GroupVersion()
	obj.GetTypeMeta().Kind = info.Kind

	if carrier, ok := v1alpha1.AsStatusCarrier(obj); ok {
		if err := carrier.SetStatusJSON(nil); err != nil {
			return registry.Kind{}, nil, err
		}
	}
	data, err := json.Marshal(obj)
	if err != nil {
		return registry.Kind{}, nil, fmt.Errorf("resource: marshal %s/%s: %w", info.Kind, meta.Name, err)
	}
	return info, data, nil
}
