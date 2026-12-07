package system

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// passwordAlphabet は生成するパスワードに使う文字。
//
// 引用符・バックスラッシュ・空白を含めない。SQL や shell へ渡す際の
// エスケープを考えなくて済むようにするためで、長さで強度を確保する。
const passwordAlphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

// PasswordLength は生成するパスワードの長さ。
const PasswordLength = 48

// NewPassword は暗号論的乱数からパスワードを作る。
func NewPassword() (string, error) {
	b := make([]byte, PasswordLength)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	for i := range b {
		b[i] = passwordAlphabet[int(b[i])%len(passwordAlphabet)]
	}
	return string(b), nil
}

// Vault は age で暗号化した秘密の置き場所。
//
// 暗号化はライブラリで行う。外部コマンドを持たないので、値が argv や
// 別プロセスへ渡ることが構造として起こらない。
//
// yunirun が生成する秘密 (DB パスワード) はマシンの外に出る必要が無いので
// 人が管理しない。ホスト鍵に加えて管理者鍵にも暗号化しておき、ホストを
// 失っても復旧できるようにする。
type Vault struct {
	Dir            string
	HostKeyPath    string   // 後方互換用。HostKeyPaths が空のとき使う。
	HostKeyPaths   []string // ローリングローテーション用の複数鍵パス。
	HostRecipient  string
	AdminRecipient string
}

// hostKeyPaths は復号に使う鍵パスを返す。
//
// HostKeyPaths が空なら HostKeyPath を使う。後方互換のため。
func (v Vault) hostKeyPaths() []string {
	if len(v.HostKeyPaths) > 0 {
		return v.HostKeyPaths
	}
	if v.HostKeyPath != "" {
		return []string{v.HostKeyPath}
	}
	return nil
}

// Path は名前に対応する暗号文の位置を返す。
func (v Vault) Path(name string) string {
	return filepath.Join(v.Dir, name+".age")
}

// WriteFileAtomic は同一ディレクトリに一時ファイルを作ってから置換する。
//
// 既存ファイルが 0400 のままでも rename(2) で安全に差し替えられる。
// 先に os.Remove してから書き直すと、途中で失敗したときに秘密が消える。
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp, perm); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	ok = true
	return nil
}

// Put は値を暗号化して保存する。既にあれば何もしない。
//
// 冪等にしてあるのは converge から繰り返し呼ばれるため。作り直すと
// DB 側のパスワードと食い違う。
func (v Vault) Put(ctx context.Context, name, value string) error {
	p := v.Path(name)
	if _, err := os.Stat(p); err == nil {
		return nil
	}
	return v.Replace(ctx, name, value)
}

// Replace は値を暗号化してアトミックに保存する。既存のファイルがあれば差し替える。
func (v Vault) Replace(ctx context.Context, name, value string) error {
	if err := os.MkdirAll(v.Dir, 0o700); err != nil {
		return err
	}
	out, err := Encrypt(value, v.HostRecipient, v.AdminRecipient)
	if err != nil {
		return fmt.Errorf("%s の暗号化に失敗しました: %w", name, err)
	}
	// 生成物は root のみ。読ませたい相手には materialize 側で権限を付ける。
	return WriteFileAtomic(v.Path(name), out, 0o400)
}

// Get は復号した値を返す。
func (v Vault) Get(ctx context.Context, name string) (string, error) {
	b, err := os.ReadFile(v.Path(name))
	if err != nil {
		return "", err
	}
	out, err := DecryptMulti(b, v.hostKeyPaths()...)
	if err != nil {
		return "", fmt.Errorf("%s の復号に失敗しました: %w", name, err)
	}
	return string(out), nil
}

// Rekey は Dir 配下の全 .age ファイルを復号して再暗号化する。
//
// ローリングローテーションの中間ステップ。旧鍵で暗号化されたものを新鍵の
// 宛先に切り替える。HostRecipient と AdminRecipient に向けて暗号化し直す。
func (v Vault) Rekey(ctx context.Context, dryRun bool) ([]string, error) {
	ents, err := os.ReadDir(v.Dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	var rekeyedFiles []string
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".age") {
			continue
		}
		p := filepath.Join(v.Dir, e.Name())
		ct, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		plain, err := DecryptMulti(ct, v.hostKeyPaths()...)
		if err != nil {
			return nil, fmt.Errorf("%s の復号に失敗しました: %w", e.Name(), err)
		}
		if dryRun {
			rekeyedFiles = append(rekeyedFiles, p)
			continue
		}
		out, err := Encrypt(string(plain), v.HostRecipient, v.AdminRecipient)
		if err != nil {
			return nil, fmt.Errorf("%s の再暗号化に失敗しました: %w", e.Name(), err)
		}
		if err := WriteFileAtomic(p, out, 0o400); err != nil {
			return nil, err
		}
		rekeyedFiles = append(rekeyedFiles, p)
	}
	return rekeyedFiles, nil
}
