//go:build linux

// 真实 cgroup OOM 用例（task-125）：在 systemd 用户会话的 transient scope 里跑一个真实
// 内存替身（python3 分配并逐页触碰 100 MiB），scope 的 memory.max=32 MiB、memory.swap.max=0。
//
// 为什么把 swap 也压到 0：只设 MemoryMax 时，宿主的 swap 会吸收超量匿名页，进程能「成功」
// 分配完而不触发 OOM（本机实测 200 MiB 分配在 32 MiB 限额下 oom_kill 仍为 0）；显式
// memory.swap.max=0 后，内核必须在 32 MiB 处触发 OOM killer，这才是可复现的 cgroup 超限。
//
// 取证链（scope 用 --collect，OOM 后 systemd 立即回收 cgroup，所以证据在 dying 之前落盘）：
//  1. 替身在分配内存前把 scope 的 memory.max / memory.swap.max / cgroup 路径写进证据文件
//     （限额确实生效；文件在宿主临时目录，不随 cgroup 回收消失）；
//  2. systemd 用户 journal 记录内核 OOM 事实：「The kernel OOM killer killed some processes
//     in this unit.」+「Failed with result 'oom-kill'.」（systemd 的 OOM 归因，不是测试文案）；
//  3. 插件直接子进程就是被 OOM 杀死的替身（exec 链保持同一 PID）→ 生产 Client 看到
//     WaitStatus.SIGKILL，返回 killContract（E_UPSTREAM +「进程被信号 9 终止」）；
//  4. OOM 后 transient scope 卸载（LoadState=not-found）且 cgroup 目录消失，无残留。
//
// 环境不具备 systemd 用户会话 / cgroup v2 限额 / 用户 journal 时 skip 并打印复现命令与
// 原文；探测通过后的 OOM 断言全部硬失败（不 skip），避免「子进程 skip、父进程 exit 0」。
package fault

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pengtang1024/kore-plugin-db-mysql/internal/mysqlop"
	"github.com/pengtang1024/kore/pkg/pluginapi"
)

const (
	// realCgroupMemoryMax 是 scope 的内存上限（任务卡口径 32M）。
	realCgroupMemoryMax = "32M"
	// realCgroupMemoryMaxBytes 是同一上限的字节数，用于核对 scope 内 memory.max 原文。
	realCgroupMemoryMaxBytes = 32 << 20
	// realCgroupEvidenceTimeout 是等待替身落盘限额证据 / systemd OOM 记录 / scope 回收的上限。
	realCgroupEvidenceTimeout = 10 * time.Second
	// realCgroupScopeGoneTimeout 是等待 scope 卸载与 cgroup 目录消失（无残留）的上限。
	realCgroupScopeGoneTimeout = 15 * time.Second
	// realCgroupHogMiB 是替身分配并逐页触碰的匿名内存量（≫ 32 MiB 限额）。
	realCgroupHogMiB = 100
	// realCgroupCallBudget 是注入 OOM 后等待方法收敛的上限：故障方法必须返回，不能挂住。
	realCgroupCallBudget = 20 * time.Second
)

// cgroupOOMRun 是一次真实 cgroup OOM 注入的现场：scope unit、替身脚本、证据路径与配置。
type cgroupOOMRun struct {
	unit         string
	cfg          mysqlop.Config
	pidPath      string
	evidencePath string
	since        time.Time
}

