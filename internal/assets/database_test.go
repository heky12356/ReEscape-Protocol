package assets

import (
	"strings"
	"testing"

	"project-yume/internal/config"
	"project-yume/internal/storage"
)

func TestLearnedImagesAreDatabaseBlobsAndSurviveReload(t *testing.T) {
	p, err := storage.OpenPersistence(storage.PersistenceOptions{Backend: "sqlite", DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	SetDatabase(p.Database())
	defer SetDatabase(nil)
	cfg := config.GetConfig()
	old := cfg.ImageAssetIndexFile
	cfg.ImageAssetIndexFile = t.TempDir() + "/missing.json"
	defer func() { cfg.ImageAssetIndexFile = old }()
	result, err := saveDatabaseAsset(p.Database(), SaveImageAssetRequest{ID: "test-image", Title: "群表情"}, []byte("image-data"), "image/png")
	if err != nil {
		t.Fatal(err)
	}
	asset, err := LookupImageAsset("test-image")
	if err != nil || asset.File != result.Asset.File {
		t.Fatal(asset, err)
	}
	cq, err := ResolveImageAssetCQFile(asset)
	if err != nil || !strings.HasPrefix(cq, "base64://") {
		t.Fatal(cq, err)
	}
	if _, err = saveDatabaseAsset(p.Database(), SaveImageAssetRequest{ID: "test-image"}, []byte("duplicate"), "image/png"); err == nil {
		t.Fatal("duplicate overwrite was allowed")
	}
}
