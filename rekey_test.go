package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"filippo.io/age"
	"github.com/yuniruyuni/yunirun/internal/system"
)

// rekey は旧鍵で暗号化されたものを新鍵の宛先で再暗号化する。
// 旧鍵で暗号化 → 新旧両方を渡して rekey → 新鍵だけで復号できること。
func TestVaultRekeyReencryptsToNewRecipient(t *testing.T) {
	oldKey := newTestIdentity(t)
	newKey := newTestIdentity(t)

	dir := t.TempDir()
	// 旧鍵で暗号化する。
	oldVault := system.Vault{
		Dir:           dir,
		HostKeyPaths:  []string{oldKey.path},
		HostRecipient: oldKey.pub,
	}
	if err := oldVault.Put(context.Background(), "secret1", "value1"); err != nil {
		t.Fatal(err)
	}

	// 新鍵の宛先で rekey する。復号には新旧両方を使う。
	rekeyVault := system.Vault{
		Dir:           dir,
		HostKeyPaths:  []string{oldKey.path, newKey.path},
		HostRecipient: newKey.pub,
	}
	files, err := rekeyVault.Rekey(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 {
		t.Fatalf("rekey したファイル数が想定と違う: %d", len(files))
	}

	// 新鍵だけで復号できること。
	ct, err := os.ReadFile(filepath.Join(dir, "secret1.age"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := system.DecryptMulti(ct, newKey.path)
	if err != nil {
		t.Fatalf("新鍵で復号できない: %v", err)
	}
	if string(got) != "value1" {
		t.Fatalf("復号した値が違う: %q", got)
	}
}

// dry-run では実際に書き換えない。
func TestVaultRekeyDryRunDoesNotWrite(t *testing.T) {
	key := newTestIdentity(t)
	dir := t.TempDir()
	vault := system.Vault{
		Dir:           dir,
		HostKeyPaths:  []string{key.path},
		HostRecipient: key.pub,
	}
	if err := vault.Put(context.Background(), "x", "v"); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(filepath.Join(dir, "x.age"))

	files, err := vault.Rekey(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 {
		t.Fatalf("ファイル数: %d", len(files))
	}
	after, _ := os.ReadFile(filepath.Join(dir, "x.age"))
	if string(before) != string(after) {
		t.Fatal("dry-run なのに書き換わった")
	}
}

type testIdentity struct {
	path string
	pub  string
}

func newTestIdentity(t *testing.T) testIdentity {
	t.Helper()
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "key.txt")
	if err := os.WriteFile(p, []byte(id.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return testIdentity{path: p, pub: id.Recipient().String()}
}
