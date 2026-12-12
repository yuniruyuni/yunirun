package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/yuniruyuni/yunirun/internal/alloc"
	"github.com/yuniruyuni/yunirun/internal/manifest"
)

// HTTP サーバーを持たないアプリには HAProxy の経路が無い。app.json に
// それが載っていないと、ホスト側の死活確認が経路の無さを障害と取り違える。
func TestAppInfoRecordsWhetherTheAppServes(t *testing.T) {
	for src, want := range map[string]bool{
		`{}`:                       true,
		`{"app":{"server":true}}`:  true,
		`{"app":{"server":false}}`: false,
	} {
		m, err := manifest.Parse([]byte(src))
		if err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(newAppInfo(alloc.Alloc{Blue: 1, Green: 2}, m))
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(b), `"server":true`); got != want {
			t.Errorf("%s: app.json = %s", src, b)
		}
	}
}

func TestScheduledInventory(t *testing.T) {
	m, err := manifest.Parse([]byte(`{"app":{"server":false},"workloads":{"z":{"schedule":"02:10"},"a":{"schedule":"02:11"},"once":{},"migration":{}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(newAppInfo(alloc.Alloc{}, m).Scheduled, ","); got != "a,z" {
		t.Fatal(got)
	}
}

func TestAppInfoRecordsSingleton(t *testing.T) {
	m, err := manifest.Parse([]byte(`{"app":{"singleton":true}}`))
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(newAppInfo(alloc.Alloc{Blue: 1, Green: 2}, m))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"singleton":true`) {
		t.Fatalf("singleton が app.json に出ていない: %s", b)
	}
}
