package local

import (
	"context"
	"testing"

	"xraykeeper/internal/model"
)

func TestServerCountry(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	srv := storeCRUDServer("edge-a", model.ServerRoleVPN)
	srv.Country = "nl"
	added := mustAddStoreTestServer(t, ctx, st, srv)
	read := func(st *Store) string {
		t.Helper()
		got, err := st.GetServerByID(ctx, added.ID)
		if err != nil {
			t.Fatal(err)
		}
		items, err := st.ListServerInventory(ctx, 0, 10)
		if err != nil || len(items) != 1 || items[0].Country != got.Country {
			t.Fatalf("inventory %+v, %v", items, err)
		}
		client, err := st.GetClientServer(ctx, added.ID)
		if err != nil || client.Country != got.Country {
			t.Fatalf("client server %+v, %v", client, err)
		}
		return got.Country
	}
	if got := read(st); got != "NL" {
		t.Fatalf("country after add %q", got)
	}
	before, err := st.DeploySettingsHash(ctx, *added)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetServerCountry(ctx, added.ID, "de", true); err != nil || read(st) != "DE" {
		t.Fatalf("set country: %v", err)
	}
	if err := st.SetServerCountry(ctx, added.ID, "XX", true); err == nil || read(st) != "DE" {
		t.Fatal("an unknown country was saved")
	}
	current, err := st.GetServerByID(ctx, added.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after, err := st.DeploySettingsHash(ctx, *current); err != nil || after != before {
		t.Fatalf("the country asks for a deploy: %v", err)
	}
	// Detection never replaces the operator's choice, also when it is "no country".
	if err := st.SetDetectedServerCountry(ctx, added.ID, "FR"); err != nil || read(st) != "DE" {
		t.Fatalf("detection replaced a manual country: %v", err)
	}
	// A command that saves an older copy of the server keeps the country too.
	current.Country, current.CountryManual = "", false
	if err := st.UpdateServer(ctx, current); err != nil || read(st) != "DE" {
		t.Fatalf("update dropped the country: %v", err)
	}

	// A workspace of an older version opens read-only as it is and migrates on a normal open.
	if _, err := st.db.Exec(`ALTER TABLE servers DROP COLUMN country; ALTER TABLE servers DROP COLUMN country_manual`); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	reader, err := OpenReadOnly(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := read(reader); got != "" {
		t.Fatalf("country in an older workspace %q", got)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	st, err = Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.SetDetectedServerCountry(ctx, added.ID, "NL"); err != nil || read(st) != "NL" {
		t.Fatalf("detected country: %v", err)
	}
	if err := st.SetServerCountry(ctx, added.ID, "DE", true); err != nil || read(st) != "DE" {
		t.Fatalf("migrated workspace: %v", err)
	}
}