// newCgroupOOMRun 探测环境并搭好一次 OOM 注入现场；环境不具备时 skip 并打印复现命令。
func newCgroupOOMRun(t *testing.T) *cgroupOOMRun {
	t.Helper()
	systemdRun := requireBin(t, "systemd-run",
		"复现命令 `systemd-run --user --scope -p MemoryMax=32M -p MemorySwapMax=0 sh -c '<allocate>'`")
	sh := requireBin(t, "sh", "复现命令 `sh -c 'cat /sys/fs/cgroup$(cut -d: -f3 /proc/self/cgroup)/memory.max'`")
	python := requireBin(t, "python3",
		fmt.Sprintf("复现命令 `python3 -c 'n=%d*1024*1024; b=bytearray(n); b[0::4096]=bytes([1])*(n//4096)'`", realCgroupHogMiB))
	requireBin(t, "journalctl", "复现命令 `journalctl --user --since '@<epoch>' | grep '<unit>'`")

	// 环境探测：同一 scope 里 memory.max 必须是 32M、memory.swap.max 必须是 0；用户 journal 可读。
	requireUserScopeMemoryLimit(t, systemdRun, sh)
	requireUserJournal(t)

	dir := t.TempDir()
	run := &cgroupOOMRun{
		unit:         cgroupUnitName("oom"),
		cfg:          realConfig(dir, "", ""),
		pidPath:      filepath.Join(dir, "runner.pid"),
		evidencePath: filepath.Join(dir, "scope.env"),
		since:        time.Now().Add(-10 * time.Second),
	}
	standIn := writeExecutable(t, filepath.Join(dir, "cgroup-oom-stand-in.sh"),
		cgroupStandInScript(run.evidencePath, python))
	bin := writeFakeMySQL(t, dir, cgroupRunnerScript(run.pidPath, systemdRun, run.unit, standIn))
	run.cfg.Bin = bin
	run.cfg.DumpBin = bin
	run.cfg.Timeout = realCgroupCallBudget
	t.Cleanup(func() {
		_ = exec.Command("systemctl", "--user", "stop", run.unit).Run()
		// stop 只停单元、不清 failed 记账：OOM 产物必须 reset-failed 才算收干净。
		resetFailedFaultScope(run.unit)
		assertNoOwnFailedScopes(t)
	})
	return run
}

// requireUserScopeMemoryLimit 探测 systemd 用户 scope 的 cgroup v2 限额是否可用；
// 不可用（无用户 session / bus / 限额未生效）时打印复现命令与原文后 skip。
func requireUserScopeMemoryLimit(t *testing.T, systemdRun, sh string) {
	t.Helper()
	unit := cgroupUnitName("probe")
	registerFaultScopeCleanup(t, unit)
	probe := `p="/sys/fs/cgroup$(cut -d: -f3 /proc/self/cgroup)"; ` +
		`printf "max=%s swapmax=%s\n" "$(cat "$p/memory.max")" "$(cat "$p/memory.swap.max")"`
	out, err := exec.Command(systemdRun,
		"--user", "--scope", "--collect", "--quiet",
		"--slice=kore-test.slice", "--unit", unit,
		"-p", "MemoryMax="+realCgroupMemoryMax, "-p", "MemorySwapMax=0",
		"--", sh, "-c", probe,
	).CombinedOutput()
	if err != nil {
		skipRealFault(t, fmt.Sprintf(
			"不可用环境：systemd-run 用户 scope 不可用（%v；原文：%s）；复现命令 `systemd-run --user --scope --collect -p MemoryMax=32M -p MemorySwapMax=0 sh -c '<probe>'`",
			err, lastLine(string(out))))
	}
	want := fmt.Sprintf("max=%d swapmax=0", realCgroupMemoryMaxBytes)
	if !strings.Contains(string(out), want) {
		skipRealFault(t, fmt.Sprintf(
			"不可用环境：用户 scope 的 cgroup v2 限额未生效（期望 %q；原文：%s）；复现命令 `systemd-run --user --scope --collect -p MemoryMax=32M -p MemorySwapMax=0 sh -c '<probe>'`",
			want, lastLine(string(out))))
	}
}

