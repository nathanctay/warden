package engine

import (
	"errors"
	"path/filepath"
	"strings"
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
		{file: "bad_unknown_field.yaml", wantErr: ErrInvalid},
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
	byVer := map[int]Definition{}
	for _, d := range defs {
		if d.Name != "building_permit" {
			continue
		}
		if _, exists := byVer[d.Version]; exists {
			t.Fatalf("duplicate building_permit version %d", d.Version)
		}
		byVer[d.Version] = d
	}
	if len(byVer) != 2 {
		t.Fatalf("building_permit versions = %+v, want exactly 1 and 2", byVer)
	}
	v1, ok := byVer[1]
	if !ok {
		t.Fatal("missing v1")
	}
	v2, ok := byVer[2]
	if !ok {
		t.Fatal("missing v2")
	}
	v2UnderReviewFound := false
	for _, s := range v2.States {
		if s.ID != "under_review" {
			continue
		}
		v2UnderReviewFound = true
		if !s.HasSLA {
			t.Fatalf("v2 under_review state has no SLA: %+v", s)
		}
	}
	if !v2UnderReviewFound {
		t.Fatalf("v2 missing under_review state: %+v", v2.States)
	}
	v1UnderReviewFound := false
	for _, s := range v1.States {
		if s.ID == "under_review" && s.HasSLA {
			t.Fatalf("v1 under_review state must not have SLA: %+v", s)
		}
		if s.ID == "under_review" {
			v1UnderReviewFound = true
		}
	}
	if !v1UnderReviewFound {
		t.Fatalf("v1 missing under_review state: %+v", v1.States)
	}
}

func TestDefinitionRejectsOversizedIdentifiers(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Definition)
	}{
		{
			name: "workflow name",
			mutate: func(def *Definition) {
				def.Name = strings.Repeat("w", maxWorkflowLen+1)
			},
		},
		{
			name: "state id",
			mutate: func(def *Definition) {
				def.States[0].ID = strings.Repeat("s", maxStateNameLen+1)
			},
		},
		{
			name: "transition target",
			mutate: func(def *Definition) {
				def.States[0].Transitions[0].To = strings.Repeat("t", maxStateNameLen+1)
			},
		},
		{
			name: "create role",
			mutate: func(def *Definition) {
				def.CreateRequiresRole = strings.Repeat("r", maxRoleLen+1)
			},
		},
		{
			name: "transition role",
			mutate: func(def *Definition) {
				def.States[0].Transitions[0].RequiresRole = strings.Repeat("r", maxRoleLen+1)
			},
		},
		{
			name: "reserved user role",
			mutate: func(def *Definition) {
				def.States[0].Transitions[0].RequiresRole = "user"
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			def := Definition{
				Name:    "bounded",
				Version: 1,
				Initial: "start",
				States: []StateDef{
					{ID: "start", Transitions: []TransitionDef{{To: "done"}}},
					{ID: "done", Terminal: true},
				},
			}
			tt.mutate(&def)

			err := validateDefinition(&def)
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("validateDefinition() error = %v, want ErrInvalid", err)
			}
		})
	}
}
