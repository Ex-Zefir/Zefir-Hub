//go:build linux

package agent

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestMenuState(t *testing.T) {
	old := Version
	t.Cleanup(func() { Version = old })
	Version = "v0.3.0"
	dir := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		v, err := changeMenuState(dir, args)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return v
	}
	if run("inspect", "v0.1.0") != "v0.1.0" {
		t.Fatal("missing legacy version")
	}
	run("prepare", "v0.1.0", "one", "v0.1.0")
	run("restore", "v0.1.0", "one")
	worker := &Update{ID: "last", Version: "v0.2.7"}
	s := &updateState{Current: worker, Tried: map[string]int64{"last": 1}}
	if err := s.save(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(workerPath(dir, worker), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if run("inspect", "v0.2.0") != "v0.2.7" {
		t.Fatal("worker omitted")
	}
	if _, err := changeMenuState(dir, []string{"prepare", "v0.2.0", "two", "v0.2.0"}); err == nil {
		t.Fatal("ignored concurrent change")
	}
	Version = "v0.2.4"
	if _, err := changeMenuState(dir, []string{"prepare", "v0.2.0", "two", "v0.2.7"}); err == nil {
		t.Fatal("downgrade allowed")
	}
	Version = "v0.3.0"
	run("prepare", "v0.2.0", "two", "v0.2.7")
	run("restore", "v0.2.0", "two")
	if run("inspect", "v0.2.0") != "v0.2.7" {
		t.Fatal("rollback lost worker")
	}
	run("prepare", "v0.2.0", "three", "v0.2.7")
	run("finish", "v0.2.0", "three")
	active, err := loadUpdates(dir)
	if err != nil || active.Current != nil || active.Tried["last"] == 0 {
		t.Fatal("bad committed state", active, err)
	}
	if _, err := os.Stat(workerPath(dir, worker)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("obsolete worker left on disk")
	}
	if err := os.Symlink(filepath.Join(dir, "updates.json"), filepath.Join(dir, ".updates-link")); err != nil {
		t.Fatal(err)
	}
	if _, err := changeMenuState(dir, []string{"finish", "v0.2.0", "link"}); err == nil {
		t.Fatal("symlink accepted")
	}
	if _, err := changeMenuState(dir, []string{"restore", "v0.2.0", "../escape"}); err == nil {
		t.Fatal("unsafe name accepted")
	}
	active.Pending = worker
	if err := active.save(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := changeMenuState(dir, []string{"inspect", "v0.2.0"}); err == nil {
		t.Fatal("pending update ignored")
	}
	run("recover", "v0.2.0")
	if run("inspect", "v0.2.0") != "v0.2.0" {
		t.Fatal("interrupted update blocked recovery")
	}
}
