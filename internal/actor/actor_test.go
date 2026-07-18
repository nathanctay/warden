package actor_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/nathanctay/warden/internal/actor"
)

func TestParseLimitsMatchEngine(t *testing.T) {
	if _, err := actor.Parse("staff:tom"); err != nil {
		t.Fatal(err)
	}
	longRole := strings.Repeat("r", actor.MaxRoleLen+1) + ":id"
	if _, err := actor.Parse(longRole); !errors.Is(err, actor.ErrInvalid) {
		t.Fatalf("long role: %v", err)
	}
	longActor := "staff:" + strings.Repeat("x", actor.MaxActorLen)
	if _, err := actor.Parse(longActor); !errors.Is(err, actor.ErrInvalid) {
		t.Fatalf("long actor: %v", err)
	}
}

func TestReservedHTTPRole(t *testing.T) {
	if !actor.ReservedHTTPRole(actor.RoleSystem) {
		t.Fatal("system should be reserved")
	}
	if !actor.ReservedHTTPRole(actor.RoleUser) {
		t.Fatal("user should be reserved")
	}
	if actor.ReservedHTTPRole("staff") {
		t.Fatal("staff should not be reserved")
	}
}
