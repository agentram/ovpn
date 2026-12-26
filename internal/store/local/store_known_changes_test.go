package local

import (
	"context"
	"fmt"
	"testing"
)

func TestKnownChanges(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for i := range knownChangesKept + 1 {
		if _, err := s.db.Exec(`INSERT INTO known_changes(change_id, created_at) VALUES(?, '')`, fmt.Sprint("c", i)); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := s.AddKnownChange(ctx, "new"); err != nil {
			t.Fatal(err)
		}
	}
	for id, want := range map[string]bool{"new": true, "c0": false, "c1": false, "c2": true, "other": false} {
		if got, err := s.KnowsChange(ctx, id); err != nil || got != want {
			t.Errorf("%s: %t, %v", id, got, err)
		}
	}
}
