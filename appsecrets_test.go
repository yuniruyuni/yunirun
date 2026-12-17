package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/yuniruyuni/yunirun/internal/config"
	"github.com/yuniruyuni/yunirun/internal/system"
)

const armored = "-----BEGIN AGE ENCRYPTED FILE-----\nYWJj\n-----END AGE ENCRYPTED FILE-----\n"

// 名前は暗号文のファイル名からそのまま作る。区切り文字を通すと、保存先の外を
// 指す名前が書けてしまう。
func TestSecretNameRejectsAnythingThatCouldEscapeTheStore(t *testing.T) {
	for _, bad := range []string{
		"../../etc/passwd", "a/b", "lower", "", "WITH SPACE", "WITH-DASH", "1LEADING",
	} {
		if err := checkSecretName(bad); err == nil {
			t.Fatalf("通してはいけない名前を通した: %q", bad)
		}
	}
	for _, ok := range []string{"A", "BETTER_AUTH_SECRET", "DB_PASSWORD2"} {
		if err := checkSecretName(ok); err != nil {
			t.Fatalf("使える名前を拒んだ: %q (%v)", ok, err)
		}
	}
}

// 復号は converge まで行わないので、受け取った時点で中身は確かめられない。
// せめて age の暗号文でないものは入口で弾く。
func TestSecretBodyMustLookLikeAgeCiphertext(t *testing.T) {
	if err := checkSecretBody("X", []byte("plain value")); err == nil {
		t.Fatal("平文を通した")
	}
	if err := checkSecretBody("X", []byte(armored)); err != nil {
		t.Fatalf("armor 形式を拒んだ: %v", err)
	}
}

func secretFixture(t *testing.T) (*config.Config, []byte) {
	t.Helper()
	useTempRuntimeDir(t)
	key := newTestIdentity(t)
	body, err := system.EncryptArmor("test-value", key.pub)
	if err != nil {
		t.Fatal(err)
	}
	return &config.Config{StateDir: t.TempDir(), SecretsKeyPath: key.path}, body
}

func TestReplaceSecretSetRestoresPreviousOnRenameFailure(t *testing.T) {
	base := t.TempDir()
	dst := filepath.Join(base, "current")
	if err := os.Mkdir(dst, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := replaceSecretSet(filepath.Join(base, "missing"), dst); err == nil {
		t.Fatal("存在しない一式に差し替えられた")
	}
	if _, err := os.Stat(dst); err != nil {
		t.Fatalf("旧版を復元できない: %v", err)
	}
}

func TestWrongRecipientRejectsWholeSetAndPreservesPreviousSecrets(t *testing.T) {
	cfg, body := secretFixture(t)
	if err := os.MkdirAll(inboxDir("beta"), 0o700); err != nil {
		t.Fatal(err)
	}
	save := func(secrets map[string]string) {
		t.Helper()
		if err := saveSecrets(cfg, "beta", secrets); err != nil {
			t.Fatal(err)
		}
	}
	save(map[string]string{"OLD": string(body)})
	if _, err := adoptAppSecrets(cfg, "beta"); err != nil {
		t.Fatal(err)
	}
	wrong, err := system.EncryptArmor("wrong-value", newTestIdentity(t).pub)
	if err != nil {
		t.Fatal(err)
	}
	save(map[string]string{"NEW": string(body), "TOKEN": string(wrong)})
	if _, err := adoptAppSecrets(cfg, "beta"); err == nil {
		t.Fatal("別の鍵宛ての暗号文を受け入れた")
	}
	old, err := loadAppSecrets(cfg, "beta")
	if err != nil || len(old) != 1 || old["OLD"] != "test-value" {
		t.Fatalf("前回の一式を復号できない: %v", err)
	}
	save(map[string]string{"NEW": string(body)})
	if err := saveSecrets(cfg, "beta", map[string]string{"BAD": "plain"}); err == nil {
		t.Fatal("平文を受け入れた")
	}
	got, err := adoptAppSecrets(cfg, "beta")
	if err != nil || len(got) != 1 || got["NEW"] != "test-value" {
		t.Fatalf("正常な再送分を引き取れない: %v", err)
	}
}

// deploy が置いたものを converge が引き取る。inbox は tmpfs なので、引き取り先は
// 再起動を跨いで残らなければならない。
func TestAdoptAppSecretsSurvivesTheInboxBeingLost(t *testing.T) {
	cfg, body := secretFixture(t)

	src := inboxSecretsDir("beta")
	if err := os.MkdirAll(src, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "TOKEN.age"), body, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := adoptAppSecrets(cfg, "beta"); err != nil {
		t.Fatal(err)
	}
	stored := filepath.Join(appSecretsDir(cfg, "beta"), "TOKEN.age")
	if _, err := os.Stat(stored); err != nil {
		t.Fatalf("引き取れていない: %v", err)
	}

	// inbox が消えても引き取り済みのものは残る。
	if err := os.RemoveAll(src); err != nil {
		t.Fatal(err)
	}
	if _, err := adoptAppSecrets(cfg, "beta"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stored); err != nil {
		t.Fatalf("inbox の消失で失われた: %v", err)
	}
}

// アプリ側で秘密を消したら、ホスト側からも消えてほしい。差分で足すだけだと
// 消したはずの値が環境変数に残り続ける。
func TestAdoptAppSecretsReplacesTheWholeSet(t *testing.T) {
	cfg, body := secretFixture(t)

	src := inboxSecretsDir("beta")
	write := func(names ...string) {
		if err := os.RemoveAll(src); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(src, 0o700); err != nil {
			t.Fatal(err)
		}
		for _, n := range names {
			if err := os.WriteFile(filepath.Join(src, n+".age"), body, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}

	write("OLD", "KEPT")
	if _, err := adoptAppSecrets(cfg, "beta"); err != nil {
		t.Fatal(err)
	}
	write("KEPT")
	if _, err := adoptAppSecrets(cfg, "beta"); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(appSecretsDir(cfg, "beta"), "OLD.age")); !os.IsNotExist(err) {
		t.Fatal("消したはずの秘密が残っている")
	}
	if _, err := os.Stat(filepath.Join(appSecretsDir(cfg, "beta"), "KEPT.age")); err != nil {
		t.Fatalf("残すべき秘密が消えた: %v", err)
	}
}

// 壊れたものが一つでもあれば、引き取り自体を止める。一部だけ新しいという
// 状態にすると、どの値が効いているのか分からなくなる。
func TestAdoptAppSecretsKeepsTheOldSetWhenSomethingIsBroken(t *testing.T) {
	cfg, body := secretFixture(t)

	src := inboxSecretsDir("beta")
	if err := os.MkdirAll(src, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "GOOD.age"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := adoptAppSecrets(cfg, "beta"); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(src, "BAD.age"), []byte("not age"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := adoptAppSecrets(cfg, "beta"); err == nil {
		t.Fatal("壊れた暗号文を受け入れた")
	}
	if _, err := os.Stat(filepath.Join(appSecretsDir(cfg, "beta"), "GOOD.age")); err != nil {
		t.Fatalf("既存の秘密が失われた: %v", err)
	}
}
