package v1alpha1

type Quantity string

func (q Quantity) String() string { return string(q) }

func (q Quantity) IsZero() bool { return q == "" }
