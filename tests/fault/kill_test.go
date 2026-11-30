package fault

import (
	"encoding/json"
	"testing"

	"github.com/pengtang1024/kore-plugin-db-mysql/internal/mysqlop"
)

// TestKillFault 注入 kill -9（进程被信号终止），断言四方法符合 killContract：
// E_UPSTREAM +「进程被信号 9 终止（signal: killed）」+ 带出故障详情。
func TestKillFault(t *testing.T) {
	assertFault(t, mysqlop.FaultKill, killContract)
}

// TestKillFaultContract 单独验证 kill 故障的错误体结构完整（真实调用，非空壳）。
func TestKillFaultContract(t *testing.T) {
	_, perr := mysqlop.Call("db-mysql.instances", json.RawMessage(`{"instance":"primary"}`), testConfig, faultExecutor{kind: mysqlop.FaultKill})
	verifyErrorContract(t, perr)
}
