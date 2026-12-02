package bot

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"testing"
)

func TestNormalizeHerokuArchiveConvertsZipAndStripsSingleRoot(t *testing.T) {
	var zipData bytes.Buffer
	writer := zip.NewWriter(&zipData)
	for name, content := range map[string]string{
		"project/Procfile":    "worker: bin/bot\n",
		"project/cmd/main.go": "package main\n",
	} {
		part, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(part, content); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	got, err := normalizeHerokuArchive(zipData.Bytes())
	if err != nil {
		t.Fatalf("normalizeHerokuArchive() error = %v", err)
	}
	gz, err := gzip.NewReader(bytes.NewReader(got))
	if err != nil {
		t.Fatalf("archive is not gzip-compressed: %v", err)
	}
	defer gz.Close()
	tarReader := tar.NewReader(gz)
	files := map[string]string{}
	for {
		header, err := tarReader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(tarReader)
		if err != nil {
			t.Fatal(err)
		}
		files[header.Name] = string(data)
	}
	if files["Procfile"] != "worker: bin/bot\n" || files["cmd/main.go"] != "package main\n" {
		t.Fatalf("archive entries = %#v; expected root-level Procfile and cmd/main.go", files)
	}
}

func TestNormalizeHerokuArchiveRejectsUnsafeZipPaths(t *testing.T) {
	var zipData bytes.Buffer
	writer := zip.NewWriter(&zipData)
	part, err := writer.Create("../outside.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(part, "unsafe")
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := normalizeHerokuArchive(zipData.Bytes()); err == nil {
		t.Fatal("expected path traversal entry to be rejected")
	}
}

func TestNormalizeHerokuArchiveRejectsSymlinks(t *testing.T) {
	var zipData bytes.Buffer
	writer := zip.NewWriter(&zipData)
	header := &zip.FileHeader{Name: "link"}
	header.SetMode(os.ModeSymlink | 0o777)
	part, err := writer.CreateHeader(header)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(part, "target")
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := normalizeHerokuArchive(zipData.Bytes()); err == nil {
		t.Fatal("expected symlink entry to be rejected")
	}
}

func TestNormalizeHerokuArchiveLeavesTarGzUntouched(t *testing.T) {
	input := []byte{0x1f, 0x8b, 0x08, 0x00}
	got, err := normalizeHerokuArchive(input)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, input) {
		t.Fatalf("non-ZIP archive changed: got %v, want %v", got, input)
	}
}
