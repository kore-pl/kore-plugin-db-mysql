//go:build linux

// 三向错误契约用例（不依赖 KORE_REAL_FAULT）：真实子进程 + 生产 Client 路径，
// 把 execError 的三条分支钉在协议面——signaled / ENOSPC / 普通失败。
//
// 与 tests/fault/{kill,disk}_test.go 的合成注入互补：合成覆盖 13 个方法面的
// FaultKind→错误码映射；这里覆盖「真实子进程失败 → Client.execError → Call 协议错误」
// 这条真实链路。两边的期望文本来自同一份 faultContract（helper_test.go），
// 任一侧改文案或改错误码，另一侧的用例会一起变红。
package fault

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pengtang1024/kore-plugin-db-mysql/internal/mysqlop"
	"github.com/pengtang1024/kore/pkg/pluginapi"
)

const (
	// contractSignalScript：子进程被 SIGKILL 终止（自杀，等价于内核 OOM killer / 运维强杀）。
	contractSignalScript = `#!/bin/sh
kill -9 $$
`
	// contractOrdinaryScript：客户端真跑起来、连接/鉴权失败（非信号、非 ENOSPC）。
	contractOrdinaryScript = `#!/bin/sh
printf '%s\n' 'ERROR 1045 (28000): Access denied for user' >&2
exit 1
`
	// contractENOSPCScript：dump 子进程往导出文件写数据时内核返回 ENOSPC。
	contractENOSPCScript = `#!/bin/sh
printf '%s\n' 'dd: IO error: No space left on device' >&2
exit 1
`
)

// TestErrorContractSignaled 真实 SIGKILL（无门控）→ E_UPSTREAM + killContract。
func TestErrorContractSignaled(t *testing.T) {
	dir := t.TempDir()
	bin := writeFakeMySQL(t, dir, contractSignalScript)
	cfg := realConfig(dir, bin, bin)

	raw, perr := mysqlop.Call("db-mysql.query",
		json.RawMessage(`{"instance":"primary","sql":"SELECT 1"}`), cfg, nil)
	requireReadableFailure(t, callOutcome{raw: raw, perr: perr}, pluginapi.E_UPSTREAM)
	assertFaultContract(t, perr.Code, perr.Message, killContract)
	if strings.Contains(perr.Message, "磁盘空间不足") {
		t.Fatalf("信号终止被误判成磁盘满：%q", perr.Message)
	}
}

// TestErrorContractENOSPC 真实子进程报 ENOSPC（无门控）→ E_INTERNAL + diskContract，
// 且失败路径不残留半写文件。
func TestErrorContractENOSPC(t *testing.T) {
	dir := t.TempDir()
	dump := writeExecutable(t, filepath.Join(dir, "fake-mysqldump.sh"), contractENOSPCScript)
	cfg := realConfig(dir, "mysql", dump)

	raw, perr := mysqlop.Call("db-mysql.export",
		json.RawMessage(`{"instance":"primary","database":"kore_contract","file_path":"contract.sql"}`), cfg, nil)
	requireReadableFailure(t, callOutcome{raw: raw, perr: perr}, pluginapi.E_INTERNAL, "No space left on device")
	assertFaultContract(t, perr.Code, perr.Message, diskContract)
	if strings.Contains(perr.Message, "进程被信号") {
		t.Fatalf("磁盘满被误判成信号终止：%q", perr.Message)
	}
	if _, err := os.Stat(filepath.Join(dir, "contract.sql")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("导出失败后仍残留目标文件（半写）：stat err=%v", err)
	}
}

// TestErrorContractOrdinaryFailure 普通失败（负向对照）：客户端连接/鉴权失败必须仍走
// E_UPSTREAM +「mysql 客户端失败: <stderr>」——新增的信号/ENOSPC 分支不得扩大命中面。
func TestErrorContractOrdinaryFailure(t *testing.T) {
	dir := t.TempDir()
	bin := writeFakeMySQL(t, dir, contractOrdinaryScript)
	cfg := realConfig(dir, bin, bin)

	raw, perr := mysqlop.Call("db-mysql.query",
		json.RawMessage(`{"instance":"primary","sql":"SELECT 1"}`), cfg, nil)
	requireReadableFailure(t, callOutcome{raw: raw, perr: perr}, pluginapi.E_UPSTREAM, "mysql 客户端失败", "ERROR 1045")
	for _, unwanted := range []string{"进程被信号", "磁盘空间不足"} {
		if strings.Contains(perr.Message, unwanted) {
			t.Fatalf("普通失败被归成 %q：%q", unwanted, perr.Message)
		}
	}
}