// requireUserJournal 探测用户 journal 是否可读（OOM 归因证据依赖它）。
func requireUserJournal(t *testing.T) {
	t.Helper()
	out, err := exec.Command("journalctl", "--user", "--no-pager", "-n", "0").CombinedOutput()
	if err != nil {
		skipRealFault(t, fmt.Sprintf("不可用环境：用户 journal 不可读（%v；原文：%s）；复现命令 `journalctl --user -n 0`",
			err, lastLine(string(out))))
	}
}

// cgroupUnitName 生成一次性的 transient scope 名：带进程号与纳秒时间戳，避免并发冲突。
func cgroupUnitName(kind string) string {
	return newFaultScopeUnit("cg-" + kind)
}

// cgroupRunnerScript 是插件视角的 mysql 客户端替身：登记 PID 后 exec 进 systemd-run，
// 由它在用户会话里建 transient scope 并执行 scope 内的内存替身。
//
// XDG_RUNTIME_DIR 必须显式补：插件给子进程的环境只有 PATH/HOME/TMPDIR/LANG/LC_ALL/MYSQL_PWD，
// 缺了它 systemd-run --user 连不上用户 bus（原文：$XDG_RUNTIME_DIR not defined）。
func cgroupRunnerScript(pidPath, systemdRun, unit, standIn string) string {
	return "#!/bin/sh\n" +
		"printf '%s\\n' \"$$\" > " + shellSingleQuote(pidPath) + "\n" +
		"XDG_RUNTIME_DIR=\"${XDG_RUNTIME_DIR:-/run/user/$(id -u)}\"\n" +
		"export XDG_RUNTIME_DIR\n" +
		"exec " + shellSingleQuote(systemdRun) +
		" --user --scope --collect --quiet --slice=kore-test.slice --unit " + shellSingleQuote(unit) +
		" -p MemoryMax=" + realCgroupMemoryMax +
		" -p MemorySwapMax=0 -- " + shellSingleQuote(standIn) + "\n"
}

// cgroupStandInScript 是 scope 内的内存替身：先把限额证据落盘（cgroup 回收前），
// 再 exec 进 python 逐页触碰内存。exec 保持 PID 不变，所以插件 Wait 到的直接子进程
// 就是被内核 SIGKILL 的那个进程。
func cgroupStandInScript(evidencePath, python string) string {
	hog := fmt.Sprintf("n=%d*1024*1024; b=bytearray(n); b[0::4096]=bytes([1])*(n//4096)", realCgroupHogMiB)
	return "#!/bin/sh\n" +
		"p=\"/sys/fs/cgroup$(cut -d: -f3 /proc/self/cgroup)\"\n" +
		"printf 'path=%s\\nmax=%s\\nswapmax=%s\\n' \"$p\" \"$(cat \"$p/memory.max\")\" \"$(cat \"$p/memory.swap.max\")\" > " +
		shellSingleQuote(evidencePath) + "\n" +
		"exec " + shellSingleQuote(python) + " -c " + shellSingleQuote(hog) + "\n"
}

// shellSingleQuote 把字符串包成 POSIX shell 单引号字面量。
func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// scopeEvidence 是替身落盘的 scope 限额证据。
type scopeEvidence struct {
	path    string
	max     int64
	swapMax int64
}

