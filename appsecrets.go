package main

// アプリ側の秘密。
//
// 値はアプリのリポジトリに secrets/<ENV_NAME>.age として置かれ、deploy が
// 暗号文のまま運ぶ。ファイル名がそのまま環境変数名の宣言を兼ねるので、
// マニフェストには列挙しない。
//
// これ以前は infra 側 (agenix) に置いてアプリは名前だけを宣言していた。秘密を
// 増やすたびに二つのリポジトリを跨ぐ必要があり、しかも deploy の時点で値が
// 揃っているかどうかを converge 側から知りようがなかった。

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/yuniruyuni/yunirun/internal/config"
	"github.com/yuniruyuni/yunirun/internal/system"
)

// envNameRE は環境変数名として許す形。
//
// 名前は暗号文のファイル名からそのまま作る。ここを緩めると、区切り文字を
// 含む名前が保存先の外を指せるようになる。
var envNameRE = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)

// age 暗号文の先頭として許す形式。
//
// 復号は converge の時点まで行わないので、受け取った時点では中身を確かめ
// られない。せめて「age の暗号文ではないもの」は入口で弾く。
// armor 形式とバイナリ形式の両方を受け付ける。
const ageArmorHeader = "-----BEGIN AGE ENCRYPTED FILE-----"
const ageBinaryHeader = "age-encryption.org/v1"

// appSecretsDir は暗号文を保存する場所。
//
// 永続領域に置く。deploy が運んでくるものなので、ここが消えると再起動後に
// 秘密を作り直せない。マニフェストと同じ理由。
func appSecretsDir(cfg *config.Config, app string) string {
	return filepath.Join(cfg.StateDir, "appsecrets", app)
}

// inboxSecretsDir は deploy が暗号文を置く場所。
func inboxSecretsDir(app string) string {
	return filepath.Join(inboxDir(app), "secrets")
}

// checkSecretName は環境変数名として使えるかを見る。
func checkSecretName(name string) error {
	if !envNameRE.MatchString(name) {
		return fmt.Errorf("秘密の名前に使えない文字が含まれています: %q", name)
	}
	return nil
}

// checkSecretBody は age の暗号文らしさを見る。
func checkSecretBody(name string, b []byte) error {
	trimmed := strings.TrimLeft(string(b), " \t\r\n")
	if !strings.HasPrefix(trimmed, ageArmorHeader) && !strings.HasPrefix(trimmed, ageBinaryHeader) {
		return fmt.Errorf("%s が age の暗号文ではありません", name)
	}
	return nil
}

// adoptAppSecrets は deploy が置いた暗号文を永続領域へ引き取る。
//
// inbox に secrets/ があるときは、そちらを正とする。アプリ側で秘密を消した
// ことを反映させたいので、差分ではなく総入れ替えにする。
//
// 引き取りは一時ディレクトリを作ってから差し替える。途中で失敗したときに、
// 一部だけ新しいという状態を残さないため。
func adoptAppSecrets(cfg *config.Config, app string) (map[string]string, error) {
	src := inboxSecretsDir(app)
	inbox, err := os.Open(src)
	if os.IsNotExist(err) {
		// deploy が運んでこなかった。既に引き取ってあるものを使う。
		return loadAppSecrets(cfg, app)
	}
	if err != nil {
		return nil, err
	}

	defer inbox.Close()
	ents, err := inbox.ReadDir(-1)
	if err != nil {
		return nil, err
	}

	dst := appSecretsDir(cfg, app)
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp(filepath.Dir(dst), ".new-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)

	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".age") {
			continue
		}
		name := strings.TrimSuffix(e.Name(), ".age")
		if err := checkSecretName(name); err != nil {
			return nil, err
		}
		b, err := os.ReadFile(filepath.Join(src, e.Name()))
		if err != nil {
			return nil, err
		}
		if err := checkSecretBody(name, b); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(tmp, name+".age"), b, 0o400); err != nil {
			return nil, err
		}
	}

	// 一覧取得とコピーの間に別の deploy が入れ替えたら、世代を混ぜずに止める。
	before, err := inbox.Stat()
	if err != nil {
		return nil, err
	}
	after, err := os.Stat(src)
	if err != nil {
		return nil, err
	}
	if !os.SameFile(before, after) {
		return nil, fmt.Errorf("%s の秘密が引き取り中に更新されました", app)
	}

	// 形式が正しくても宛先違いや破損はあり得る。検証した暗号文だけを
	// 保存し、同じ復号結果を env に使う。失敗時は旧版で成功扱いにしない。
	values, err := decryptAppSecrets(cfg, app, tmp)
	if err != nil {
		return nil, err
	}
	if err := replaceSecretSet(tmp, dst); err != nil {
		return nil, err
	}
	return values, nil
}

// 旧版を公開場所で一件ずつ消すと、別の収束が半端な一式を引き取ってしまう。
// 同じファイルシステムに退避してから入れ替え、失敗時には旧版を戻す。
func replaceSecretSet(tmp, dst string) error {
	backup := tmp + ".old"
	if err := os.Rename(dst, backup); err != nil {
		if os.IsNotExist(err) {
			return os.Rename(tmp, dst)
		}
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		if restoreErr := os.Rename(backup, dst); restoreErr != nil {
			return fmt.Errorf("秘密の更新失敗: %w (旧版 %s の復元にも失敗: %w)", err, backup, restoreErr)
		}
		return err
	}
	return os.RemoveAll(backup)
}

// loadAppSecrets は保存してある暗号文を復号して返す。
func loadAppSecrets(cfg *config.Config, app string) (map[string]string, error) {
	return decryptAppSecrets(cfg, app, appSecretsDir(cfg, app))
}

func decryptAppSecrets(cfg *config.Config, app, dir string) (map[string]string, error) {
	ents, err := os.ReadDir(dir)
	// 未配置は許すが、検証中の一時ディレクトリの消失は失敗とする。
	if os.IsNotExist(err) && dir == appSecretsDir(cfg, app) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	keys := cfg.EffectiveSecretsKeyPaths()
	out := map[string]string{}
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".age") {
			continue
		}
		name := strings.TrimSuffix(e.Name(), ".age")
		if len(keys) == 0 {
			return nil, fmt.Errorf("%s の秘密 %s を復号できません: secretsKeyPath が設定されていません", app, name)
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		v, err := system.DecryptMulti(b, keys...)
		if err != nil {
			return nil, fmt.Errorf("%s の秘密 %s を復号できません: %w", app, name, err)
		}
		// 末尾改行を落とす。エディタや echo が付けたものがそのまま環境変数へ
		// 入ると、認証などが静かに失敗する。
		out[name] = strings.TrimRight(string(v), "\r\n")
	}
	return out, nil
}
