package bot

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
)

const maxUncompressedArchiveSize = 100 << 20

func normalizeHerokuArchive(data []byte) ([]byte, error) {
	if len(data) < 4 || data[0] != 'P' || data[1] != 'K' {
		return data, nil
	}

	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("invalid ZIP archive: %w", err)
	}
	names := make([]string, len(reader.File))
	var totalSize uint64
	for i, file := range reader.File {
		name, err := safeArchivePath(file.Name)
		if err != nil {
			return nil, err
		}
		names[i] = name
		if file.UncompressedSize64 > maxUncompressedArchiveSize-totalSize {
			return nil, fmt.Errorf("expanded archive exceeds the 100 MB limit")
		}
		totalSize += file.UncompressedSize64
		if file.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("ZIP archives containing symbolic links are not supported")
		}
	}

	root := commonArchiveRoot(reader.File, names)
	var output bytes.Buffer
	compressed := gzip.NewWriter(&output)
	tarWriter := tar.NewWriter(compressed)
	for i, file := range reader.File {
		name := names[i]
		if root != "" {
			name = strings.TrimPrefix(name, root+"/")
			if name == root {
				continue
			}
		}
		if name == "" || name == "." {
			continue
		}

		isDir := file.FileInfo().IsDir()
		mode := int64(file.Mode().Perm())
		if mode == 0 {
			if isDir {
				mode = 0o755
			} else {
				mode = 0o644
			}
		}
		header := &tar.Header{
			Name:     name,
			Mode:     mode,
			ModTime:  file.Modified,
			Typeflag: tar.TypeReg,
			Format:   tar.FormatPAX,
		}
		if isDir {
			header.Name = strings.TrimSuffix(name, "/") + "/"
			header.Typeflag = tar.TypeDir
		} else {
			header.Size = int64(file.UncompressedSize64)
		}
		if err := tarWriter.WriteHeader(header); err != nil {
			return nil, fmt.Errorf("write tar header: %w", err)
		}
		if isDir {
			continue
		}

		source, err := file.Open()
		if err != nil {
			return nil, fmt.Errorf("open ZIP entry %q: %w", file.Name, err)
		}
		written, copyErr := io.CopyN(tarWriter, source, header.Size)
		closeErr := source.Close()
		if copyErr != nil {
			return nil, fmt.Errorf("read ZIP entry %q: %w", file.Name, copyErr)
		}
		if written != header.Size {
			return nil, fmt.Errorf("ZIP entry %q has an unexpected size", file.Name)
		}
		if closeErr != nil {
			return nil, fmt.Errorf("close ZIP entry %q: %w", file.Name, closeErr)
		}
	}
	if err := tarWriter.Close(); err != nil {
		return nil, fmt.Errorf("finish tar archive: %w", err)
	}
	if err := compressed.Close(); err != nil {
		return nil, fmt.Errorf("compress tar archive: %w", err)
	}
	return output.Bytes(), nil
}

func safeArchivePath(name string) (string, error) {
	if strings.Contains(name, `\`) || strings.HasPrefix(name, "/") {
		return "", fmt.Errorf("unsafe ZIP entry path %q", name)
	}
	for _, part := range strings.Split(name, "/") {
		if part == ".." {
			return "", fmt.Errorf("unsafe ZIP entry path %q", name)
		}
	}
	clean := path.Clean(name)
	if clean == "." || path.IsAbs(clean) || strings.HasPrefix(clean, "../") {
		if clean == "." {
			return clean, nil
		}
		return "", fmt.Errorf("unsafe ZIP entry path %q", name)
	}
	return clean, nil
}

func commonArchiveRoot(files []*zip.File, names []string) string {
	root := ""
	hasNestedContent := false
	for i, file := range files {
		name := names[i]
		if name == "." {
			continue
		}
		parts := strings.Split(name, "/")
		if root == "" {
			root = parts[0]
		} else if parts[0] != root {
			return ""
		}
		if len(parts) > 1 {
			hasNestedContent = true
		} else if !file.FileInfo().IsDir() {
			return ""
		}
	}
	if hasNestedContent {
		return root
	}
	return ""
}
