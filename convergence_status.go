package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/yuniruyuni/yunirun/internal/system"
)

// RemainAfterExit の現在の起動と結び付ける。時刻の古さだけでは
// 「長期間再配備なし」と「今回結果を更新できなかった」を区別できない。
type convergenceResult struct {
	Invocation string   `json:"invocation"`
	Succeeded  []string `json:"succeeded"`
}

func readConvergence(ctx context.Context, r system.Runner, f io.Reader) ([]string, error) {
	raw, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	var result convergenceResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, err
	}
	if result.Invocation == "" || result.Succeeded == nil {
		return nil, fmt.Errorf("収束結果が不完全です")
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, err := r.Run(ctx, nil, "systemctl", "show", "yunirun-converge.service", "-p", "ActiveState", "-p", "InvocationID")
	if err != nil {
		return nil, err
	}
	lines := strings.Split(string(out), "\n")
	if !slices.Contains(lines, "ActiveState=active") || !slices.Contains(lines, "InvocationID="+result.Invocation) {
		return nil, fmt.Errorf("共有unitが未成功、または収束結果が今回の起動と一致しません")
	}
	return result.Succeeded, nil
}

// 初回の宣言待ちも convergeApp は既定値で準備する。HTTP の応答や
// コンテナの有無ではなく、この準備を含む収束の失敗だけを数える。
func convergenceStatus(ctx context.Context, r system.Runner, names []string, only string) (string, error) {
	const metric = "yunirun_converge_failed"
	f, err := os.Open(convergeResultPath())
	var succeeded []string
	if err == nil {
		defer f.Close()
		succeeded, err = readConvergence(ctx, r, f)
	}
	if err != nil {
		return metric + "{scope=\"shared\",app=\"-\"} 1\n", fmt.Errorf("共有の収束結果: %w", err)
	}
	var b strings.Builder
	b.WriteString(metric + "{scope=\"shared\",app=\"-\"} 0\n")
	var failed []string
	for _, name := range names {
		if only != "" && name != only {
			continue
		}
		failure := 0
		if !slices.Contains(succeeded, name) {
			failure = 1
			failed = append(failed, name)
		}
		fmt.Fprintf(&b, metric+"{scope=\"app\",app=%q} %d\n", name, failure)
	}
	if len(failed) > 0 {
		return b.String(), fmt.Errorf("収束失敗: %s", strings.Join(failed, ", "))
	}
	return b.String(), nil
}
