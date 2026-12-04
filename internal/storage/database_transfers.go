package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// SQLite runtime uses temporary upload staging and durable database job records.
// File-mode transfer remains available only to offline migration tooling/tests.
func NewRuntimeTransferManager(p *Persistence) (*TransferManager, error) {
	if p == nil {
		return nil, fmt.Errorf("persistence is required")
	}
	if p.database == nil {
		s := p.Status()
		return NewTransferManager(s.DataDir, s.DatabasePath, s.BackupDirectory)
	}
	root, err := os.MkdirTemp("", "reescape-transfer-")
	if err != nil {
		return nil, err
	}
	m, err := NewTransferManager(root)
	if err != nil {
		return nil, err
	}
	m.persistence = p
	loaded := false
	defer func() {
		if !loaded {
			m.Close()
		}
	}()
	rows, err := p.database.Query("SELECT payload_json FROM transfer_jobs ORDER BY updated_at DESC LIMIT ?", MaxTransferJobs)
	if err != nil {
		m.Close()
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var data []byte
		var job TransferJob
		if err = rows.Scan(&data); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(data, &job); err != nil {
			return nil, err
		}
		var stored struct {
			Artifact string `json:"storedArtifact"`
		}
		_ = json.Unmarshal(data, &stored)
		job.Artifact = stored.Artifact
		if job.Status == TransferRunning || job.Status == TransferPending {
			job.Status = TransferCancelled
			job.Stage = "cancelled"
			job.Error = "process restarted before completion"
		}
		m.jobs[job.ID] = &job
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	loaded = true
	return m, nil
}

func (m *TransferManager) persistJobLocked(job *TransferJob) error {
	if m.persistence == nil {
		return nil
	}
	data, err := json.Marshal(job)
	if err != nil {
		return err
	}
	// Artifact is hidden from API responses, but retained in the database record.
	var fields map[string]any
	_ = json.Unmarshal(data, &fields)
	fields["storedArtifact"] = job.Artifact
	data, _ = json.Marshal(fields)
	_, err = m.persistence.ExecWrite(context.Background(), `INSERT INTO transfer_jobs(id,updated_at,payload_json) VALUES(?,?,?) ON CONFLICT(id) DO UPDATE SET updated_at=excluded.updated_at,payload_json=excluded.payload_json`, job.ID, time.Now().UTC().Format(time.RFC3339Nano), string(data))
	return err
}

func (m *TransferManager) DownloadData(id string) ([]byte, string, bool) {
	job, ok := m.Get(id)
	if !ok || !job.DownloadAvailable || !strings.HasPrefix(job.Artifact, "sqlite-blob:") || m.persistence == nil {
		return nil, "", false
	}
	var data []byte
	err := m.persistence.database.QueryRow("SELECT content FROM binary_outputs WHERE name=?", strings.TrimPrefix(job.Artifact, "sqlite-blob:")).Scan(&data)
	return data, id + ".zip", err == nil
}

func (m *TransferManager) storeUpload(id, path string) error {
	if m.persistence == nil {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	name := "transfer:" + id
	if _, err = m.persistence.ExecWrite(context.Background(), "INSERT INTO binary_outputs(name,kind,metadata_json,content) VALUES(?,'import_archive','{}',?)", name, data); err != nil {
		return err
	}
	if err = os.Remove(path); err != nil {
		return err
	}
	m.updateJob(id, func(job *TransferJob) {
		job.Artifact = "sqlite-blob:" + name
		job.DownloadAvailable = true
		job.NextAction = "download the validated archive, stop the bot, then use datactl restore-files; validation alone does not modify live data"
	})
	return nil
}

func (m *TransferManager) cleanupTemporaryDirs() {
	if m.persistence == nil {
		return
	}
	for _, dir := range []string{m.importDir, m.exportDir, m.root} {
		resolved, err := filepath.Abs(dir)
		base, _ := filepath.Abs(os.TempDir())
		if err == nil && strings.HasPrefix(strings.ToLower(resolved), strings.ToLower(base)+string(os.PathSeparator)) {
			_ = os.Remove(resolved)
		}
	}
}
