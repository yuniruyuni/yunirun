package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/yuniruyuni/yunirun/internal/config"
	"github.com/yuniruyuni/yunirun/internal/system"
)

// runRekey は既存の暗号文を新しい宛先で再暗号化する。
//
// ローリングローテーションの中間ステップ。手順は:
//   1. 新鍵を追加して config に並べる
//   2. yunirun rekey で全暗号文を新鍵の宛先に切り替える
//   3. 旧鍵を config から外す
//
// こうすることで、切り替え中もどちらの鍵でも復号できる。
func runRekey(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("rekey", flag.ExitOnError)
	cfgPath := fs.String("config", config.DefaultPath, "設定ファイル")
	dryRun := fs.Bool("dry-run", false, "実際には書き換えない")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if os.Geteuid() != 0 {
		return fmt.Errorf("rekey は root で実行してください")
	}

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}

	hostRecipient, err := hostAgeRecipient(cfg)
	if err != nil {
		return err
	}

	hostKeyPaths := cfg.EffectiveHostKeyPaths()
	if len(hostKeyPaths) == 0 {
		return fmt.Errorf("hostKeyPath が設定されていません")
	}

	var total int

	// 各アプリの DB 秘密を rekey する。
	for _, name := range cfg.Names() {
		dir := filepath.Join(cfg.StateDir, "secrets", name)
		if _, err := os.Stat(dir); os.IsNotExist(err) {
			continue
		}
		vault := system.Vault{
			Dir:            dir,
			HostKeyPaths:   hostKeyPaths,
			HostRecipient:  hostRecipient,
			AdminRecipient: cfg.AdminRecipient,
		}
		files, err := vault.Rekey(ctx, *dryRun)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		for _, f := range files {
			fmt.Printf("  %s\n", f)
		}
		total += len(files)
	}

	// アプリ側の秘密 (appsecrets) も rekey する。
	secretsKeyPaths := cfg.EffectiveSecretsKeyPaths()
	if len(secretsKeyPaths) > 0 {
		rekeyedApps, err := rekeyAppSecrets(ctx, cfg, secretsKeyPaths, *dryRun)
		if err != nil {
			return err
		}
		total += rekeyedApps
	}

	verb := "rekey しました"
	if *dryRun {
		verb = "rekey します (dry-run)"
	}
	fmt.Printf("==> %d ファイルを%s\n", total, verb)
	return nil
}

// rekeyAppSecrets はアプリ側の秘密を新しい宛先で再暗号化する。
//
// アプリの秘密は armor 形式で保存されているため、復号して再暗号化する。
// 再暗号化の宛先は secretsKeyPaths の先頭鍵から導く公開鍵。
func rekeyAppSecrets(ctx context.Context, cfg *config.Config, keyPaths []string, dryRun bool) (int, error) {
	// 再暗号化の宛先は先頭の鍵から導く。
	newRecipient, err := system.Recipient(keyPaths[0])
	if err != nil {
		return 0, fmt.Errorf("新しい秘密鍵から公開鍵を導けません: %w", err)
	}

	var total int
	for _, name := range cfg.Names() {
		dir := filepath.Join(cfg.StateDir, "appsecrets", name)
		ents, err := os.ReadDir(dir)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return 0, err
		}
		for _, e := range ents {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".age") {
				continue
			}
			p := filepath.Join(dir, e.Name())
			ct, err := os.ReadFile(p)
			if err != nil {
				return 0, err
			}
			plain, err := system.DecryptMulti(ct, keyPaths...)
			if err != nil {
				return 0, fmt.Errorf("%s/%s の復号に失敗しました: %w", name, e.Name(), err)
			}
			if dryRun {
				fmt.Printf("  %s\n", p)
				total++
				continue
			}
			// アプリの秘密は armor 形式で保存する。アプリの作者が age -a で
			// 作ったものと同じ形式を維持する。
			out, err := system.Encrypt(string(plain), newRecipient)
			if err != nil {
				return 0, fmt.Errorf("%s/%s の再暗号化に失敗しました: %w", name, e.Name(), err)
			}
			if err := os.Remove(p); err != nil {
				return 0, err
			}
			if err := os.WriteFile(p, out, 0o400); err != nil {
				return 0, err
			}
			fmt.Printf("  %s\n", p)
			total++
		}
	}
	return total, nil
}
