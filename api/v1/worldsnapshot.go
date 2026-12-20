package v1

const (
	AnnotationRestoreSnapshot = "io.github.sodinq.territory/restore-snapshot"
	AnnotationRestoreOrdinal  = "io.github.sodinq.territory/restore-ordinal"
)

// WorldSnapshot archives one allocation's world; bytes live in the control-plane store.
type WorldSnapshot struct {
	TypeMeta   `json:",inline"`
	ObjectMeta `json:"metadata"`
	Spec       WorldSnapshotSpec `json:"spec"`
}

type WorldSnapshotList struct {
	TypeMeta `json:",inline"`
	Items    []WorldSnapshot `json:"items"`
}

type WorldSnapshotSpec struct {
	WorkloadName string `json:"workloadName"`
	Ordinal      int32  `json:"ordinal"`
	SHA256       string `json:"sha256"`
	SizeBytes    int64  `json:"sizeBytes"`
	Format       string `json:"format,omitempty"`
	SourceNode   string `json:"sourceNode,omitempty"`
	Runtime      string `json:"runtime,omitempty"`
	Reason       string `json:"reason,omitempty"`
}

func (s *WorldSnapshot) GetTypeMeta() *TypeMeta { return &s.TypeMeta }

func (s *WorldSnapshot) GetObjectMeta() *ObjectMeta { return &s.ObjectMeta }

func (s *WorldSnapshot) DeepCopy() *WorldSnapshot {
	if s == nil {
		return nil
	}
	out := *s
	out.ObjectMeta = *s.ObjectMeta.DeepCopy()
	return &out
}

func (s *WorldSnapshot) DeepCopyObject() Object { return s.DeepCopy() }

func (s *WorldSnapshotList) DeepCopy() *WorldSnapshotList {
	if s == nil {
		return nil
	}
	out := &WorldSnapshotList{TypeMeta: s.TypeMeta}
	if s.Items != nil {
		out.Items = make([]WorldSnapshot, len(s.Items))
		for i := range s.Items {
			out.Items[i] = *s.Items[i].DeepCopy()
		}
	}
	return out
}

func (s *WorldSnapshotList) DeepCopyObject() ListObject { return s.DeepCopy() }

func (s *WorldSnapshotList) GetTypeMeta() *TypeMeta { return &s.TypeMeta }

func (s *WorldSnapshotList) GetItems() []Object {
	out := make([]Object, len(s.Items))
	for i := range s.Items {
		out[i] = &s.Items[i]
	}
	return out
}
