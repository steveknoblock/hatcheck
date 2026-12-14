package cas

import (
	"os"
	"path/filepath"
	"testing"
)

func objectFile(s *Store, hash string) string {
	return filepath.Join(s.objPath, hash[:shardLen], hash[shardLen:])
}

func TestStashLeavesIntactObjectAlone(t *testing.T) {
	store, cleanup := testStore(t)
	defer cleanup()

	hash, err := store.Stash("a note")
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(objectFile(store, hash))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Stash("a note"); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(objectFile(store, hash))
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) {
		t.Error("stashing the same content again rewrote the object")
	}
}

func TestStashRepairsDamagedObject(t *testing.T) {
	store, cleanup := testStore(t)
	defer cleanup()

	hash, err := store.Stash("a note")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(objectFile(store, hash), []byte("a no"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Stash("a note"); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Fetch(hash); err != nil || got != "a note" {
		t.Errorf("Fetch = %q, %v; want the repaired content", got, err)
	}
}

func TestUnfinishedWritesAreNotObjects(t *testing.T) {
	store, cleanup := testStore(t)
	defer cleanup()

	hash, err := store.Stash("a note")
	if err != nil {
		t.Fatal(err)
	}
	shard := filepath.Dir(objectFile(store, hash))
	entries, err := os.ReadDir(shard)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Errorf("shard holds %d files after a stash, want 1", len(entries))
	}

	// What a crash partway through a write leaves behind.
	if err := os.WriteFile(filepath.Join(shard, tempPrefix+"123"), []byte("half"), 0600); err != nil {
		t.Fatal(err)
	}
	hashes, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(hashes) != 1 || hashes[0] != hash {
		t.Errorf("List = %v, want only %s", hashes, hash)
	}
}
