package engine

import (
	"errors"
	"testing"
)

func TestAuthorizeRoleGatedAndUnrestricted(t *testing.T) {
	role, audit, err := authorize(Caller{Subject: "tom", Roles: []string{"staff", "applicant"}}, []string{"staff"})
	if err != nil || role != "staff" || audit != "staff:tom" {
		t.Fatalf("gated: role=%q audit=%q err=%v", role, audit, err)
	}

	role, audit, err = authorize(Caller{Subject: "Jane", Roles: []string{"applicant"}}, nil)
	if err != nil || role != "" || audit != "user:jane" {
		t.Fatalf("unrestricted: role=%q audit=%q err=%v", role, audit, err)
	}

	_, _, err = authorize(Caller{Subject: "tom", Roles: []string{"applicant"}}, []string{"staff"})
	if !errors.Is(err, ErrForbidden) {
		t.Fatalf("want ErrForbidden, got %v", err)
	}
}

func TestAuthorizeRejectsReservedCallerRoles(t *testing.T) {
	for _, role := range []string{"system", "user"} {
		_, _, err := authorize(Caller{Subject: "x", Roles: []string{role}}, []string{role})
		if !errors.Is(err, ErrInvalid) {
			t.Fatalf("role %q: got %v, want ErrInvalid", role, err)
		}
	}
}

func TestAuthorizeRoleOrderIrrelevantForPossession(t *testing.T) {
	_, audit1, err := authorize(Caller{Subject: "pat", Roles: []string{"staff", "applicant"}}, []string{"applicant"})
	if err != nil {
		t.Fatal(err)
	}
	_, audit2, err := authorize(Caller{Subject: "pat", Roles: []string{"applicant", "staff"}}, []string{"applicant"})
	if err != nil {
		t.Fatal(err)
	}
	if audit1 != "applicant:pat" || audit2 != "applicant:pat" {
		t.Fatalf("audits=%q %q", audit1, audit2)
	}
}

func TestAuthorizeSystemPath(t *testing.T) {
	role, audit, err := authorizeSystem("system")
	if err != nil || role != "system" || audit != SystemSchedulerActor {
		t.Fatalf("role=%q audit=%q err=%v", role, audit, err)
	}
	_, _, err = authorizeSystem("staff")
	if !errors.Is(err, ErrForbidden) {
		t.Fatalf("want ErrForbidden, got %v", err)
	}
}
