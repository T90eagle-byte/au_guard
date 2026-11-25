package policy

import (
	"testing"

	"example.org/auguard/internal/authn"
)

func TestRoleMatrix(t *testing.T) {
	roles := []struct {
		role                                 authn.Role
		read, hash, ingest, request, confirm bool
	}{
		{authn.Reader, true, false, false, false, false},
		{authn.Operator, true, true, true, true, false},
		{authn.Administrator, true, true, true, false, true},
		{"owner", false, false, false, false, false},
		{"", false, false, false, false, false},
	}
	for _, row := range roles {
		p := authn.Principal{ActorID: "actor", Role: row.role}
		cases := []struct {
			tool            Tool
			invoke, request bool
		}{
			{ReadArtifact, row.read, false},
			{HashArtifact, row.hash, false},
			{IngestEvent, row.ingest, false},
			{MarkReviewed, false, row.request},
			{"unknown", false, false},
		}
		for _, tc := range cases {
			t.Run(string(row.role)+"/"+string(tc.tool), func(t *testing.T) {
				if got := CanInvoke(p, tc.tool); got != tc.invoke {
					t.Errorf("CanInvoke = %v, want %v", got, tc.invoke)
				}
				if got := CanRequestApproval(p, tc.tool); got != tc.request {
					t.Errorf("CanRequestApproval = %v, want %v", got, tc.request)
				}
			})
		}
		t.Run(string(row.role)+"/confirm", func(t *testing.T) {
			if got := CanConfirm(p); got != row.confirm {
				t.Errorf("CanConfirm = %v, want %v", got, row.confirm)
			}
		})
		t.Run(string(row.role)+"/cancel", func(t *testing.T) {
			if got := CanCancel(p); got != row.confirm {
				t.Errorf("CanCancel = %v, want %v", got, row.confirm)
			}
		})
	}
	if CanInvoke(authn.Principal{Role: authn.Reader}, ReadArtifact) ||
		CanConfirm(authn.Principal{Role: authn.Administrator}) ||
		CanRequestApproval(authn.Principal{Role: authn.Operator}, MarkReviewed) {
		t.Fatal("операция разрешена без actor")
	}
}
