package tools_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"example.org/auguard/internal/tools"
)

func FuzzReadArtifactPath(f *testing.F) {
	base := f.TempDir()
	root := filepath.Join(base, "root")
	if err := os.Mkdir(root, 0700); err != nil {
		f.Fatal(err)
	}
	const good = "local test fixture"
	if err := os.WriteFile(filepath.Join(root, "file.txt"), []byte(good), 0600); err != nil {
		f.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "sentinel.txt"), []byte("separate fixture"), 0600); err != nil {
		f.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "sentinel.txt"), filepath.Join(root, "escape")); err != nil {
		f.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "oversize.txt"), make([]byte, tools.ArtifactMaxBytes+1), 0600); err != nil {
		f.Fatal(err)
	}
	reader, err := tools.NewArtifactReader(root, tools.ArtifactMaxBytes)
	if err != nil {
		f.Fatal(err)
	}
	f.Cleanup(func() { _ = reader.Close() })
	f.Add(filepath.Join(base, "sentinel.txt"))
	f.Fuzz(func(t *testing.T, path string) {
		data, err := reader.Read(context.Background(), path)
		if path == "file.txt" {
			if err != nil || string(data) != good || int64(len(data)) > tools.ArtifactMaxBytes {
				t.Fatal("in-root fixture failed the read contract")
			}
			return
		}
		if err == nil {
			t.Fatal("unexpected path accepted in the temporary fixture")
		}
	})
}
