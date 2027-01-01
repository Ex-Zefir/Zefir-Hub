//go:build linux

package agent

import (
	"os"
	"runtime"
	"testing"
)

func TestWorkerReverifiedBeforeEveryLaunch(t *testing.T) {
	initial := Version
	t.Cleanup(func() { Version = initial })
	Version = "v0.2.0"
	dir := t.TempDir()
	const data = "signed executable fixture"
	u := signedUpdate(t, data, runtime.GOARCH)
	u.Expires = 1 // Confirmed image remains valid after its delivery window.
	path := workerPath(dir, &u)
	if err := atomicWrite(path, []byte(data), 0500, -1); err != nil {
		t.Fatal(err)
	}
	f, err := verifiedWorker(dir, &u)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := atomicWrite(path, []byte("replaced"), 0500, -1); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, len(data))
	if _, err := f.ReadAt(b, 0); err != nil || string(b) != data {
		t.Fatal("descriptor no longer refers to verified image")
	}
	if _, err := verifiedWorker(dir, &u); err == nil {
		t.Fatal("unsigned replacement accepted")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := atomicWrite(path+"-target", []byte(data), 0500, -1); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path+"-target", path); err != nil {
		t.Fatal(err)
	}
	if _, err := verifiedWorker(dir, &u); err == nil {
		t.Fatal("symbolic link accepted")
	}
}
