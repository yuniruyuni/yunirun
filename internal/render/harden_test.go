package render

import (
	"strings"
	"testing"

	"github.com/yuniruyuni/yunirun/internal/manifest"
)

func TestNvidiaGPUOnlyForAppColors(t *testing.T) {
	a := sample()
	if strings.Contains(ContainerUnit(a, "blue"), "--device") {
		t.Fatal("unexpected default device")
	}
	a.NvidiaGPU = "GPU-01234567-89ab-cdef-0123-456789abcdef"
	for _, color := range Colors {
		got := ContainerUnit(a, color)
		if !strings.Contains(got, "PodmanArgs=--device=nvidia.com/gpu="+a.NvidiaGPU+"\n") ||
			!strings.Contains(got, "PodmanArgs=--tmpfs /tmp\n") {
			t.Fatal(got)
		}
	}
	for _, got := range []string{WorkloadUnit(a, "cleanup", WorkloadSpec{}), DBUnit(a, DBSpec{})} {
		if strings.Contains(got, "--device") {
			t.Fatal(got)
		}
	}
}

// 硬化は宣言しなくても全アプリに効く。外れると、どのアプリでも
// コンテナの中の root がホストのアプリ uid の権限を一通り持つことになる。
func TestHardeningIsAppliedByDefault(t *testing.T) {
	a := sample()
	w := WorkloadSpec{Image: "localhost/x:current"}
	for name, got := range map[string]string{
		"app":      ContainerUnit(a, "blue"),
		"workload": WorkloadUnit(a, "cleanup", w),
	} {
		for _, want := range []string{
			"DropCapability=ALL",
			"AddCapability=NET_BIND_SERVICE",
			"NoNewPrivileges=true",
			"ReadOnly=true",
			"PidsLimit=512",
		} {
			if !strings.Contains(got, want+"\n") {
				t.Errorf("%s に %s が無い:\n%s", name, want, got)
			}
		}
	}
}

// nginx の公式 image は /var/cache/nginx に書き、worker を別ユーザーへ
// 切り替える。宣言した分だけを足し、それ以外は既定のまま落とす。
func TestDeclaredTmpfsAndCapabilitiesAreAdded(t *testing.T) {
	a := sample()
	m, err := manifest.Parse([]byte(`{"app":{
		"tmpfs":["/var/cache/nginx","/var/cache/nginx"],
		"capabilities":["SETUID","CHOWN","SETGID"]
	}}`))
	if err != nil {
		t.Fatal(err)
	}
	a.Manifest = m
	got := ContainerUnit(a, "blue")
	want := "DropCapability=ALL\n" +
		"AddCapability=NET_BIND_SERVICE\n" +
		"AddCapability=CHOWN\n" +
		"AddCapability=SETGID\n" +
		"AddCapability=SETUID\n" +
		"NoNewPrivileges=true\n" +
		"ReadOnly=true\n" +
		"PodmanArgs=--tmpfs /tmp\n" +
		"Tmpfs=/var/cache/nginx\n" +
		"PidsLimit=512\n"
	if !strings.Contains(got, want) {
		t.Fatalf("硬化の行が期待と違う:\n%s", got)
	}
	if strings.Count(got, "Tmpfs=/var/cache/nginx") != 1 {
		t.Fatalf("同じ tmpfs が重複している:\n%s", got)
	}
}
