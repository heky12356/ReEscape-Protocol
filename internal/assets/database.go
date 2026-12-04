package assets

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sync/atomic"

	"project-yume/internal/storage"
)

var assetPersistence atomic.Pointer[storage.Persistence]

func SetPersistence(p *storage.Persistence) { assetPersistence.Store(p) }

func saveDatabaseAsset(p *storage.Persistence, request SaveImageAssetRequest, data []byte, contentType string) (SaveImageAssetResult, error) {
	asset := normalizeImageAsset(ImageAsset{ID: request.ID, File: "sqlite:" + request.ID, Title: request.Title, Description: request.Description, Tags: request.Tags, Enabled: true})
	if asset.Title == "" {
		asset.Title = asset.ID
	}
	metadata, _ := json.Marshal(asset)
	query := `INSERT INTO binary_outputs(name,kind,metadata_json,content) VALUES(?,?,?,?)`
	if request.Overwrite {
		query += ` ON CONFLICT(name) DO UPDATE SET metadata_json=excluded.metadata_json,content=excluded.content`
	}
	if _, err := p.ExecWrite(context.Background(), query, "image:"+request.ID, "image", string(metadata), data); err != nil {
		return SaveImageAssetResult{}, fmt.Errorf("store image in SQLite: %w", err)
	}
	return SaveImageAssetResult{Asset: asset, Bytes: int64(len(data)), ContentType: contentType}, nil
}

func databaseAssets(db *sql.DB) ([]ImageAsset, error) {
	rows, err := db.Query("SELECT metadata_json FROM binary_outputs WHERE kind='image' ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	assets := []ImageAsset{}
	for rows.Next() {
		var data []byte
		var asset ImageAsset
		if err = rows.Scan(&data); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(data, &asset); err != nil {
			return nil, err
		}
		assets = append(assets, asset)
	}
	return assets, rows.Err()
}

func databaseCQImage(id string) (string, error) {
	p := assetPersistence.Load()
	if p == nil {
		return "", fmt.Errorf("asset database unavailable")
	}
	var data []byte
	if err := p.Database().QueryRow("SELECT content FROM binary_outputs WHERE name=? AND kind='image'", "image:"+id).Scan(&data); err != nil {
		return "", err
	}
	return "base64://" + base64.StdEncoding.EncodeToString(data), nil
}
