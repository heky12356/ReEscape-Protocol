package storage

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestValidatedUploadLivesInSQLiteAndRemainsDownloadableAfterRestart(t *testing.T) {
	source := t.TempDir()
	if err := os.WriteFile(filepath.Join(source, "state.json"), []byte(`{"ok":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	legacy, err := NewTransferManager(source)
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Close()
	export, err := legacy.StartExport()
	if err != nil {
		t.Fatal(err)
	}
	export = waitTransferJob(t, legacy, export.ID)
	archive, err := os.ReadFile(export.Artifact)
	if err != nil {
		t.Fatal(err)
	}
	p := queryTestPersistence(t)
	manager, err := NewRuntimeTransferManager(p)
	if err != nil {
		t.Fatal(err)
	}
	job, err := manager.StartImport(bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	job = waitTransferJob(t, manager, job.ID)
	if job.Status != TransferCompleted {
		t.Fatal(job)
	}
	files, err := os.ReadDir(manager.importDir)
	if err != nil || len(files) != 0 {
		t.Fatal("validated ZIP remained on disk", err)
	}
	manager.Close()
	manager, err = NewRuntimeTransferManager(p)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	data, _, ok := manager.DownloadData(job.ID)
	if !ok || !bytes.Equal(data, archive) {
		t.Fatal("database archive was not recoverable")
	}
}

func TestGroupMessagesSurviveRestartWithoutReplyAndDeduplicate(t *testing.T) {
	ctx := context.Background()
	options := PersistenceOptions{Backend: "sqlite", DataDir: t.TempDir()}
	p, err := OpenPersistence(options)
	if err != nil {
		t.Fatal(err)
	}
	event := GroupEvent{GroupID: 123, MessageID: 456, UserID: 789, Role: "user", At: time.Now(), Text: "只观察也要保留"}
	first, inserted, err := p.AppendGroupEvent(ctx, "incoming:456", event)
	if err != nil || !inserted {
		t.Fatalf("append: %v %v", inserted, err)
	}
	if _, inserted, err = p.AppendGroupEvent(ctx, "incoming:456", event); err != nil || inserted {
		t.Fatal("duplicate was inserted", err)
	}
	if err = p.SaveGroupProgress(ctx, 123, GroupProgress{LearnedThrough: first.Sequence}); err != nil {
		t.Fatal(err)
	}
	if err = p.Close(); err != nil {
		t.Fatal(err)
	}
	p, err = OpenPersistence(options)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	events, err := p.GroupEvents(ctx, 123, 0, 0)
	if err != nil || len(events) != 1 || events[0].Text != event.Text || events[0].Sequence != first.Sequence {
		t.Fatalf("lost transcript: %+v %v", events, err)
	}
	progress, err := p.GroupProgress(ctx, 123)
	if err != nil || progress.LearnedThrough != first.Sequence {
		t.Fatal(progress, err)
	}
	other, err := p.GroupEvents(ctx, 999, 0, 0)
	if err != nil || len(other) != 0 {
		t.Fatal("group scope leak", err)
	}
}

func TestGroupDecisionAndLearningCursorUpdatesStayIndependent(t *testing.T) {
	ctx := context.Background()
	p, err := OpenPersistence(PersistenceOptions{Backend: "sqlite", DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	learnedAt := time.Now().Add(-2 * time.Minute)
	decidedAt := time.Now().Add(-time.Minute)
	if err = p.SaveGroupProgress(ctx, 123, GroupProgress{
		LearnedThrough: 10,
		DecidedThrough: 20,
		LastLearned:    learnedAt,
		LastDecided:    decidedAt,
	}); err != nil {
		t.Fatal(err)
	}

	if err = p.SaveGroupDecisionProgress(ctx, 123, GroupProgress{
		LearnedThrough: 1,
		DecidedThrough: 30,
		LastLearned:    learnedAt.Add(-time.Hour),
		LastDecided:    time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	progress, err := p.GroupProgress(ctx, 123)
	if err != nil {
		t.Fatal(err)
	}
	if progress.LearnedThrough != 10 || progress.DecidedThrough != 30 || !progress.LastLearned.Equal(learnedAt) {
		t.Fatalf("decision update overwrote learning state: %+v", progress)
	}

	if err = p.SaveGroupLearningProgress(ctx, 123, GroupProgress{
		LearnedThrough: 40,
		DecidedThrough: 30,
		LastLearned:    time.Now(),
		LastDecided:    time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	progress, err = p.GroupProgress(ctx, 123)
	if err != nil {
		t.Fatal(err)
	}
	if progress.LearnedThrough != 40 || progress.DecidedThrough != 30 {
		t.Fatalf("learning update overwrote decision state: %+v", progress)
	}

	if err = p.SaveGroupDecisionProgress(ctx, 123, GroupProgress{DecidedThrough: 50}); err != nil {
		t.Fatal(err)
	}
	if err = p.SaveGroupLearningProgress(ctx, 123, GroupProgress{
		LearnedThrough: 45,
		DecidedThrough: 30,
		LastDecided:    decidedAt,
	}); err != nil {
		t.Fatal(err)
	}
	progress, err = p.GroupProgress(ctx, 123)
	if err != nil {
		t.Fatal(err)
	}
	if progress.DecidedThrough != 50 {
		t.Fatalf("stale learning completion rewound decision cursor: %+v", progress)
	}
}

func TestStartupImportsLegacyJSONAndEventsExactlyOnce(t *testing.T) {
	ctx := context.Background()
	p := queryTestPersistence(t)
	dir := filepath.Join(p.Status().DataDir, "memory")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	original := []byte(`{"conversations":{"42":{"conversation":[{"role":"user","content":"old"}]}}}`)
	// Backup recovery must also work if the old primary is missing.
	name := filepath.Join(dir, "conversation_history.json.bak")
	if err := os.WriteFile(name, original, 0600); err != nil {
		t.Fatal(err)
	}
	if err := p.Snapshots.Save("events/react_event_log.json", []byte(`{"events":[{"type":"old_event","session_id":"private:42"}]}`)); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := p.ImportLegacySnapshots(ctx); err != nil {
			t.Fatal(err)
		}
		if err := p.ImportLegacyEvents(ctx); err != nil {
			t.Fatal(err)
		}
	}
	data, err := p.Snapshots.Load("memory/conversation_history.json")
	if err != nil || !json.Valid(data) {
		t.Fatal(string(data), err)
	}
	var converted struct {
		Sessions map[string]any `json:"sessions"`
	}
	_ = json.Unmarshal(data, &converted)
	if converted.Sessions["private:42"] == nil {
		t.Fatal("legacy session was not normalized")
	}
	var count int
	if err = p.Database().QueryRow("SELECT COUNT(*) FROM events").Scan(&count); err != nil || count != 1 {
		t.Fatal("event import was not idempotent", count, err)
	}
	after, err := os.ReadFile(name)
	if err != nil || string(after) != string(original) {
		t.Fatal("source JSON was modified", err)
	}
}

func TestRuntimeTransferJobsSurviveManagerRestart(t *testing.T) {
	p := queryTestPersistence(t)
	m, err := NewRuntimeTransferManager(p)
	if err != nil {
		t.Fatal(err)
	}
	job, err := m.StartExport()
	if err != nil {
		t.Fatal(err)
	}
	job = waitTransferJob(t, m, job.ID)
	if job.Kind != "sqlite_backup" || job.Status != TransferCompleted {
		t.Fatal(job)
	}
	m.Close()
	m, err = NewRuntimeTransferManager(p)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	restored, ok := m.Get(job.ID)
	if !ok || !restored.DownloadAvailable {
		t.Fatalf("lost completed database backup: %+v", restored)
	}
	if _, ok = m.DownloadPath(job.ID); !ok {
		t.Fatal("backup not downloadable after restart")
	}
}
