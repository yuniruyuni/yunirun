package system

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"strings"

	"filippo.io/age"
	"filippo.io/age/armor"
)

// parseRecipient は公開鍵文字列から age.Recipient を返す。
// X25519（age1...）とポスト量子ハイブリッド（age1pq1...）の両方を受け付ける。
func parseRecipient(s string) (age.Recipient, error) {
	if strings.HasPrefix(s, "age1pq1") {
		return age.ParseHybridRecipient(s)
	}
	return age.ParseX25519Recipient(s)
}

// armorHeader は armor 形式の age 暗号文の先頭。
//
// yunirun 自身が作る暗号文は素のまま。armor を読めるようにしてあるのは、
// アプリの作者が `age -a` で作ったものを受け取るため。
const armorHeader = "-----BEGIN AGE ENCRYPTED FILE-----"

// Encrypt は値を宛先へ向けて暗号化する (素のバイナリ形式)。
//
// age(1) を呼ばずライブラリで行う。外部コマンドに依存しないことのほかに、
// 値がプロセス境界を越えないという利点がある。
func Encrypt(value string, recipients ...string) ([]byte, error) {
	return encrypt(value, false, recipients...)
}

// EncryptArmor は値を宛先へ向けて ASCII armor 形式で暗号化する。
//
// アプリの作者が `age -a` で作る秘密ファイルと同じ形式を維持したいときに使う。
func EncryptArmor(value string, recipients ...string) ([]byte, error) {
	return encrypt(value, true, recipients...)
}

func encrypt(value string, armored bool, recipients ...string) ([]byte, error) {
	var rs []age.Recipient
	for _, s := range recipients {
		if s == "" {
			continue
		}
		r, err := parseRecipient(s)
		if err != nil {
			return nil, fmt.Errorf("宛先 %s を解釈できません: %w", s, err)
		}
		rs = append(rs, r)
	}
	if len(rs) == 0 {
		return nil, fmt.Errorf("宛先がありません")
	}
	var buf bytes.Buffer
	var dst io.Writer = &buf
	var aw io.WriteCloser
	if armored {
		aw = armor.NewWriter(&buf)
		dst = aw
	}
	w, err := age.Encrypt(dst, rs...)
	if err != nil {
		return nil, err
	}
	if _, err := io.WriteString(w, value); err != nil {
		return nil, err
	}
	// Close で終端が書かれる。忘れると復号できない暗号文ができる。
	if err := w.Close(); err != nil {
		return nil, err
	}
	if aw != nil {
		if err := aw.Close(); err != nil {
			return nil, err
		}
	}
	return buf.Bytes(), nil
}

// Decrypt は鍵ファイルの identity で復号する。armor 形式も素の形式も読む。
func Decrypt(ciphertext []byte, keyPath string) ([]byte, error) {
	return DecryptMulti(ciphertext, keyPath)
}

// DecryptMulti は複数の鍵ファイルから identity を集めて復号する。
//
// ローリングローテーション中は新旧の鍵が並行して存在する。どちらで暗号化
// されたか分からないので、全鍵を渡して age に選ばせる。
func DecryptMulti(ciphertext []byte, keyPaths ...string) ([]byte, error) {
	var ids []age.Identity
	for _, p := range keyPaths {
		if p == "" {
			continue
		}
		got, err := Identities(p)
		if err != nil {
			return nil, err
		}
		ids = append(ids, got...)
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("鍵がありません")
	}
	var src io.Reader = bytes.NewReader(ciphertext)
	if strings.HasPrefix(strings.TrimLeft(string(ciphertext), " \t\r\n"), armorHeader) {
		src = armor.NewReader(src)
	}
	r, err := age.Decrypt(src, ids...)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(r)
}

// Identities は鍵ファイルを読む。
func Identities(keyPath string) ([]age.Identity, error) {
	f, err := os.Open(keyPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	ids, err := age.ParseIdentities(f)
	if err != nil {
		return nil, fmt.Errorf("%s を鍵として読めません: %w", keyPath, err)
	}
	return ids, nil
}

// Recipient は鍵ファイルから対応する公開鍵を導く。age-keygen -y にあたる。
func Recipient(keyPath string) (string, error) {
	ids, err := Identities(keyPath)
	if err != nil {
		return "", err
	}
	for _, id := range ids {
		switch x := id.(type) {
		case *age.HybridIdentity:
			return x.Recipient().String(), nil
		case *age.X25519Identity:
			return x.Recipient().String(), nil
		}
	}
	return "", fmt.Errorf("%s に age の鍵がありません", keyPath)
}

// NewIdentity は新しい age のポスト量子ハイブリッド鍵を作り、
// identity ファイルの中身と公開鍵を返す。
//
// age-keygen に依存しなくなったので、新しいホストで鍵を用意する手段として要る。
func NewIdentity() (string, string, error) {
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		return "", "", err
	}
	pub := id.Recipient().String()
	body := fmt.Sprintf("# public key: %s\n%s\n", pub, id.String())
	return body, pub, nil
}
