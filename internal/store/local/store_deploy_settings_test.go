package local

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestDeploySettingsAreEncryptedAndSeparate(t *testing.T) {
	t.Setenv("XRAYKEEPER_SECRET_KEY", strings.Repeat("ab", 32))
	resetSecretKeyCacheForTests()
	t.Cleanup(resetSecretKeyCacheForTests)
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "data")
	s, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	srv := addTestServer(t, s, "main", "192.0.2.1")
	if _, recorded, err := s.DeploySettings(ctx, srv.ID); err != nil || recorded {
		t.Fatalf("recorded = %t, %v", recorded, err)
	}
	if err := s.SaveDeploySettings(ctx, srv.ID, DeploySettings{Values: map[string]string{"TOKEN": "synthetic"}, Pending: []string{"TOKEN", "PORT"}}); err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := s.db.QueryRow(`SELECT settings FROM deploy_settings`).Scan(&raw); err != nil || !strings.HasPrefix(raw, encryptedFieldPrefix) || strings.Contains(raw, "synthetic") {
		t.Fatalf("stored as %q, %v", raw, err)
	}
	record, err := s.DeployRecord(ctx, srv.ID)
	if err != nil || record.Pending != "TOKEN,PORT" {
		t.Fatalf("%+v, %v", record, err)
	}
	if err := s.RecordDeploy(ctx, srv.ID, "hash"); err != nil {
		t.Fatal(err)
	}
	got, recorded, err := s.DeploySettings(ctx, srv.ID)
	if err != nil || !recorded || len(got.Pending) != 0 || got.Values["TOKEN"] != "synthetic" {
		t.Fatalf("%+v, %t, %v", got, recorded, err)
	}
	if err := s.RestoreDeployRecord(ctx, srv.ID, record); err != nil {
		t.Fatal(err)
	}
	if got, _, err = s.DeploySettings(ctx, srv.ID); err != nil || len(got.Pending) != 2 {
		t.Fatalf("%+v, %v", got, err)
	}
	// A deploy that used another value for one of them leaves that one waiting.
	if err := s.RecordDeploy(ctx, srv.ID, "hash", "PORT"); err != nil {
		t.Fatal(err)
	}
	if got, _, err = s.DeploySettings(ctx, srv.ID); err != nil || len(got.Pending) != 1 || got.Pending[0] != "PORT" {
		t.Fatalf("%+v, %v", got, err)
	}
	if err := s.DeleteServerByName(ctx, srv.Name); err != nil {
		t.Fatal(err)
	}
	if _, recorded, err = s.DeploySettings(ctx, srv.ID); err != nil || recorded {
		t.Fatalf("the settings of a removed server stay: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

// Settings that were saved before the workspace had a key are encrypted with the keys of the server.
func TestUpdateServerEncryptsTheSettingsOfTheServer(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XRAYKEEPER_SECRET_KEY", "")
	resetSecretKeyCacheForTests()
	t.Cleanup(resetSecretKeyCacheForTests)
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	srv := addTestServer(t, s, "main", "192.0.2.1")
	if err := s.UpdateServer(ctx, srv); err != nil { // nothing saved yet
		t.Fatal(err)
	}
	if err := s.SaveDeploySettings(ctx, srv.ID, DeploySettings{Values: map[string]string{"TOKEN": "synthetic"}, Pending: []string{"TOKEN"}}); err != nil {
		t.Fatal(err)
	}
	stored := func() (raw string) {
		t.Helper()
		if err := s.db.QueryRow(`SELECT settings FROM deploy_settings`).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		return raw
	}
	if !strings.Contains(stored(), "synthetic") {
		t.Fatal("the fixture is encrypted already")
	}
	t.Setenv("XRAYKEEPER_SECRET_KEY", strings.Repeat("ab", 32))
	resetSecretKeyCacheForTests()
	if err := s.UpdateServer(ctx, srv); err != nil {
		t.Fatal(err)
	}
	sealed := stored()
	if !strings.HasPrefix(sealed, encryptedFieldPrefix) {
		t.Fatal("the settings are still plain text")
	}
	got, _, err := s.DeploySettings(ctx, srv.ID)
	if err != nil || got.Values["TOKEN"] != "synthetic" || len(got.Pending) != 1 {
		t.Fatalf("%+v, %v", got, err)
	}
	if err := s.UpdateServer(ctx, srv); err != nil || stored() != sealed {
		t.Fatalf("encrypted again: %v", err)
	}
}
