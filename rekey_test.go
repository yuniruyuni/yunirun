package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"
	"github.com/yuniruyuni/yunirun/internal/alloc"
	"github.com/yuniruyuni/yunirun/internal/config"
	"github.com/yuniruyuni/yunirun/internal/manifest"
	"github.com/yuniruyuni/yunirun/internal/render"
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

func TestHostAgeRecipientPrefersHostKeyPaths(t *testing.T) {
	oldKey := newTestIdentity(t)
	newKey := newTestIdentity(t)

	cfg := &config.Config{
		HostKeyPath:  oldKey.path,
		HostKeyPaths: []string{newKey.path, oldKey.path},
	}
	got, err := hostAgeRecipient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got != newKey.pub {
		t.Fatalf("HostKeyPaths の先頭鍵を使うべき: got %q want %q", got, newKey.pub)
	}
}

func TestVaultReplaceUpdatesExistingSecret(t *testing.T) {
	key := newTestIdentity(t)
	v := system.Vault{
		Dir:           t.TempDir(),
		HostKeyPaths:  []string{key.path},
		HostRecipient: key.pub,
	}
	if err := v.Put(context.Background(), "app", "pw1"); err != nil {
		t.Fatal(err)
	}
	if err := v.Replace(context.Background(), "app", "pw2"); err != nil {
		t.Fatal(err)
	}
	got, err := v.Get(context.Background(), "app")
	if err != nil {
		t.Fatal(err)
	}
	if got != "pw2" {
		t.Fatalf("差し替わっていない: %q", got)
	}
}

func TestRekeyAppSecretsPreservesArmorFormat(t *testing.T) {
	oldKey := newTestIdentity(t)
	newKey := newTestIdentity(t)
	stateDir := t.TempDir()
	appDir := filepath.Join(stateDir, "appsecrets", "demo")
	if err := os.MkdirAll(appDir, 0o700); err != nil {
		t.Fatal(err)
	}
	ct, err := system.EncryptArmor("token-val", oldKey.pub)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(appDir, "API_KEY.age")
	if err := os.WriteFile(p, ct, 0o400); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{
		StateDir: stateDir,
		Apps:     map[string]string{"demo": "owner/demo"},
	}
	n, err := rekeyAppSecrets(context.Background(), cfg, []string{newKey.path, oldKey.path}, false)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("件数が違う: %d", n)
	}
	out, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(out), ageArmorHeader) {
		t.Fatalf("armor 形式になっていない: %q", out)
	}
	plain, err := system.DecryptMulti(out, newKey.path)
	if err != nil {
		t.Fatalf("新鍵で復号できない: %v", err)
	}
	if string(plain) != "token-val" {
		t.Fatalf("値が違う: %q", plain)
	}
}

func TestResetDBHealthcheckFailed(t *testing.T) {
	r := &recordingRunner{
		out: map[string]string{
			"podman": "abcdef1234567890\n",
		},
	}
	resetDBHealthcheckFailed(context.Background(), r, "systemd-post-db")

	if len(r.calls) != 2 {
		t.Fatalf("呼び出し回数が違う: %v", r.calls)
	}
	if got := strings.Join(r.calls[0], " "); got != "podman inspect --format {{.Id}} systemd-post-db" {
		t.Fatalf("1 回目: %q", got)
	}
	if got := strings.Join(r.calls[1], " "); got != "systemctl reset-failed abcdef1234567890-*.service" {
		t.Fatalf("2 回目: %q", got)
	}
}

func TestHAProxySingletonEmitsOnlyBlue(t *testing.T) {
	m, err := manifest.Parse([]byte(`{"app":{"singleton":true}}`))
	if err != nil {
		t.Fatal(err)
	}
	cfg := render.HAProxy([]render.App{{
		Name:     "bot",
		Alloc:    alloc.Alloc{Frontend: 8300, Blue: 8301, Green: 8302},
		Manifest: m,
	}})
	if !strings.Contains(cfg, "server blue 127.0.0.1:8301") {
		t.Fatalf("server blue が無い:\n%s", cfg)
	}
	if strings.Contains(cfg, "server green") {
		t.Fatalf("singleton なのに server green が出ている:\n%s", cfg)
	}
}

func TestStopInactiveColorsStopsRemovedUnits(t *testing.T) {
	r := &recordingRunner{}
	stopInactiveColors(context.Background(), r, "yunirun-bot", "bot", []string{"blue", "green"}, []string{"blue"})
	if len(r.calls) != 2 {
		t.Fatalf("呼び出し回数が違う: %v", r.calls)
	}
	if got := strings.Join(r.calls[0], " "); got != "systemctl --user -M yunirun-bot@ stop bot-green.service" {
		t.Fatalf("想定外のコマンド[0]: %q", got)
	}
	if got := strings.Join(r.calls[1], " "); got != "systemctl --user -M yunirun-bot@ reset-failed bot-green.service" {
		t.Fatalf("想定外のコマンド[1]: %q", got)
	}
}
