package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/yuniruyuni/yunirun/internal/alloc"
	"github.com/yuniruyuni/yunirun/internal/config"
	"github.com/yuniruyuni/yunirun/internal/system"
)

// runRotateDBPasswords は DB のパスワードを入れ替える。
//
// 新しいランダムパスワードを生成し、PostgreSQL の ALTER ROLE で反映し、
// 金庫に再保存し、env ファイルを書き直す。最後にアプリのコンテナを再起動
// して新しいパスワードが使われるようにする。
func runRotateDBPasswords(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("rotate-db-passwords", flag.ExitOnError)
	cfgPath := fs.String("config", config.DefaultPath, "設定ファイル")
	appFlag := fs.String("app", "", "特定のアプリだけ対象にする")
	dryRun := fs.Bool("dry-run", false, "実際には変更しない")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if os.Geteuid() != 0 {
		return fmt.Errorf("rotate-db-passwords は root で実行してください")
	}

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}

	hostRecipient, err := hostAgeRecipient(cfg)
	if err != nil {
		return err
	}

	ledger, err := alloc.LoadLedger(cfg.LedgerPath())
	if err != nil {
		return err
	}

	r := system.ExecRunner{}
	var rotated int

	for _, name := range cfg.Names() {
		if *appFlag != "" && name != *appFlag {
			continue
		}
		m, err := loadManifest(cfg, name)
		if err != nil {
			return err
		}
		if !m.App.Database {
			continue
		}
		a, ok := ledger.Entries[name]
		if !ok {
			fmt.Fprintf(os.Stderr, "--- %s: 台帳に割り当てが無い (skip)\n", name)
			continue
		}

		names := dbNamesFor(name, m)
		vault := system.Vault{
			Dir:            filepath.Join(cfg.StateDir, "secrets", name),
			HostKeyPath:    cfg.HostKeyPath,
			HostKeyPaths:   cfg.EffectiveHostKeyPaths(),
			HostRecipient:  hostRecipient,
			AdminRecipient: cfg.AdminRecipient,
		}

		// owner のパスワードを読む。DB への接続に要る。
		ownerPW, err := vault.Get(ctx, names.SecretName("owner"))
		if err != nil {
			return fmt.Errorf("%s: owner パスワードの読み取りに失敗: %w", name, err)
		}

		// 新しい app パスワードを生成する。
		newAppPW, err := system.NewPassword()
		if err != nil {
			return err
		}

		if *dryRun {
			fmt.Printf("  %s: app パスワードを入れ替えます (dry-run)\n", name)
			rotated++
			continue
		}

		// PostgreSQL 側を更新する。
		conn := system.Conn{
			SocketDir: filepath.Join(cfg.DatabaseDir(), name, "sock"),
			Owner:     names.Owner,
			Password:  ownerPW,
		}
		sql := fmt.Sprintf("ALTER ROLE \"%s\" WITH PASSWORD '%s';", names.App, newAppPW)
		if _, err := r.RunEnv(ctx, []byte(sql), []string{"PGPASSWORD=" + ownerPW},
			"psql", "-v", "ON_ERROR_STOP=1",
			"-h", conn.SocketDir, "-U", conn.Owner, "-d", names.Database); err != nil {
			return fmt.Errorf("%s: ALTER ROLE に失敗: %w", name, err)
		}

		// 金庫の暗号文を入れ替える。既存を消してから新しく書く。
		secretPath := vault.Path(names.SecretName("app"))
		if err := os.Remove(secretPath); err != nil && !os.IsNotExist(err) {
			return err
		}
		if err := vault.Put(ctx, names.SecretName("app"), newAppPW); err != nil {
			return fmt.Errorf("%s: 金庫への保存に失敗: %w", name, err)
		}

		// env ファイルを書き直す。
		runtimeEnv := cfg.EnvPath(name, "runtime.env")
		runtimeEnvVars := map[string]string{"DB_PASSWORD": newAppPW}
		// アプリの秘密があれば一緒に書く。
		appSecrets, err := loadAppSecrets(cfg, name)
		if err != nil {
			return fmt.Errorf("%s: アプリの秘密の読み取りに失敗: %w", name, err)
		}
		for k, v := range appSecrets {
			runtimeEnvVars[k] = v
		}
		if err := writeEnvFile(runtimeEnv, runtimeEnvVars, a.UID, a.GID); err != nil {
			return fmt.Errorf("%s: env ファイルの書き出しに失敗: %w", name, err)
		}

		// アプリのコンテナを再起動する。
		user := alloc.User(name)
		for _, color := range []string{"blue", "green"} {
			unit := fmt.Sprintf("%s-%s.service", name, color)
			if _, err := r.Run(ctx, nil, "systemctl", "--user", "-M",
				fmt.Sprintf("%s@", user), "restart", unit); err != nil {
				// 動いていないものを再起動しても失敗するが、致命的ではない。
				fmt.Fprintf(os.Stderr, "--- %s: %s の再起動をスキップ: %v\n", name, unit, err)
			}
		}

		fmt.Printf("==> %s: app パスワードを入れ替えました\n", name)
		rotated++
	}

	if *dryRun {
		fmt.Printf("==> %d アプリのパスワードを入れ替えます (dry-run)\n", rotated)
	} else {
		fmt.Printf("==> %d アプリのパスワードを入れ替えました\n", rotated)
	}
	return nil
}