// awaitCgroupEvidence 读取并断言 scope 内真实生效的 cgroup 限额（memory.max / swap.max）。
func awaitCgroupEvidence(t *testing.T, run *cgroupOOMRun) scopeEvidence {
	t.Helper()
	deadline := time.Now().Add(realCgroupEvidenceTimeout)
	var lastErr error
	for {
		data, err := os.ReadFile(run.evidencePath)
		if err == nil {
			evidence, parseErr := parseScopeEvidence(string(data))
			if parseErr == nil {
				if evidence.max != realCgroupMemoryMaxBytes {
					t.Fatalf("scope 内 memory.max = %d 字节，期望 %d（限额未生效）", evidence.max, realCgroupMemoryMaxBytes)
				}
				if evidence.swapMax != 0 {
					t.Fatalf("scope 内 memory.swap.max = %d 字节，期望 0（swap 未压住，OOM 可能不触发）", evidence.swapMax)
				}
				return evidence
			}
			lastErr = parseErr
		} else {
			lastErr = err
		}
		if time.Now().After(deadline) {
			t.Fatalf("等待 scope 限额证据 %s 超时（%s）：%v", run.evidencePath, realCgroupEvidenceTimeout, lastErr)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// parseScopeEvidence 解析 path= / max= / swapmax= 三行证据。
func parseScopeEvidence(text string) (scopeEvidence, error) {
	evidence := scopeEvidence{}
	seen := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(text), "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		switch key {
		case "path":
			evidence.path = value
			seen[key] = true
		case "max", "swapmax":
			parsed, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				return scopeEvidence{}, fmt.Errorf("证据 %s=%q 不是整数：%v", key, value, err)
			}
			if key == "max" {
				evidence.max = parsed
			} else {
				evidence.swapMax = parsed
			}
			seen[key] = true
		}
	}
	for _, key := range []string{"path", "max", "swapmax"} {
		if !seen[key] {
			return scopeEvidence{}, fmt.Errorf("证据缺少 %s= 行：%q", key, text)
		}
	}
	return evidence, nil
}

