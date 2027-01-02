package tsgen

import (
	"os"
	"path/filepath"
	"testing"

	"codritium/backend/internal/events"
)

// The frontend's types are the ones the Go structs give now.
func TestGeneratedFileIsUpToDate(t *testing.T) {
	got, err := os.ReadFile(filepath.Join("../../..", OutputFile))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != Generate() {
		t.Fatalf("%s is out of date; run: cd backend && go run ./cmd/gen-event-types", filepath.Base(OutputFile))
	}
}

func TestEveryKnownKindIsGenerated(t *testing.T) {
	listed := map[string]bool{}
	for _, ev := range all {
		if listed[ev.Kind()] {
			t.Errorf("%s is listed twice", ev.Kind())
		}
		listed[ev.Kind()] = true
		if _, ok := events.KnownKinds[ev.Kind()]; !ok {
			t.Errorf("%s is not in events.KnownKinds", ev.Kind())
		}
	}
	for kind := range events.KnownKinds {
		if !listed[kind] {
			t.Errorf("%s has no generated type: add its struct to all in tsgen.go", kind)
		}
	}
}
