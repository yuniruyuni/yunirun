package config

import (
	"os"
	"testing"
)

func TestNvidiaGPUAssignments(t *testing.T) {
	const uuid = "GPU-01234567-89ab-cdef-0123-456789abcdef"
	cfg := Config{Domain: "example.test", StateDir: "/state", Apps: map[string]string{"a": "org/a", "b": "org/b"}}
	for _, assignments := range []map[string]string{
		{"other": uuid}, {"a": uuid, "b": uuid}, {"a": "all"}, {"a": "0"},
		{"a": "/dev/nvidia0"}, {"a": uuid + "\nPodmanArgs=--privileged"},
	} {
		cfg.NvidiaGPUs = assignments
		if cfg.validate() == nil {
			t.Errorf("accepted %q", assignments)
		}
	}
	cfg.NvidiaGPUs = map[string]string{"a": uuid}
	if err := cfg.validate(); err != nil {
		t.Fatal(err)
	}
}

func parse(t *testing.T, s string) (*Config, error) {
	t.Helper()
	p := t.TempDir() + "/config.json"
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(p)
}

// アプリ名は Linux ユーザ名・DB 名・unit 名の元になるので、ここが緩いと
// それらすべてに任意の文字列が流れ込む。
func TestLoadRejectsUnsafeAppName(t *testing.T) {
	for _, bad := range []string{"../x", "a-b", "A", "1x", "a b"} {
		if _, err := parse(t, `{"domain":"e.com","stateDir":"/s","apps":{"`+bad+`":"o/r"}}`); err == nil {
			t.Fatalf("アプリ名 %q を受け入れてしまった", bad)
		}
	}
}

func TestLoadRejectsUnsafeRepo(t *testing.T) {
	for _, bad := range []string{"noslash", "a/b/c", "o/r;rm"} {
		if _, err := parse(t, `{"domain":"e.com","stateDir":"/s","apps":{"x":"`+bad+`"}}`); err == nil {
			t.Fatalf("リポジトリ %q を受け入れてしまった", bad)
		}
	}
}

func TestLoadAcceptsUnderscoreAppName(t *testing.T) {
	// 既存の stream_tag_inventory / streamer_post は下線を含む。
	if _, err := parse(t, `{"domain":"e.com","stateDir":"/s","apps":{"stream_tag_inventory":"o/r"}}`); err != nil {
		t.Fatalf("下線を含む名前が拒否された: %v", err)
	}
}

func TestHostnameAndAllocs(t *testing.T) {
	c, err := parse(t, `{"domain":"example.com","stateDir":"/s","apps":{"web":"o/web","costume":"o/costume"}}`)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Hostname("web"); got != "web.example.com" {
		t.Fatalf("Hostname = %q", got)
	}
	a, err := c.Allocs()
	if err != nil {
		t.Fatal(err)
	}
	if a["costume"].Index == a["web"].Index {
		t.Fatalf("番号が重複している: %+v", a)
	}
}

// SecretsKeyPaths が設定されていれば SecretsKeyPath より優先する。
func TestEffectiveSecretsKeyPathsPrefersArray(t *testing.T) {
	c := &Config{SecretsKeyPath: "/old", SecretsKeyPaths: []string{"/new1", "/new2"}}
	got := c.EffectiveSecretsKeyPaths()
	if len(got) != 2 || got[0] != "/new1" || got[1] != "/new2" {
		t.Fatalf("SecretsKeyPaths が優先されていない: %v", got)
	}
}

// SecretsKeyPaths が空なら SecretsKeyPath へ落ちる。
func TestEffectiveSecretsKeyPathsFallsBack(t *testing.T) {
	c := &Config{SecretsKeyPath: "/only"}
	got := c.EffectiveSecretsKeyPaths()
	if len(got) != 1 || got[0] != "/only" {
		t.Fatalf("フォールバックが効いていない: %v", got)
	}
}

// どちらも空なら nil。
func TestEffectiveSecretsKeyPathsReturnsNilWhenEmpty(t *testing.T) {
	c := &Config{}
	if got := c.EffectiveSecretsKeyPaths(); got != nil {
		t.Fatalf("nil を返すべき: %v", got)
	}
}

// HostKeyPaths も同様に動く。
func TestEffectiveHostKeyPaths(t *testing.T) {
	c := &Config{HostKeyPath: "/old", HostKeyPaths: []string{"/a", "/b"}}
	got := c.EffectiveHostKeyPaths()
	if len(got) != 2 || got[0] != "/a" {
		t.Fatalf("%v", got)
	}
	c2 := &Config{HostKeyPath: "/only"}
	got2 := c2.EffectiveHostKeyPaths()
	if len(got2) != 1 || got2[0] != "/only" {
		t.Fatalf("%v", got2)
	}
}

// 既存の仕組みと並行して動かす間、ポート帯が重なると片方が bind に失敗する。
func TestAllocsHonorsCustomBases(t *testing.T) {
	c, err := parse(t, `{"domain":"e.com","stateDir":"/s","basePort":8200,"baseUID":7000,"apps":{"web":"o/w"}}`)
	if err != nil {
		t.Fatal(err)
	}
	all, err := c.Allocs()
	if err != nil {
		t.Fatal(err)
	}
	a := all["web"]
	if a.Frontend != 8200 || a.UID != 7000 {
		t.Fatalf("基準値が効いていない: %+v", a)
	}
}
