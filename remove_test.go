package main

import (
	"os"
	"path/filepath"
	"testing"
)

// --drop-data を付けたときだけ消す。中身はアプリの利用者が置いたもので、
// 消す判断は中身を見てからでないとできない (DB と同じ扱い)。
func TestRemoveDropsTheDataDirectoryOnlyWhenAsked(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "drafts")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "upload.bin"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := retireDataDir(dir, true, os.Getuid(), os.Getgid()); err != nil {
		t.Fatal(err)
	}
	if exists(dir) {
		t.Fatal("消すよう指示したのに残っている")
	}
}

// 残すときは最上段を root 専用に戻す。台帳から外した uid は次のアプリへ
// 振り直されうるので、旧アプリのファイルが読めてしまう。
func TestRemoveKeepsTheDataDirectoryButTakesItBack(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "drafts")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "upload.bin"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := retireDataDir(dir, false, os.Getuid(), os.Getgid()); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("消している: %v", err)
	}
	if fi.Mode().Perm() != 0o700 {
		t.Fatalf("root 専用になっていない: %v", fi.Mode())
	}
	if _, err := os.Stat(filepath.Join(dir, "upload.bin")); err != nil {
		t.Fatalf("中身が消えた: %v", err)
	}
}
