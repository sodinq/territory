package v1

// AuditRecord is one append-only record of a mutating operation: an API
// request or an agent-driven allocation change. Records live under
// /territory/audit/ and are pruned by retention; nothing reconciles from them.
type AuditRecord struct {
	TypeMeta   `json:",inline"`
	ObjectMeta `json:"metadata"`
	Spec       AuditRecordSpec `json:"spec"`
}

type AuditRecordList struct {
	TypeMeta `json:",inline"`
	Items    []AuditRecord `json:"items"`
}

type AuditOutcome string

const (
	AuditOutcomeSuccess AuditOutcome = "Success"
	AuditOutcomeFailure AuditOutcome = "Failure"
)

type AuditRecordSpec struct {
	Time      Timestamp    `json:"time"`
	User      string       `json:"user"`
	Verb      string       `json:"verb"`
	Kind      string       `json:"kind"`
	Name      string       `json:"name,omitempty"`
	Outcome   AuditOutcome `json:"outcome"`
	Code      int          `json:"code"`
	Source    string       `json:"source,omitempty"`
	RequestID string       `json:"requestId,omitempty"`
	Detail    string       `json:"detail,omitempty"`
}

func (a *AuditRecord) GetTypeMeta() *TypeMeta { return &a.TypeMeta }

func (a *AuditRecord) GetObjectMeta() *ObjectMeta { return &a.ObjectMeta }

func (a *AuditRecord) DeepCopy() *AuditRecord {
	if a == nil {
		return nil
	}
	out := *a
	out.ObjectMeta = *a.ObjectMeta.DeepCopy()
	out.Spec.Time = *a.Spec.Time.DeepCopy()
	return &out
}

func (a *AuditRecord) DeepCopyObject() Object { return a.DeepCopy() }

func (a *AuditRecordList) DeepCopy() *AuditRecordList {
	if a == nil {
		return nil
	}
	out := &AuditRecordList{TypeMeta: a.TypeMeta}
	if a.Items != nil {
		out.Items = make([]AuditRecord, len(a.Items))
		for i := range a.Items {
			out.Items[i] = *a.Items[i].DeepCopy()
		}
	}
	return out
}

func (a *AuditRecordList) DeepCopyObject() ListObject { return a.DeepCopy() }

func (a *AuditRecordList) GetTypeMeta() *TypeMeta { return &a.TypeMeta }

func (a *AuditRecordList) GetItems() []Object {
	out := make([]Object, len(a.Items))
	for i := range a.Items {
		out[i] = &a.Items[i]
	}
	return out
}
