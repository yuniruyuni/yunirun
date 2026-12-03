// Command yunirun は yuniruyuni.net の VPS 上でアプリを動かすデプロイシステム。
//
// converge はシステム側の宣言 (どのリポジトリを取り込むか) に実体を一致させる。
// deploy は各アプリの CI から呼ばれ、image の取得と入れ替えを行う。
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "install":
		err = runInstall(ctx, os.Args[2:])
	case "converge":
		err = runConverge(ctx, os.Args[2:])
	case "deploy":
		err = runDeploy(ctx, os.Args[2:])
	case "migrate":
		err = runMigrate(ctx, os.Args[2:])
	case "subids":
		err = runSubIDs(ctx, os.Args[2:])
	case "doctor":
		err = runDoctor(ctx, os.Args[2:])
	case "rename":
		err = runRename(ctx, os.Args[2:])
	case "remove":
		err = runRemove(ctx, os.Args[2:])
	case "databases":
		err = runDatabases(ctx, os.Args[2:])
	case "recipient":
		err = runRecipient(ctx, os.Args[2:])
	case "rekey":
		err = runRekey(ctx, os.Args[2:])
	case "rotate-db-passwords":
		err = runRotateDBPasswords(ctx, os.Args[2:])
	case "usage":
		err = runUsage(ctx, os.Args[2:])
	case "-h", "--help", "help":
		usage()
		return
	case "--version", "version":
		fmt.Println("yunirun", version)
		return
	default:
		fmt.Fprintf(os.Stderr, "不明なコマンド: %s\n\n", os.Args[1])
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "yunirun:", err)
		os.Exit(1)
	}
}

// version はビルド時に ldflags で埋める。
var version = "dev"

func usage() {
	fmt.Fprint(os.Stderr, `yunirun - VPS 上でコンテナ化したアプリを動かす

  yunirun install [--config PATH] [--from PATH] [--dry-run]
      NixOS 以外のホストへ据え付ける。root で実行する。
      unit・ディレクトリ・sudo の許可を置く。NixOS では宣言と競合するので
      断る。アプリを作るのは converge の仕事で、ここではやらない。

  yunirun converge [--config PATH]
      宣言されたアプリ一覧に実体を一致させる。root で実行する。
      ユーザ・DB・秘密・HAProxy 設定・コンテナ定義を収束させる。

  yunirun deploy <tag> [--app NAME]
      image を取得して blue/green を入れ替える。アプリのユーザで実行する。
      GHCR のトークンを標準入力から受け取る。

  yunirun migrate <app>
      schema を適用する。root で実行する。owner ロール (DDL) を使うため、
      deploy ユーザには実行させず systemd 経由で起動される。

  yunirun subids [--config PATH]
      台帳にあるアプリのユーザの subuid/subgid を /etc/subuid, /etc/subgid に
      戻す。root で実行する。NixOS の activation が呼ぶ (activation は
      このファイルを宣言から再生成し、yunirun の行を消すため)。

  yunirun doctor [--app NAME] [--list]
      yunirun が置いている前提が今の環境で成り立っているか確かめる。
      この仕組みは外部システムの挙動に多く依存しており、前提が破れたときに
      原因の分からない不具合ではなく前提の名前で分かるようにする。

  yunirun rename [--dry-run] <旧名> <新名>
      アプリの名前を変える。root で実行する。
      割り当て (uid, ポート, subuid) は引き継ぐので、Cloudflare の ingress を
      直す必要がない。ホームは捨てるため、改名の後は各アプリのデプロイが要る。
      永続領域 (app.data) は新しい名前へ移す。

  yunirun remove [--drop-database] [--drop-data] [--dry-run] <名前>
      アプリの実体を片付ける。root で実行する。先に宣言から外しておくこと。
      DB とロールは既定で残す。--drop-database を付けたときだけ落とす。
      永続領域 (app.data) も既定で残す。--drop-data を付けたときだけ消す。

  yunirun databases
      DB を持つアプリの一覧を JSON で出す。バックアップなど外部の処理が
      DB 名やソケットの場所を知るために使う。名前の規約を yunirun の中に
      留めるための口。

  yunirun recipient
      アプリ側の秘密を暗号化する宛先 (age 公開鍵) を表示する。アプリの作者は
      これに向けて secrets/<ENV_NAME>.age を作る。複数鍵があればすべて表示する。

  yunirun rekey [--config PATH] [--dry-run]
      既存の暗号文を現在の設定の宛先で再暗号化する。ローリングローテーションの
      中間ステップ。root で実行する。
      手順: 新鍵追加 → rekey → 旧鍵削除。

  yunirun rotate-db-passwords [--config PATH] [--app NAME] [--dry-run]
      DB のパスワードを入れ替える。root で実行する。
      新しいランダムパスワードを生成し、PostgreSQL 側に反映し、金庫に保存し、
      アプリのコンテナを再起動する。

  yunirun usage [--once]
      アプリごとの CPU とメモリを Prometheus の形で出す。cgroup を読むだけ
      なので追加のコンテナが要らない。--once なら一度出して終える。

設定の所在:
  /etc/yunirun/config.json   どのリポジトリを取り込むか (システム側)
  <repo>/yunirun.jsonc       アプリだけが知っていること (アプリ側)
`)
}
