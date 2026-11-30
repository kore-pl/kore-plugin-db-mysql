package mysqlop

import (
	"bytes"
	"errors"
	"os/exec"
	"strings"
	"testing"

	"github.com/pengtang1024/kore/pkg/pluginapi"
)

// runChildFailure 起一个必失败的真实子进程，返回真实 *exec.ExitError 与 stderr 原文，
// 供 execError 的归因用例使用（不伪造错误类型——伪造的 ExitError 拿不到真实 WaitStatus）。
func runChildFailure(t *testing.T, script string) (error, string) {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", script)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		t.Fatalf("子进程未按预期失败：%s", script)
	}
	return err, stderr.String()
}

// TestExecErrorSignaled 进程被信号终止 → E_UPSTREAM +「进程被信号 N 终止（signal: xxx）」。
// N 取自真实 WaitStatus（不是写死 9），并保留底层 *exec.ExitError 供归因使用。
func TestExecErrorSignaled(t *testing.T) {
	err, stderr := runChildFailure(t, "kill -9 $$")
	op := NewClient(Config{}).execError(err, "", stderr)
	if op.Code != pluginapi.E_UPSTREAM {
		t.Fatalf("错误码=%q，期望 %q（message=%q）", op.Code, pluginapi.E_UPSTREAM, op.Message)
	}
	for _, want := range []string{"进程被信号 9 终止", "（signal: killed）"} {
		if !strings.Contains(op.Message, want) {
			t.Fatalf("文案 %q 未含 %q", op.Message, want)
		}
	}
	var exitErr *exec.ExitError
	if !errors.As(op, &exitErr) {
		t.Fatalf("OpError 未保留底层 *exec.ExitError（cause 丢失）: %v", op)
	}
}

// TestExecErrorDiskFull stderr 命中 ENOSPC → E_INTERNAL +「磁盘空间不足」+ 可操作提示，
// 且保留内核原文（运维要能看到 errno 证据）。
func TestExecErrorDiskFull(t *testing.T) {
	err, stderr := runChildFailure(t, "printf '%s\\n' 'dd: IO error: No space left on device' >&2; exit 1")
	op := NewClient(Config{}).execError(err, "", stderr)
	if op.Code != pluginapi.E_INTERNAL {
		t.Fatalf("错误码=%q，期望 %q（message=%q）", op.Code, pluginapi.E_INTERNAL, op.Message)
	}
	for _, want := range []string{"磁盘空间不足", "KORE_DB_EXPORT_DIR", "No space left on device"} {
		if !strings.Contains(op.Message, want) {
			t.Fatalf("文案 %q 未含 %q", op.Message, want)
		}
	}
}

// TestExecErrorOrdinaryFailure 普通失败（非信号、非 ENOSPC）仍走 E_UPSTREAM +
// 「mysql 客户端失败: <stderr>」，不改既有语义。
func TestExecErrorOrdinaryFailure(t *testing.T) {
	err, stderr := runChildFailure(t, "printf '%s\\n' 'ERROR 1045 (28000): Access denied for user' >&2; exit 1")
	op := NewClient(Config{}).execError(err, "", stderr)
	if op.Code != pluginapi.E_UPSTREAM {
		t.Fatalf("错误码=%q，期望 %q（message=%q）", op.Code, pluginapi.E_UPSTREAM, op.Message)
	}
	for _, want := range []string{"mysql 客户端失败", "ERROR 1045"} {
		if !strings.Contains(op.Message, want) {
			t.Fatalf("文案 %q 未含 %q", op.Message, want)
		}
	}
}
