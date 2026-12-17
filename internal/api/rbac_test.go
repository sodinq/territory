package api

import (
	"strings"
	"testing"
)

func TestRBACRoles(t *testing.T) {
	authorizer := NewRBACAuthorizer()
	tests := []struct {
		name    string
		user    UserInfo
		attrs   Attributes
		wantErr bool
	}{
		{
			name:  "cluster admin writes anything",
			user:  UserInfo{Name: "system:admin", Groups: []string{GroupClusterAdmin}},
			attrs: Attributes{Verb: VerbDelete, Kind: "Workload", Name: "survival"},
		},
		{
			name:  "viewer reads",
			user:  UserInfo{Name: "dev", Groups: []string{GroupViewer}},
			attrs: Attributes{Verb: VerbList, Kind: "Node"},
		},
		{
			name:    "viewer cannot write",
			user:    UserInfo{Name: "dev", Groups: []string{GroupViewer}},
			attrs:   Attributes{Verb: VerbCreate, Kind: "Workload"},
			wantErr: true,
		},
		{
			name:  "operator writes workloads",
			user:  UserInfo{Name: "ops", Groups: []string{GroupOperator}},
			attrs: Attributes{Verb: VerbUpdate, Kind: "Workload", Name: "survival"},
		},
		{
			name:    "operator cannot create tokens",
			user:    UserInfo{Name: "ops", Groups: []string{GroupOperator}},
			attrs:   Attributes{Verb: VerbCreate, Kind: "BootstrapToken"},
			wantErr: true,
		},
		{
			name:    "unknown role is refused",
			user:    UserInfo{Name: "ghost", Groups: []string{"territory:nobodies"}},
			attrs:   Attributes{Verb: VerbGet, Kind: "Node"},
			wantErr: true,
		},
		{
			name:  "agent reads its own node",
			user:  UserInfo{Name: "system:node:node-01", Groups: []string{GroupNodes}},
			attrs: Attributes{Verb: VerbGet, Kind: "Node", Name: "node-01"},
		},
		{
			name:    "agent cannot read another node",
			user:    UserInfo{Name: "system:node:node-01", Groups: []string{GroupNodes}},
			attrs:   Attributes{Verb: VerbGet, Kind: "Node", Name: "node-02"},
			wantErr: true,
		},
		{
			name:  "agent writes its own node status",
			user:  UserInfo{Name: "system:node:node-01", Groups: []string{GroupNodes}},
			attrs: Attributes{Verb: VerbUpdate, Kind: "Node", Name: "node-01", Subresource: "status"},
		},
		{
			name:    "agent cannot write its own node spec",
			user:    UserInfo{Name: "system:node:node-01", Groups: []string{GroupNodes}},
			attrs:   Attributes{Verb: VerbUpdate, Kind: "Node", Name: "node-01"},
			wantErr: true,
		},
		{
			name:    "agent cannot list allocations over HTTP",
			user:    UserInfo{Name: "system:node:node-01", Groups: []string{GroupNodes}},
			attrs:   Attributes{Verb: VerbList, Kind: "Allocation"},
			wantErr: true,
		},
		{
			name:    "agent cannot read another node's allocation over HTTP",
			user:    UserInfo{Name: "system:node:node-01", Groups: []string{GroupNodes}},
			attrs:   Attributes{Verb: VerbGet, Kind: "Allocation", Name: "survival-1"},
			wantErr: true,
		},
		{
			name:    "agent cannot write allocation status over HTTP",
			user:    UserInfo{Name: "system:node:node-01", Groups: []string{GroupNodes}},
			attrs:   Attributes{Verb: VerbUpdate, Kind: "Allocation", Name: "survival-0", Subresource: "status"},
			wantErr: true,
		},
		{
			name:  "agent lists extensions to learn which runtime packages to run",
			user:  UserInfo{Name: "system:node:node-01", Groups: []string{GroupNodes}},
			attrs: Attributes{Verb: VerbList, Kind: "Extension"},
		},
		{
			name:  "agent downloads an extension package",
			user:  UserInfo{Name: "system:node:node-01", Groups: []string{GroupNodes}},
			attrs: Attributes{Verb: VerbGet, Kind: "Extension", Name: "minecraft.paper", Subresource: "package"},
		},
		{
			name:    "agent cannot install an extension",
			user:    UserInfo{Name: "system:node:node-01", Groups: []string{GroupNodes}},
			attrs:   Attributes{Verb: VerbCreate, Kind: "Extension", Name: "minecraft.paper"},
			wantErr: true,
		},
		{
			name:    "agent cannot delete an extension",
			user:    UserInfo{Name: "system:node:node-01", Groups: []string{GroupNodes}},
			attrs:   Attributes{Verb: VerbDelete, Kind: "Extension", Name: "minecraft.paper"},
			wantErr: true,
		},
		{
			name:  "cluster admin backs up",
			user:  UserInfo{Name: "system:admin", Groups: []string{GroupClusterAdmin}},
			attrs: Attributes{Verb: VerbBackup, Kind: "Backup", Name: "cluster"},
		},
		{
			name:    "operator cannot back up",
			user:    UserInfo{Name: "ops", Groups: []string{GroupOperator}},
			attrs:   Attributes{Verb: VerbBackup, Kind: "Backup", Name: "cluster"},
			wantErr: true,
		},
		{
			name:    "viewer cannot backup",
			user:    UserInfo{Name: "dev", Groups: []string{GroupViewer}},
			attrs:   Attributes{Verb: VerbBackup, Kind: "Backup", Name: "cluster"},
			wantErr: true,
		},
		{
			name:    "operator cannot restore",
			user:    UserInfo{Name: "ops", Groups: []string{GroupOperator}},
			attrs:   Attributes{Verb: VerbRestore, Kind: "Backup", Name: "cluster"},
			wantErr: true,
		},
		{
			name:    "viewer cannot restore",
			user:    UserInfo{Name: "dev", Groups: []string{GroupViewer}},
			attrs:   Attributes{Verb: VerbRestore, Kind: "Backup", Name: "cluster"},
			wantErr: true,
		},
		{
			name:    "agent cannot restore",
			user:    UserInfo{Name: "system:node:node-01", Groups: []string{GroupNodes}},
			attrs:   Attributes{Verb: VerbRestore, Kind: "Backup", Name: "cluster"},
			wantErr: true,
		},
		{
			name:    "node group without a node identity is refused",
			user:    UserInfo{Name: "system:admin", Groups: []string{GroupNodes}},
			attrs:   Attributes{Verb: VerbGet, Kind: "Node", Name: "system:admin"},
			wantErr: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.attrs.User = tc.user
			err := authorizer.Authorize(t.Context(), tc.attrs)
			if tc.wantErr && err == nil {
				t.Fatal("authorised, want refusal")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("refused: %v", err)
			}
		})
	}
}

func TestRBACDenialNamesTheRequest(t *testing.T) {
	err := NewRBACAuthorizer().Authorize(t.Context(), Attributes{
		User: UserInfo{Name: "dev", Groups: []string{GroupViewer}},
		Verb: VerbCreate,
		Kind: "Workload",
		Name: "survival",
	})
	if err == nil {
		t.Fatal("authorised, want refusal")
	}
	for _, want := range []string{"dev", "create", "Workload", "survival"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message %q does not mention %q", err.Error(), want)
		}
	}
}
