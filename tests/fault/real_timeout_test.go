//go:build linux

// 真实超时用例（task-125）：mysql 客户端替身是真实子进程（exec sleep 5），插件侧
// context 预算 100ms。断言生产 Client 在预算内终止客户端，而不是等替身自然退出：
//   - 方法级（TestRealTimeoutTerminatesClient）：db-mysql.query 返回
//     E_UPSTREAM +「操作超时（100ms）…已终止 mysql 客户端」，无结果体；真实子进程被
//     回收（kill(pid,0)=ESRCH）；耗时远小于 sleep 5s；
//   - 归因级（TestRealTimeoutDeadlineAttribution）：直接驱动生产 Client，底层错误必须是
//     context.DeadlineExceeded（超时分支），且暴露不出 *exec.ExitError（没有落到信号终止分支）。
package fault

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pengtang1024/kore-plugin-db-mysql/internal/mysqlop"
	"github.com/pengtang1024/kore/pkg/pluginapi"
)

const (
	// realTimeoutContext 是任务卡要求的 100ms context 预算。
	realTimeoutContext = 100 * time.Millisecond

	// realTimeoutElapsedLimit 是「进程已被预算终止」的耗时上界：替身真实睡眠 5s，
	// 若 context 没生效，用例必然拖到 5s 以上。
	realTimeoutElapsedLimit = 2 * time.Second
)

// fakeMySQLSleepThenExit 是 mysql 客户端替身：先把自身 PID 落到脚本同目录的 runner.pid，
// 再 exec 进真实 sleep 5。exec 保证「被终止的 PID」就是生产 runner 启动并 Wait 的那个
// PID，而不是孙进程。
const fakeMySQLSleepThenExit = `#!/bin/sh
printf '%s\n' "$$" > "$(dirname "$0")/runner.pid"
exec sleep 5
`

// TestRealTimeoutTerminatesClient 真实超时（方法级）：100ms context 到期后生产 runner
// 必须终止真实子进程并返回可读超时错误，不得挂到替身自然退出（5s）。
func TestRealTimeoutTerminatesClient(t *testing.T) {
	requireRealFault(t)
	requireBin(t, "sleep", "复现命令 `sh -c 'exec sleep 5'` + 100ms context")

	dir := t.TempDir()
	bin := writeFakeMySQL(t, dir, fakeMySQLSleepThenExit)
	cfg := realConfig(dir, bin, bin)
	cfg.Timeout = realTimeoutContext

	start := time.Now()
	out := callAsync("db-mysql.query", `{"instance":"primary","sql":"SELECT 1"}`, cfg)
	pid := waitPIDFile(t, filepath.Join(dir, "runner.pid"))
	outcome := awaitCall(t, out)
	elapsed := time.Since(start)

	requireReadableFailure(t, outcome, pluginapi.E_UPSTREAM)
	assertFaultContract(t, outcome.perr.Code, outcome.perr.Message, timeoutContract)
	for _, want := range []string{"操作超时", realTimeoutContext.String(), "已终止 mysql 客户端"} {
		if !strings.Contains(outcome.perr.Message, want) {
			t.Fatalf("超时文案 %q 未含 %q（不是生产 context 超时分支）", outcome.perr.Message, want)
		}
	}
	if strings.Contains(outcome.perr.Message, "进程被信号") {
		t.Fatalf("超时被归因成信号终止：%q", outcome.perr.Message)
	}
	if elapsed >= realTimeoutElapsedLimit {
		t.Fatalf("调用耗时 %s ≥ %s：真实子进程未被预算终止（sleep 5 没被 kill）", elapsed, realTimeoutElapsedLimit)
	}
	requireProcessReaped(t, pid)

	t.Logf("真实超时证据：真实子进程 pid=%d（exec sleep 5）在 %s context 到期后被终止；"+
		"db-mysql.query 返回 %s（%q）；耗时 %s（< %s）；kill(pid,0)=ESRCH；结果体为空",
		pid, realTimeoutContext, outcome.perr.Code, outcome.perr.Message,
		elapsed.Round(time.Millisecond), realTimeoutElapsedLimit)
}

// TestRealTimeoutDeadlineAttribution 真实超时（归因级）：生产 Client 返回的错误必须是
// context.DeadlineExceeded，且不暴露 *exec.ExitError——证明走的是超时分支，而不是
// 「进程恰好被信号杀死」的终止分支。
func TestRealTimeoutDeadlineAttribution(t *testing.T) {
	requireRealFault(t)
	requireBin(t, "sleep", "复现命令 `sh -c 'exec sleep 5'` + 100ms context")

	dir := t.TempDir()
	bin := writeFakeMySQL(t, dir, fakeMySQLSleepThenExit)
	cfg := realConfig(dir, bin, bin)
	cfg.Timeout = realTimeoutContext
	client := mysqlop.NewClient(cfg)

	done := make(chan error, 1)
	go func() {
		_, err := client.Query(cfg.Instances[0], "SELECT 1", 10)
		done <- err
	}()

	pid := waitPIDFile(t, filepath.Join(dir, "runner.pid"))
	var err error
	select {
	case err = <-done:
	case <-time.After(realCallBudget):
		t.Fatalf("%s context 到期后生产 Client 在 %s 内未返回（挂住）", realTimeoutContext, realCallBudget)
	}

	if err == nil {
		t.Fatal("超时后 Client.Query 返回成功（静默成功）")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("底层错误 %v 不是 context.DeadlineExceeded（未按超时归因）", err)
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		t.Fatalf("超时错误暴露了 *exec.ExitError（落到信号终止分支，而非超时分支）: %v", err)
	}
	var op *mysqlop.OpError
	if !errors.As(err, &op) || op.Code != pluginapi.E_UPSTREAM || !strings.Contains(op.Message, "操作超时") {
		t.Fatalf("错误=%v，期望 E_UPSTREAM +「操作超时」", err)
	}
	requireProcessReaped(t, pid)

	t.Logf("真实超时归因证据：pid=%d 被预算终止；底层错误 %q"+
		"（errors.Is(context.DeadlineExceeded)=true，errors.As(*exec.ExitError)=false）；kill(pid,0)=ESRCH",
		pid, err)
}
