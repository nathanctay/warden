package engine

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestLoadFileOK(t *testing.T) {
	def, err := LoadFile(filepath.Join("testdata", "ok_minimal.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if def.Name != "minimal" || def.Version != 1 || def.Initial != "a" {
		t.Fatalf("got %+v", def)
	}
}

func TestLoadFileValidation(t *testing.T) {
	tests := []struct {
		file    string
		wantErr error
	}{
		{file: "bad_unknown_field.yaml", wantErr: nil}, // decode error, not ErrInvalid necessarily
		{file: "bad_unreachable.yaml", wantErr: ErrInvalid},
		{file: "bad_no_initial.yaml", wantErr: ErrInvalid},
		{file: "bad_duplicate_to.yaml", wantErr: ErrInvalid},
		{file: "bad_multi_doc.yaml", wantErr: ErrInvalid},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			_, err := LoadFile(filepath.Join("testdata", tt.file))
			if err == nil {
				t.Fatal("expected error")
			}
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Fatalf("err=%v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestLoadDirBuildingPermit(t *testing.T) {
	defs, err := LoadDir(filepath.Join("..", "..", "workflows"))
	if err != nil {
		t.Fatal(err)
	}
	if len(defs) != 1 || defs[0].Name != "building_permit" || defs[0].Version != 1 {
		t.Fatalf("got %+v", defs)
	}
}