// waitSystemdOOMAttestation 轮询用户 journal，返回 systemd 对本 scope 的内核 OOM 归因记录：
// 「The kernel OOM killer killed some processes in this unit.」+「Failed with result 'oom-kill'.」。
func waitSystemdOOMAttestation(t *testing.T, unit string, since time.Time) string {
	t.Helper()
	sinceArg := "@" + strconv.FormatInt(since.Unix(), 10)
	deadline := time.Now().Add(realCgroupEvidenceTimeout)
	var last string
	for {
		out, err := exec.Command("journalctl", "--user", "--no-pager", "-o", "cat", "--since", sinceArg).Output()
		if err == nil {
			var hits []string
			for _, line := range strings.Split(string(out), "\n") {
				line = strings.TrimSpace(line)
				if line != "" && strings.Contains(line, unit) {
					hits = append(hits, line)
				}
			}
			last = strings.Join(hits, "\n")
			if strings.Contains(last, "kernel OOM killer killed some processes in this unit") &&
				strings.Contains(last, "Failed with result 'oom-kill'") {
				return last
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("等待 systemd 的 OOM 记录超时（%s）：journal 未出现 unit %q 的"+
				"「kernel OOM killer」+「Failed with result 'oom-kill'」；最后命中：%q",
				realCgroupEvidenceTimeout, unit, last)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// requireScopeGone 断言 transient scope 已卸载且其 cgroup 目录消失（无残留 scope / 进程）。
func requireScopeGone(t *testing.T, unit, cgroupPath string) {
	t.Helper()
	deadline := time.Now().Add(realCgroupScopeGoneTimeout)
	var state string
	var statErr error
	for {
		out, err := exec.Command("systemctl", "--user", "show", "-p", "LoadState", "--value", unit).Output()
		state = strings.TrimSpace(string(out))
		_, statErr = os.Stat(cgroupPath)
		if err == nil && state == "not-found" && os.IsNotExist(statErr) {
			break
		}
		if time.Now().After(deadline) {
			status, _ := exec.Command("systemctl", "--user", "status", "--no-pager", unit).CombinedOutput()
			t.Fatalf("OOM 后残留 scope：unit=%q LoadState=%q；cgroup %s stat err=%v；systemctl status 原文：\n%s",
				unit, state, cgroupPath, statErr, status)
		}
		time.Sleep(10 * time.Millisecond)
	}
	listed, err := exec.Command("systemctl", "--user", "list-units", "--all", "--plain", "--no-legend", unit).CombinedOutput()
	if err != nil {
		t.Fatalf("列举 unit 失败（%v）：%s", err, lastLine(string(listed)))
	}
	if strings.TrimSpace(string(listed)) != "" {
		t.Fatalf("scope 卸载后仍出现在 unit 列表：%s", strings.TrimSpace(string(listed)))
	}
}

// TestRealCgroupOOMNoSilentSuccess 真实 cgroup OOM（方法级）：32 MiB 限额下内存替身被内核
// OOM killer 杀死，db-mysql.query 必须返回可读的 killContract，不得静默成功；随后核对
// systemd 的 OOM 归因、进程回收与 scope 无残留。
func TestRealCgroupOOMNoSilentSuccess(t *testing.T) {
	requireRealFault(t)
	run := newCgroupOOMRun(t)

	out := callAsync("db-mysql.query", `{"instance":"primary","sql":"SELECT 1"}`, run.cfg)
	pid := waitPIDFile(t, run.pidPath)
	outcome := awaitCall(t, out)

	requireReadableFailure(t, outcome, pluginapi.E_UPSTREAM)
	assertFaultContract(t, outcome.perr.Code, outcome.perr.Message, killContract)
	if strings.Contains(outcome.perr.Message, "超时") {
		t.Fatalf("cgroup OOM 落到超时分支（说明进程没被 OOM killer 杀死）：%q", outcome.perr.Message)
	}

	evidence := awaitCgroupEvidence(t, run)
	oomRecord := waitSystemdOOMAttestation(t, run.unit, run.since)
	requireProcessReaped(t, pid)
	requireScopeGone(t, run.unit, evidence.path)

	t.Logf("真实 cgroup OOM 证据：unit=%s memory.max=%d 字节 memory.swap.max=%d；"+
		"db-mysql.query 返回 %s（%q）；真实子进程 pid=%d 已被回收（kill(pid,0)=ESRCH）；"+
		"systemd journal 归因：%s；scope LoadState=not-found 且 cgroup 目录已消失",
		run.unit, evidence.max, evidence.swapMax, outcome.perr.Code, outcome.perr.Message, pid,
		strings.ReplaceAll(oomRecord, "\n", " | "))
}

// TestRealCgroupOOMPidKilledBySignal 真实 cgroup OOM（归因级）：直接驱动生产 Client，
// 断言底层错误暴露 *exec.ExitError 且 WaitStatus 为 SIGKILL——证明插件子进程是被内核
// 信号 9 终结的（OOM killer），而不是返回码造假或超时分支。
func TestRealCgroupOOMPidKilledBySignal(t *testing.T) {
	requireRealFault(t)
	run := newCgroupOOMRun(t)

	client := mysqlop.NewClient(run.cfg)
	done := make(chan error, 1)
	go func() {
		_, err := client.Query(run.cfg.Instances[0], "SELECT 1", 10)
		done <- err
	}()

	pid := waitPIDFile(t, run.pidPath)
	var err error
	select {
	case err = <-done:
	case <-time.After(realCallBudget):
		t.Fatalf("cgroup OOM 后生产 Client 在 %s 内未返回（挂住）", realCallBudget)
	}
	if err == nil {
		t.Fatal("真实子进程被 OOM killer 杀死后 Client.Query 返回成功（静默成功）")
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

	evidence := awaitCgroupEvidence(t, run)
	oomRecord := waitSystemdOOMAttestation(t, run.unit, run.since)
	requireProcessReaped(t, pid)
	requireScopeGone(t, run.unit, evidence.path)

	t.Logf("真实 cgroup OOM 归因证据：unit=%s memory.max=%d 字节 memory.swap.max=%d；"+
		"pid=%d 被 SIGKILL（WaitStatus.Signaled=true，底层错误 %q）；systemd journal 归因：%s；"+
		"scope LoadState=not-found 且 cgroup 目录已消失",
		run.unit, evidence.max, evidence.swapMax, pid, exitErr.Error(),
		strings.ReplaceAll(oomRecord, "\n", " | "))
}
