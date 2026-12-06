package api

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestWriteWikiZipExcludesClaimsHiddenAndSymlinks(t *testing.T) {
	wikiDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(wikiDir, "architecture"), 0o755)
	_ = os.MkdirAll(filepath.Join(wikiDir, ".claims"), 0o755)
	_ = os.MkdirAll(filepath.Join(wikiDir, "knowledge"), 0o755)
	_ = os.WriteFile(filepath.Join(wikiDir, "quickstart.md"), []byte("# Quickstart\n"), 0o644)
	_ = os.WriteFile(filepath.Join(wikiDir, "architecture", "core.md"), []byte("# Core\n"), 0o644)
	_ = os.WriteFile(filepath.Join(wikiDir, "knowledge", "sop.md"), []byte("# SOP\n"), 0o644)
	_ = os.WriteFile(filepath.Join(wikiDir, ".claims", "core.json"), []byte("{}"), 0o644)
	_ = os.Symlink("/etc/hosts", filepath.Join(wikiDir, "leak.md"))

	var buf bytes.Buffer
	if err := writeWikiZip(&buf, wikiDir); err != nil {
		t.Fatalf("writeWikiZip failed: %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatalf("open zip: %v", err)
	}
	names := map[string]bool{}
	for _, f := range zr.File {
		names[f.Name] = true
	}
	if !names["quickstart.md"] || !names["architecture/core.md"] || !names["knowledge/sop.md"] {
		t.Fatalf("expected markdown files in zip, got %+v", names)
	}
	if names[".claims/core.json"] || names["leak.md"] {
		t.Fatalf("must exclude .claims and symlinks, got %+v", names)
	}
}

