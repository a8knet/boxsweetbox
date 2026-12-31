package microvm

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestStoreRoundTripAndFind(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "state"))
	first := Instance{Version: Version, Name: "bsb-demo-one-deadbeef", Box: "demo"}
	second := Instance{Version: Version, Name: "bsb-demo-two-cafebabe", Box: "demo"}
	for _, instance := range []Instance{first, second} {
		if err := store.Create(instance); err != nil {
			t.Fatalf("Create(%s): %v", instance.Name, err)
		}
	}
	loaded, err := store.Load(first.Name)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Dir == "" || loaded.Name != first.Name {
		t.Fatalf("Load() = %+v", loaded)
	}
	info, err := os.Stat(filepath.Join(loaded.Dir, "instance.json"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("state mode = %o, want 600", info.Mode().Perm())
	}
	found, err := store.Find("deadbeef")
	if err != nil || found.Name != first.Name {
		t.Fatalf("Find(suffix) = %+v, %v", found, err)
	}
	if _, err := store.Find("missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Find(missing) error = %v, want ErrNotFound", err)
	}
	if err := store.Create(Instance{Version: Version, Name: "bsb-demo-three-deadbeef", Box: "demo"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Find("deadbeef"); !errors.Is(err, ErrAmbiguous) {
		t.Fatalf("Find(ambiguous) error = %v, want ErrAmbiguous", err)
	}
	instances, err := store.List()
	if err != nil || len(instances) != 3 {
		t.Fatalf("List() = %d, %v; want 3", len(instances), err)
	}
	if err := store.Delete(first.Name); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(first.Name); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Load(deleted) error = %v, want ErrNotFound", err)
	}
}

func TestStoreRejectsUnsafeNamesAndSymlinkState(t *testing.T) {
	store := NewStore(t.TempDir())
	if _, err := store.Dir("../escape"); err == nil {
		t.Fatal("Dir(../escape) unexpectedly succeeded")
	}
	instance := Instance{Version: Version, Name: "bsb-demo-one-deadbeef", Box: "demo"}
	if err := store.Create(instance); err != nil {
		t.Fatal(err)
	}
	dir, err := store.Dir(instance.Name)
	if err != nil {
		t.Fatal(err)
	}
	external := filepath.Join(t.TempDir(), "external.json")
	if err := os.WriteFile(external, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "instance.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, filepath.Join(dir, "instance.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(instance.Name); err == nil {
		t.Fatal("Load() accepted symlinked instance state")
	}
	if err := store.Delete(instance.Name); err != nil {
		t.Fatal(err)
	}
}
