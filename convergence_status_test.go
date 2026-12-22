package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
)

func TestConvergenceMonitorFailureAndRecovery(t *testing.T) {
	useTempRuntimeDir(t)
	t.Setenv("INVOCATION_ID", "current")
	const active = "ActiveState=active\nInvocationID=current\n"
	r := &recordingRunner{out: map[string]string{"systemctl": active}}
	names := []string{"alpha", "beta"}
	check := func(only string, fail bool, lines ...string) {
		t.Helper()
		metrics, err := convergenceStatus(t.Context(), r, names, only)
		if (err != nil) != fail {
			t.Fatalf("err=%v metrics=%s", err, metrics)
		}
		for _, line := range lines {
			if !strings.Contains(metrics, line+"\n") {
				t.Fatalf("missing %s in %s", line, metrics)
			}
		}
	}
	const shared = `scope="shared",app="-"} 1`
	check("", true, shared)
	if err := os.WriteFile(convergeResultPath(), []byte(`{"invocation":"current","succeeded":[]}garbage`), 0644); err != nil {
		t.Fatal(err)
	}
	check("", true, shared)
	if err := finishConverge(true, []string{"beta"}, []error{errors.New("alpha")}); err != nil {
		t.Fatal(err)
	}
	check("", true, `app="alpha"} 1`, `app="beta"} 0`, `scope="shared",app="-"} 0`)
	check("beta", false, `app="beta"} 0`)
	check("alpha", true, `app="alpha"} 1`)
	for _, state := range []string{"ActiveState=failed\nInvocationID=current", "ActiveState=active\nInvocationID=previous", ""} {
		r.out["systemctl"] = state
		check("beta", true, shared)
	}
	r.out["systemctl"] = active
	if err := finishConverge(true, names, nil); err != nil {
		t.Fatal(err)
	}
	check("", false, `app="alpha"} 0`, `app="beta"} 0`)
}

func TestDeployLockSerializesAndReleases(t *testing.T) {
	dir := t.TempDir()
	first, err := lockDeploy(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := lockDeploy(ctx, dir); !errors.Is(err, context.Canceled) {
		t.Fatalf("overlap: %v", err)
	}
	first.Close()
	next, err := lockDeploy(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	next.Close()
}
