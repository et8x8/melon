package knowledge

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRecordRefusesSymlinkedRawDir(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	_ = os.MkdirAll(filepath.Join(root, "knowledge"), 0o755)
	if err := os.Symlink(outside, filepath.Join(root, "knowledge", "raw")); err != nil {
		t.Fatal(err)
	}
	if _, err := Record(root, Meta{Source: "worker"}, "x"); err == nil {
		t.Fatal("raw/ がリンクなら書き込まない")
	}
	if es, _ := os.ReadDir(outside); len(es) != 0 {
		t.Fatal("リンク先に書き込んではいけない")
	}
	root2 := t.TempDir()
	if f, err := Record(root2, Meta{Source: "commander"}, "学び"); err != nil || len(ListRaw(root2)) != 1 || f == "" {
		t.Fatalf("%v", err)
	}
}
