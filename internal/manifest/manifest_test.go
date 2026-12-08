package manifest

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestParseAppliesConventionDefaults(t *testing.T) {
	m, err := Parse([]byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if m.App.Port != DefaultPort || m.App.Health != DefaultHealth {
		t.Fatalf("既定値が入っていない: %+v", m.App)
	}
}

func TestLoadMissingFileYieldsDefaults(t *testing.T) {
	m, err := Load("/nonexistent/yunirun.jsonc")
	if err != nil {
		t.Fatalf("ファイルが無いのはエラーではない: %v", err)
	}
	if m.App.Port != DefaultPort {
		t.Fatalf("既定値が入っていない: %+v", m.App)
	}
}

func TestParseAcceptsCommentsAndTrailingCommas(t *testing.T) {
	m, err := Parse([]byte(`{
  // nginx は PORT を見ないので明示する
  "app": { "port": 80, "health": "/" },
  /* 追加のワークロード */
  "workloads": {
    "cleanup": { "schedule": "02:23", "args": ["--batch=cleanup"] },
  },
}`))
	if err != nil {
		t.Fatal(err)
	}
	if m.App.Port != 80 || m.App.Health != "/" {
		t.Fatalf("app が読めていない: %+v", m.App)
	}
	if m.Workloads["cleanup"].Schedule != "02:23" {
		t.Fatalf("workload が読めていない: %+v", m.Workloads)
	}
}

// コメント除去を素朴に実装すると文字列中の // を壊す。ここが壊れると
// URL が静かに切り詰められて、原因の分かりにくい不具合になる。
func TestParseKeepsDoubleSlashInsideStrings(t *testing.T) {
	m, err := Parse([]byte(`{
  "workloads": {
    "migration": { "image": "https://example.com/a//b", "args": ["x//y"] }
  }
}`))
	if err != nil {
		t.Fatal(err)
	}
	w := m.Workloads["migration"]
	if w.Image != "https://example.com/a//b" {
		t.Fatalf("文字列中の // が壊れた: %q", w.Image)
	}
	if w.Args[0] != "x//y" {
		t.Fatalf("引数中の // が壊れた: %q", w.Args[0])
	}
}

func TestMigrationDefaultsToOwnerRoleAndOthersToApp(t *testing.T) {
	m, err := Parse([]byte(`{"workloads":{"migration":{},"cleanup":{}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Workloads["migration"].Role; got != RoleOwner {
		t.Fatalf("migration の role = %q, owner であるべき", got)
	}
	// cleanup が owner を既定で持つと、日次で動くものに DDL 権限が付く。
	if got := m.Workloads["cleanup"].Role; got != RoleApp {
		t.Fatalf("cleanup の role = %q, app であるべき", got)
	}
}

func TestParseRejectsUnsafeWorkloadName(t *testing.T) {
	for _, bad := range []string{"../x", "a b", "A", "-x", ""} {
		if _, err := Parse([]byte(`{"workloads":{"` + bad + `":{}}}`)); err == nil {
			t.Fatalf("workload 名 %q を受け入れてしまった", bad)
		}
	}
}

func TestParseRejectsOutOfRangePort(t *testing.T) {
	if _, err := Parse([]byte(`{"app":{"port":70000}}`)); err == nil {
		t.Fatal("範囲外のポートを受け入れてしまった")
	}
}

// DB を使わないアプリに DB とロールを作ると、消し忘れた資源が溜まるうえ
// 不要な資格情報が生成される。既定は「使わない」。
func TestDatabaseIsOptOutByDefault(t *testing.T) {
	m, err := Parse([]byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if m.App.Database {
		t.Fatal("宣言していないのに DB を使うことになっている")
	}
}

func TestDatabaseCanBeDeclared(t *testing.T) {
	m, err := Parse([]byte(`{"app":{"database":true}}`))
	if err != nil {
		t.Fatal(err)
	}
	if !m.App.Database {
		t.Fatal("宣言が反映されていない")
	}
}

// 使わないアプリに永続領域を作ると、消し忘れた資源が溜まる。既定は
// 「使わない」で、宣言しなければ生成物も変わらない。
func TestDataIsOptOutByDefault(t *testing.T) {
	m, err := Parse([]byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if m.App.Data {
		t.Fatal("宣言していないのに永続領域を使うことになっている")
	}
}

func TestDataCanBeDeclared(t *testing.T) {
	m, err := Parse([]byte(`{
		// アップロードされたファイルを置く
		"app": { "data": true },
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if !m.App.Data {
		t.Fatal("宣言が反映されていない")
	}
}

// 黙って捨てると、秘密を宣言しているつもりのアプリが環境変数の無いまま
// 起動する。認証がなぜか失敗するという形でしか現れない。
func TestRemovedDeclarationsAreRejectedNotIgnored(t *testing.T) {
	for _, src := range []string{
		`{"app":{"secrets":{"BETTER_AUTH_SECRET":"streamer-post-better-auth-secret"}}}`,
		`{"app":{"database":true,"databasePasswords":{"owner":"db-password-x"}}}`,
		`{"app":{"redactPaths":["/api/sse/widget/"]}}`,
	} {
		_, err := Parse([]byte(src))
		if err == nil {
			t.Fatalf("黙って受け入れた: %s", src)
		}
		// 何をすればよいかが分からないと直せない。
		if !strings.Contains(err.Error(), "廃止") {
			t.Errorf("代わりを案内していない: %v", err)
		}
	}
}

// 環境変数名は unit ファイルへ書き出す。改行や = を含むと別の設定行を
// 差し込めてしまう。
func TestEnvNameRejectsInjection(t *testing.T) {
	for _, bad := range []string{
		"A=1\nExec",
		"a-lower",
		"1LEADING",
		"WITH SPACE",
	} {
		key, _ := json.Marshal(bad)
		if _, err := Parse([]byte(`{"app":{"env":{` + string(key) + `:"x"}}}`)); err == nil {
			t.Fatalf("環境変数名 %q を受け入れてしまった", bad)
		}
	}
}

// 既存の DB を引き継ぐとき、yuniruyuni.net 側のアプリ名と DB 名が食い違う。
// 名前が揃っていれば書かなくてよい。
func TestDatabaseNameDefaultsToAppNameButCanBeOverridden(t *testing.T) {
	m, err := Parse([]byte(`{"app":{"database":true}}`))
	if err != nil {
		t.Fatal(err)
	}
	if m.App.DatabaseName != "" {
		t.Fatalf("既定は空 (アプリ名を使う) であるべき: %q", m.App.DatabaseName)
	}

	m2, err := Parse([]byte(`{"app":{"database":true,"databaseName":"streamer_post"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if m2.App.DatabaseName != "streamer_post" {
		t.Fatalf("指定が反映されていない: %q", m2.App.DatabaseName)
	}
}

// DB 名は SQL とファイルパスの両方に現れる。
func TestDatabaseNameRejectsUnsafeCharacters(t *testing.T) {
	for _, bad := range []string{"a-b", "A", "1x", "a b", "a;drop", "../x"} {
		if _, err := Parse([]byte(`{"app":{"databaseName":"` + bad + `"}}`)); err == nil {
			t.Fatalf("DB 名 %q を受け入れてしまった", bad)
		}
	}
}

// 追加できる capability を絞る。SYS_ADMIN などを通すと、硬化の意味が無くなる
// どころか、コンテナの外へ手が届きうる。
func TestCapabilitiesOutsideTheAllowListAreRejected(t *testing.T) {
	for _, c := range []string{"SYS_ADMIN", "NET_ADMIN", "SYS_PTRACE", "CAP_CHOWN", "chown", "ALL"} {
		if _, err := Parse([]byte(`{"app":{"capabilities":["` + c + `"]}}`)); err == nil {
			t.Errorf("%s を受け付けてしまった", c)
		}
	}
	if _, err := Parse([]byte(`{"app":{"capabilities":["CHOWN","SETUID","SETGID"]}}`)); err != nil {
		t.Fatalf("nginx に要る capability を断った: %v", err)
	}
}

// tmpfs の場所は unit の 1 行にそのまま書き出す。
func TestTmpfsPathsAreValidated(t *testing.T) {
	for _, p := range []string{
		"var/cache",                  // 相対パス
		"/var/../etc",                // 上へ辿る
		"/var/cache\nReadOnly=false", // 別の設定行を差し込む
		"/var/cache nginx",           // 空白
		"/data",                      // 永続領域を隠す
		"/data/uploads",
	} {
		b, _ := json.Marshal(p)
		if _, err := Parse([]byte(`{"app":{"tmpfs":[` + string(b) + `]}}`)); err == nil {
			t.Errorf("%q を受け付けてしまった", p)
		}
	}
	if _, err := Parse([]byte(`{"app":{"tmpfs":["/var/cache/nginx","/run/app"]}}`)); err != nil {
		t.Fatalf("正しい場所を断った: %v", err)
	}
}

func TestSingletonAndActiveColors(t *testing.T) {
	all := []string{"blue", "green"}

	mDefault, err := Parse([]byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := mDefault.App.ActiveColors(all); len(got) != 2 || got[0] != "blue" || got[1] != "green" {
		t.Fatalf("既定の ActiveColors が不正: %v", got)
	}

	mSingle, err := Parse([]byte(`{"app":{"singleton":true}}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := mSingle.App.ActiveColors(all); len(got) != 1 || got[0] != "blue" {
		t.Fatalf("singleton の ActiveColors が不正: %v", got)
	}

	mNoServer, err := Parse([]byte(`{"app":{"server":false}}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := mNoServer.App.ActiveColors(all); len(got) != 0 {
		t.Fatalf("server=false の ActiveColors が空でない: %v", got)
	}

	if _, err := Parse([]byte(`{"app":{"server":false,"singleton":true}}`)); err == nil {
		t.Fatal("server=false と singleton=true の同時指定を受け入れてしまった")
	}
}

func TestDBMaxConnectionsValidationAndDefault(t *testing.T) {
	mDefault, err := Parse([]byte(`{"app":{"database":true}}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := mDefault.App.EffectiveDBMaxConnections(); got != DefaultDBMaxConnections {
		t.Fatalf("既定値が %d でない: %d", DefaultDBMaxConnections, got)
	}

	mCustom, err := Parse([]byte(`{"app":{"database":true,"dbMaxConnections":100}}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := mCustom.App.EffectiveDBMaxConnections(); got != 100 {
		t.Fatalf("指定値が反映されていない: %d", got)
	}

	for _, bad := range []string{
		`{"app":{"dbMaxConnections":50}}`,                  // database=false
		`{"app":{"database":true,"dbMaxConnections":5}}`,   // 小さすぎる
		`{"app":{"database":true,"dbMaxConnections":600}}`, // 大きすぎる
	} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("不正な宣言を受け入れた: %s", bad)
		}
	}
}
