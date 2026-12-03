package memory

import (
	"strings"
	"testing"

	"project-yume/internal/storage"
)

func TestPersonalityVersionsSurviveDatabaseReloadAndCanBeRolledBack(t *testing.T) {
	p, err := storage.OpenPersistence(storage.PersistenceOptions{Backend: "sqlite", DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	pm := &PersonalityManager{}
	if err = pm.ConfigurePersistence(p.Snapshots, nil); err != nil {
		t.Fatal(err)
	}
	if pm.Propose("test", "identity", "change identity", "bad", "s", 1, true) {
		t.Fatal("identity was modifiable")
	}
	pm.Propose("test", "tone", "轻松自然", "stable sources", "s1", 1, false)
	if pm.Prompt("test") != "" {
		t.Fatal("candidate took effect without adoption")
	}
	first := pm.List("test")[0]
	if err = pm.SetStatus(first.ID, "active"); err != nil {
		t.Fatal(err)
	}
	pm.Propose("test", "tone", "简短活泼", "more stable sources", "s2", 1, true)
	if err = pm.Flush(); err != nil {
		t.Fatal(err)
	}
	restored := &PersonalityManager{}
	if err = restored.ConfigurePersistence(p.Snapshots, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(restored.Prompt("test"), "简短活泼") || strings.Contains(restored.Prompt("test"), "轻松自然") {
		t.Fatal(restored.Prompt("test"))
	}
	if err = restored.SetStatus(first.ID, "active"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(restored.Prompt("test"), "轻松自然") {
		t.Fatal("could not restore old personality version")
	}
}
