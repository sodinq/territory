package v1alpha1

type Object interface {
	GetTypeMeta() *TypeMeta
	GetObjectMeta() *ObjectMeta
	DeepCopyObject() Object
}

type ListObject interface {
	GetTypeMeta() *TypeMeta
	GetItems() []Object
	DeepCopyObject() ListObject
}

func (n *Node) GetTypeMeta() *TypeMeta { return &n.TypeMeta }

func (n *Node) GetObjectMeta() *ObjectMeta { return &n.ObjectMeta }

func (w *Workload) GetTypeMeta() *TypeMeta { return &w.TypeMeta }

func (w *Workload) GetObjectMeta() *ObjectMeta { return &w.ObjectMeta }

func (a *Allocation) GetTypeMeta() *TypeMeta { return &a.TypeMeta }

func (a *Allocation) GetObjectMeta() *ObjectMeta { return &a.ObjectMeta }

func (e *Extension) GetTypeMeta() *TypeMeta { return &e.TypeMeta }

func (e *Extension) GetObjectMeta() *ObjectMeta { return &e.ObjectMeta }

func (b *BootstrapToken) GetTypeMeta() *TypeMeta { return &b.TypeMeta }

func (b *BootstrapToken) GetObjectMeta() *ObjectMeta { return &b.ObjectMeta }

func (d *ResourceDefinition) GetTypeMeta() *TypeMeta { return &d.TypeMeta }

func (d *ResourceDefinition) GetObjectMeta() *ObjectMeta { return &d.ObjectMeta }

func (l *NodeList) GetTypeMeta() *TypeMeta { return &l.TypeMeta }

func (l *NodeList) GetItems() []Object {
	out := make([]Object, len(l.Items))
	for i := range l.Items {
		out[i] = &l.Items[i]
	}
	return out
}

func (l *WorkloadList) GetTypeMeta() *TypeMeta { return &l.TypeMeta }

func (l *WorkloadList) GetItems() []Object {
	out := make([]Object, len(l.Items))
	for i := range l.Items {
		out[i] = &l.Items[i]
	}
	return out
}

func (l *AllocationList) GetTypeMeta() *TypeMeta { return &l.TypeMeta }

func (l *AllocationList) GetItems() []Object {
	out := make([]Object, len(l.Items))
	for i := range l.Items {
		out[i] = &l.Items[i]
	}
	return out
}

func (l *ExtensionList) GetTypeMeta() *TypeMeta { return &l.TypeMeta }

func (l *ExtensionList) GetItems() []Object {
	out := make([]Object, len(l.Items))
	for i := range l.Items {
		out[i] = &l.Items[i]
	}
	return out
}

func (l *BootstrapTokenList) GetTypeMeta() *TypeMeta { return &l.TypeMeta }

func (l *BootstrapTokenList) GetItems() []Object {
	out := make([]Object, len(l.Items))
	for i := range l.Items {
		out[i] = &l.Items[i]
	}
	return out
}

func (l *ResourceDefinitionList) GetTypeMeta() *TypeMeta { return &l.TypeMeta }

func (l *ResourceDefinitionList) GetItems() []Object {
	out := make([]Object, len(l.Items))
	for i := range l.Items {
		out[i] = &l.Items[i]
	}
	return out
}
