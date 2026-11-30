//go:build linux

// 真实 SIGKILL 用例：mysql 客户端替身是真实子进程，测试从外部 kill -9（等价于内核
// OOM killer / 运维强杀），断言生产 runner 不会把「进程被杀」当成成功。
//
// 分两层取证：
//   - 方法级（TestRealKill9NoSilentSuccess）：走 mysqlop.Call，断言协议错误 + 无结果体；
//   - 归因级（TestRealKill9SignalEvidence）：走生产 Client，断言底层是
//     *exec.ExitError 且 WaitStatus 为 SIGKILL——证明「真被信号杀死」而不是返回值造假。
package fault

import (
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pengtang1024/kore-plugin-db-mysql/internal/mysqlop"
	"github.com/pengtang1024/kore/pkg/pluginapi"
)

// fakeMySQLWaitToBeKilled 是 mysql 替身：先把自身 PID 落到脚本同目录的 runner.pid，
// 再 exec 进长驻 sleep 等待外部 kill -9。
//
// 用 exec 而不是 fork 子进程，是为了让「被杀的 PID」就是生产 runner 启动并 Wait 的
// 那个 PID——否则杀掉的是孙进程，runner 仍会正常退出，证明不了任何事。
const fakeMySQLWaitToBeKilled = `#!/bin/sh
printf '%s\n' "$$" > "$(dirname "$0")/runner.pid"
exec sleep 30
`

// TestRealKill9NoSilentSuccess 真实 SIGKILL（方法级契约）：真实子进程被 kill -9 后，
// db-mysql.query 必须返回可读的 E_UPSTREAM，且不得返回结果体（无静默成功）。
func TestRealKill9NoSilentSuccess(t *testing.T) {
	requireRealFault(t)
	requireBin(t, "sleep", "复现命令 `sh -c 'exec sleep 30'` + `kill -9 <pid>`")

	dir := t.TempDir()
	bin := writeFakeMySQL(t, dir, fakeMySQLWaitToBeKilled)
	cfg := realConfig(dir, bin, bin)

	out := callAsync("db-mysql.query", `{"instance":"primary","sql":"SELECT 1"}`, cfg)
	pid := waitPIDFile(t, filepath.Join(dir, "runner.pid"))
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatalf("kill -9 真实子进程 pid=%d 失败：%v", pid, err)
	}

	outcome := awaitCall(t, out)
	// 方法级与合成用例共用 killContract：真实 SIGKILL 也必须给出「进程被信号 9 终止
	// （signal: killed）」，而不是含糊的「客户端无错误输出」。
	requireReadableFailure(t, outcome, pluginapi.E_UPSTREAM)
	assertFaultContract(t, outcome.perr.Code, outcome.perr.Message, killContract)
	if strings.Contains(outcome.perr.Message, "超时") {
		t.Fatalf("错误落到超时分支，说明子进程不是被 SIGKILL 终止的：%q", outcome.perr.Message)
	}
	requireProcessReaped(t, pid)
	t.Logf("真实 SIGKILL 证据：真实子进程 pid=%d 被 kill -9；方法返回 %s（%q）；结果体为空；kill(pid,0)=ESRCH",
		pid, outcome.perr.Code, outcome.perr.Message)
}

// TestRealKill9SignalEvidence 真实 SIGKILL（归因级证据）：直接驱动生产 Client，
// 断言底层错误是 *exec.ExitError 且 WaitStatus.Signaled()==SIGKILL、原生错误文本为
// "signal: killed"——这是「进程真被信号 9 杀死」的内核级证据。
func TestRealKill9SignalEvidence(t *testing.T) {
	requireRealFault(t)
	requireBin(t, "sleep", "复现命令 `sh -c 'exec sleep 30'` + `kill -9 <pid>`")

	dir := t.TempDir()
	bin := writeFakeMySQL(t, dir, fakeMySQLWaitToBeKilled)
	cfg := realConfig(dir, bin, bin)
	client := mysqlop.NewClient(cfg)

	done := make(chan error, 1)
	go func() {
		_, err := client.Query(cfg.Instances[0], "SELECT 1", 10)
		done <- err
	}()

	pid := waitPIDFile(t, filepath.Join(dir, "runner.pid"))
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatalf("kill -9 真实子进程 pid=%d 失败：%v", pid, err)
	}

	var err error
	select {
	case err = <-done:
	case <-time.After(realCallBudget):
		t.Fatalf("kill -9 后生产 runner 在 %s 内未返回（挂住）", realCallBudget)
	}
	if err == nil {
		t.Fatal("真实子进程被 SIGKILL 后 Client.Query 返回成功（静默成功）")
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("底层错误 %v 不是 *exec.ExitError，无法证明被信号终止", err)
	}
	status, ok := exitErr.Sys().(syscall.WaitStatus)
	if !ok {
		t.Fatalf("进程状态不是 syscall.WaitStatus：%T", exitErr.Sys())
	}
	if !status.Signaled() || status.Signal() != syscall.SIGKILL {
		t.Fatalf("子进程终止状态 = %v（signaled=%v），期望 SIGKILL", status, status.Signaled())
	}
	if !strings.Contains(exitErr.Error(), "signal: killed") {
		t.Fatalf("原生错误文本 %q 未含 \"signal: killed\"", exitErr.Error())
	}
	requireProcessReaped(t, pid)
	t.Logf("真实 SIGKILL 归因证据：pid=%d 被 SIGKILL；底层错误 %q（WaitStatus.Signaled=true）；kill(pid,0)=ESRCH",
		pid, exitErr.Error())
}
