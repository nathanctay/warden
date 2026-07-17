package engine

import (
	"errors"
	"testing"
)

func TestParseActor(t *testing.T) {
	tests := []struct {
		in      string
		role    string
		id      string
		raw     string
		wantErr error
	}{
		{in: "staff:tom", role: "staff", id: "tom", raw: "staff:tom"},
		{in: "  applicant:jane  ", role: "applicant", id: "jane", raw: "applicant:jane"},
		{in: "", wantErr: ErrInvalid},
		{in: "staff", wantErr: ErrInvalid},
		{in: ":tom", wantErr: ErrInvalid},
		{in: "staff:", wantErr: ErrInvalid},
	}
	for _, tt := range tests {
		got, err := ParseActor(tt.in)
		if tt.wantErr != nil {
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("ParseActor(%q)=%v, want %v", tt.in, err, tt.wantErr)
			}
			continue
		}
		if err != nil {
			t.Fatalf("ParseActor(%q): %v", tt.in, err)
		}
		if got.Role != tt.role || got.ID != tt.id || got.Raw != tt.raw {
			t.Fatalf("ParseActor(%q)=%+v, want role=%s id=%s raw=%s", tt.in, got, tt.role, tt.id, tt.raw)
		}
	}
}
