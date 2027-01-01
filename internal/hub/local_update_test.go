package hub

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestLocalStage(t *testing.T) {
	for _, current := range []string{"v0.1.0", "v0.2.0"} {
		t.Run(current, func(t *testing.T) {
			cfg := Config{Data: t.TempDir(), Version: "v0.3.0"}
			h, err := open(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			h.d.Settings.Budget = 145
			h.persist()
			if err = h.db.Close(); err != nil {
				t.Fatal(err)
			}
			if err = os.Mkdir(filepath.Join(cfg.Data, "versions"), 0700); err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(cfg.file(current), []byte("previous"), 0700); err != nil {
				t.Fatal(err)
			}
			if err = cfg.saveTrack(tracking{Current: current}); err != nil {
				t.Fatal(err)
			}
			db := filepath.Join(cfg.Data, "hub.db")
			before, err := os.ReadFile(db)
			if err != nil {
				t.Fatal(err)
			}
			if err = localSelection(cfg, "prepare", current); err != nil {
				t.Fatal(err)
			}
			x, err := cfg.tracker()
			if err != nil || x.Current != current || x.Pending != cfg.Version {
				t.Fatalf("incorrect selection %+v", x)
			}
			if localSelection(cfg, "prepare", current) == nil || localSelection(cfg, "status", cfg.Version) == nil {
				t.Fatal("overlapping or unconfirmed update")
			}
			if err = localSelection(cfg, "restore", current); err != nil {
				t.Fatal(err)
			}
			if err = localSelection(cfg, "status", current); err != nil {
				t.Fatal(err)
			}
			if err = cfg.saveTrack(tracking{Current: cfg.Version, Previous: []string{current}}); err != nil {
				t.Fatal(err)
			}
			if err = localSelection(cfg, "restore", current); err != nil {
				t.Fatal(err)
			}
			older := cfg
			older.Version = "v0.0.9"
			if localSelection(older, "prepare", current) == nil {
				t.Fatal("downgrade allowed")
			}
			after, err := os.ReadFile(db)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("modified live database")
			}
			snapshots, _ := filepath.Glob(filepath.Join(cfg.Data, "before-*.db"))
			if len(snapshots) != 1 {
				t.Fatal("missing snapshot")
			}
			backup := Config{Data: t.TempDir(), Version: current}
			if err = os.Rename(snapshots[0], filepath.Join(backup.Data, "hub.db")); err != nil {
				t.Fatal(err)
			}
			restored, err := open(t.Context(), backup)
			if err != nil {
				t.Fatal(err)
			}
			defer restored.db.Close()
			if restored.d.Settings.Budget != 145 {
				t.Fatal("snapshot lost panel settings")
			}
			old, err := os.ReadFile(cfg.file(current))
			if err != nil || string(old) != "previous" {
				t.Fatal("overwrote previous executable")
			}
		})
	}
}

func TestLocalStageRefusesBusyOrIncompatible(t *testing.T) {
	for _, mode := range []string{"busy", "schema"} {
		t.Run(mode, func(t *testing.T) {
			cfg := Config{Data: t.TempDir(), Version: "v0.3.0"}
			h, err := open(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "busy" {
				h.d.Machines["test"] = &machine{Upgrade: &upgradeJob{Phase: "applying"}}
			} else {
				h.d.Schema = 999
			}
			h.persist()
			if err := h.db.Close(); err != nil {
				t.Fatal(err)
			}
			if localBackup(cfg.Data, "v0.2.0") == nil {
				t.Fatal("unsafe update accepted")
			}
			if files, _ := filepath.Glob(filepath.Join(cfg.Data, "before-*.db")); len(files) != 0 {
				t.Fatal("unnecessary snapshot")
			}
		})
	}
}
