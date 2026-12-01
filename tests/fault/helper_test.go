// Package fault 对 db-mysql 插件做四类故障注入，验证方法级错误返回。
// 每个用例向 mysqlop.Call 的执行面注入一种故障，断言方法返回的结构化错误码。
package fault

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pengtang1024/kore-plugin-db-mysql/internal/mysqlop"
	"github.com/pengtang1024/kore/pkg/pluginapi"
)

// faultExportDir 是故障用例的导出白名单根，由 TestMain 创建临时目录并清理：
// L2 的 export/import 先过路径校验，未配置导出目录会在触达执行面之前返回 E_INVALID。
var faultExportDir string

// testConfig 是带一个实例、已声明 system:admin 的插件配置（导出目录在 TestMain 里补齐）。
var testConfig = mysqlop.Config{
	Bin:     "mysql",
	Timeout: 0,
	Admin:   true,
	Instances: []mysqlop.InstanceConfig{
		{Name: "primary", Host: "127.0.0.1", Port: 3306, User: "root"},
	},
}

// TestMain 准备临时导出目录与一个可导入的种子文件（import 要求文件已存在），结束后清理。
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "kore-db-mysql-fault-")
	if err != nil {
		os.Exit(1)
	}
	faultExportDir = dir
	testConfig.ExportDir = dir
	if err := os.WriteFile(filepath.Join(dir, "fault-seed.sql"), []byte("SELECT 1;\n"), 0o600); err != nil {
		_ = os.RemoveAll(dir)
		os.Exit(1)
	}
	code := m.Run()
	// 兜底 sweep：覆盖 panic / 提前退出等 t.Cleanup 跑不到的路径（不改退出码语义）。
	sweepFailedFaultScopes()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// faultExecutor 按注入类别让每个方法都失败，模拟四类运行时故障。
type faultExecutor struct {
	kind mysqlop.FaultKind
}

func (f faultExecutor) fail(what string) error {
	return mysqlop.NewFaultError(f.kind, what+" 执行面故障")
}

func (f faultExecutor) Instances(instances []mysqlop.InstanceConfig) ([]mysqlop.InstanceStatus, error) {
	return nil, f.fail("instances")
}

func (f faultExecutor) Databases(instance mysqlop.InstanceConfig, includeSystem bool) ([]string, error) {
	return nil, f.fail("databases")
}

func (f faultExecutor) Query(instance mysqlop.InstanceConfig, sql string, limit int) (mysqlop.QueryResult, error) {
	return mysqlop.QueryResult{}, f.fail("query")
}

func (f faultExecutor) Status(instance mysqlop.InstanceConfig) (mysqlop.StatusResult, error) {
	return mysqlop.StatusResult{}, f.fail("status")
}

func (f faultExecutor) CreateDatabase(instance mysqlop.InstanceConfig, name, charset, collation string) (bool, error) {
	return false, f.fail("createDatabase")
}

func (f faultExecutor) DropDatabase(instance mysqlop.InstanceConfig, name string) (bool, error) {
	return false, f.fail("dropDatabase")
}

func (f faultExecutor) CreateUser(instance mysqlop.InstanceConfig, user, host, password string) (bool, error) {
	return false, f.fail("createUser")
}

func (f faultExecutor) ChangePassword(instance mysqlop.InstanceConfig, user, host, password string) (bool, error) {
	return false, f.fail("changePassword")
}

func (f faultExecutor) DropUser(instance mysqlop.InstanceConfig, user, host string) (bool, error) {
	return false, f.fail("dropUser")
}

func (f faultExecutor) Grant(instance mysqlop.InstanceConfig, user, host, database string, privileges []string) error {
	return f.fail("grant")
}

func (f faultExecutor) Export(instance mysqlop.InstanceConfig, database string, tables []string, filePath string) (int64, error) {
	return 0, f.fail("export")
}

func (f faultExecutor) Import(instance mysqlop.InstanceConfig, database, filePath string) error {
	return f.fail("import")
}

func (f faultExecutor) Tables(instance mysqlop.InstanceConfig, database string) ([]string, error) {
	return nil, f.fail("tables")
}

func (f faultExecutor) TableRows(instance mysqlop.InstanceConfig, database, table, whereSQL, orderSQL string, whereValues []string, offset, pageSize int) (mysqlop.TableRowsResult, error) {
	return mysqlop.TableRowsResult{}, f.fail("tableRows")
}

func (f faultExecutor) TableCount(instance mysqlop.InstanceConfig, database, table, whereSQL string, whereValues []string) (int64, error) {
	return 0, f.fail("tableCount")
}

func (f faultExecutor) InsertRow(instance mysqlop.InstanceConfig, database, table string, columns []string, values []mysqlop.TableRowValue) (int64, error) {
	return 0, f.fail("insertRow")
}

func (f faultExecutor) UpdateRow(instance mysqlop.InstanceConfig, database, table string, columns []string, values []mysqlop.TableRowValue, whereSQL string, whereValues []string) (int64, error) {
	return 0, f.fail("updateRow")
}

func (f faultExecutor) DeleteRow(instance mysqlop.InstanceConfig, database, table, whereSQL string, whereValues []string) (int64, error) {
	return 0, f.fail("deleteRow")
}

func (f faultExecutor) DescribeTable(instance mysqlop.InstanceConfig, database, table string) (mysqlop.TableSchema, error) {
	return mysqlop.TableSchema{}, f.fail("describeTable")
}

func (f faultExecutor) Indexes(instance mysqlop.InstanceConfig, database, table string) ([]mysqlop.TableIndexSchema, error) {
	return nil, f.fail("indexes")
}

func (f faultExecutor) CreateIndex(instance mysqlop.InstanceConfig, database, table, name string, columns []mysqlop.TableIndexColumn, unique bool) error {
	return f.fail("createIndex")
}

func (f faultExecutor) DropIndex(instance mysqlop.InstanceConfig, database, table, name string) error {
	return f.fail("dropIndex")
}

func (f faultExecutor) Explain(instance mysqlop.InstanceConfig, database, sql string, limit int) (mysqlop.ExplainResult, error) {
	return mysqlop.ExplainResult{}, f.fail("explain")
}

// okExecutor 是无故障执行面，用于 sanity 反证。
type okExecutor struct{}

func (okExecutor) Instances(instances []mysqlop.InstanceConfig) ([]mysqlop.InstanceStatus, error) {
	return []mysqlop.InstanceStatus{}, nil
}

func (okExecutor) Databases(instance mysqlop.InstanceConfig, includeSystem bool) ([]string, error) {
	return []string{}, nil
}

func (okExecutor) Query(instance mysqlop.InstanceConfig, sql string, limit int) (mysqlop.QueryResult, error) {
	return mysqlop.QueryResult{Columns: []string{}, Rows: []json.RawMessage{}}, nil
}

func (okExecutor) Status(instance mysqlop.InstanceConfig) (mysqlop.StatusResult, error) {
	return mysqlop.StatusResult{Instance: instance.Name, Version: "8.0.0"}, nil
}

func (okExecutor) CreateDatabase(instance mysqlop.InstanceConfig, name, charset, collation string) (bool, error) {
	return true, nil
}

func (okExecutor) DropDatabase(instance mysqlop.InstanceConfig, name string) (bool, error) {
	return true, nil
}

func (okExecutor) CreateUser(instance mysqlop.InstanceConfig, user, host, password string) (bool, error) {
	return true, nil
}

func (okExecutor) ChangePassword(instance mysqlop.InstanceConfig, user, host, password string) (bool, error) {
	return true, nil
}

func (okExecutor) DropUser(instance mysqlop.InstanceConfig, user, host string) (bool, error) {
	return true, nil
}

func (okExecutor) Grant(instance mysqlop.InstanceConfig, user, host, database string, privileges []string) error {
	return nil
}

func (okExecutor) Export(instance mysqlop.InstanceConfig, database string, tables []string, filePath string) (int64, error) {
	return 1, nil
}

func (okExecutor) Import(instance mysqlop.InstanceConfig, database, filePath string) error {
	return nil
}

func (okExecutor) Tables(instance mysqlop.InstanceConfig, database string) ([]string, error) {
	return []string{}, nil
}

func (okExecutor) TableRows(instance mysqlop.InstanceConfig, database, table, whereSQL, orderSQL string, whereValues []string, offset, pageSize int) (mysqlop.TableRowsResult, error) {
	return mysqlop.TableRowsResult{Columns: []string{}, Rows: []json.RawMessage{}}, nil
}

func (okExecutor) TableCount(instance mysqlop.InstanceConfig, database, table, whereSQL string, whereValues []string) (int64, error) {
	return 0, nil
}

func (okExecutor) InsertRow(instance mysqlop.InstanceConfig, database, table string, columns []string, values []mysqlop.TableRowValue) (int64, error) {
	return 1, nil
}

func (okExecutor) UpdateRow(instance mysqlop.InstanceConfig, database, table string, columns []string, values []mysqlop.TableRowValue, whereSQL string, whereValues []string) (int64, error) {
	return 1, nil
}

func (okExecutor) DeleteRow(instance mysqlop.InstanceConfig, database, table, whereSQL string, whereValues []string) (int64, error) {
	return 1, nil
}

func (okExecutor) DescribeTable(instance mysqlop.InstanceConfig, database, table string) (mysqlop.TableSchema, error) {
	return mysqlop.TableSchema{Database: database, Table: table, Columns: []mysqlop.TableColumnSchema{}, Indexes: []mysqlop.TableIndexSchema{}, PrimaryKey: []string{}, ForeignKeys: []mysqlop.TableForeignKey{}}, nil
}

func (okExecutor) Indexes(instance mysqlop.InstanceConfig, database, table string) ([]mysqlop.TableIndexSchema, error) {
	return []mysqlop.TableIndexSchema{}, nil
}

func (okExecutor) CreateIndex(instance mysqlop.InstanceConfig, database, table, name string, columns []mysqlop.TableIndexColumn, unique bool) error {
	return nil
}

func (okExecutor) DropIndex(instance mysqlop.InstanceConfig, database, table, name string) error {
	return nil
}

func (okExecutor) Explain(instance mysqlop.InstanceConfig, database, sql string, limit int) (mysqlop.ExplainResult, error) {
	return mysqlop.ExplainResult{Columns: []string{}, Rows: []json.RawMessage{}}, nil
}

// methods 是全部方法及其合法参数（含 L2 写操作）。
var methods = []struct {
	name   string
	method string
	params string
}{
	{"instances", "db-mysql.instances", `{}`},
	{"databases", "db-mysql.databases", `{"instance":"primary"}`},
	{"query", "db-mysql.query", `{"instance":"primary","sql":"SELECT 1"}`},
	{"status", "db-mysql.status", `{"instance":"primary"}`},
	{"createDatabase", "db-mysql.createDatabase", `{"instance":"primary","name":"kore_fault"}`},
	{"dropDatabase", "db-mysql.dropDatabase", `{"instance":"primary","name":"kore_fault","confirm":true}`},
	{"createUser", "db-mysql.createUser", `{"instance":"primary","user":"kore_fault_user"}`},
	{"dropUser", "db-mysql.dropUser", `{"instance":"primary","user":"kore_fault_user","confirm":true}`},
	{"changePassword", "db-mysql.changePassword", `{"instance":"primary","user":"kore_fault_user","password":"Str0ngPass!","confirm":true}`},
	{"grant", "db-mysql.grant", `{"instance":"primary","user":"kore_fault_user","database":"kore_fault","privileges":["SELECT"]}`},
	{"export", "db-mysql.export", `{"instance":"primary","database":"kore_fault","file_path":"fault.sql"}`},
	{"import", "db-mysql.import", `{"instance":"primary","database":"kore_fault","file_path":"fault-seed.sql"}`},
	{"slowlog", "db-mysql.slowlog", `{"instance":"primary"}`},
	// 表/行/索引/EXPLAIN 方法面（0.7.0 新增）：故障注入必须覆盖全部方法，
	// 否则新方法在四类故障下的错误契约无人守。
	{"tables", "db-mysql.tables", `{"instance":"primary","database":"kore_fault"}`},
	{"tableRows", "db-mysql.tableRows", `{"instance":"primary","database":"kore_fault","table":"demo"}`},
	{"insertRow", "db-mysql.insertRow", `{"instance":"primary","database":"kore_fault","table":"demo","columns":["id"],"values":[{"kind":"number","value":"1"}],"confirm":true}`},
	{"updateRow", "db-mysql.updateRow", `{"instance":"primary","database":"kore_fault","table":"demo","columns":["name"],"values":[{"kind":"string","value":"x"}],"primary_key":[{"column":"id","op":"=","value":{"kind":"number","value":"1"}}],"confirm":true}`},
	{"deleteRow", "db-mysql.deleteRow", `{"instance":"primary","database":"kore_fault","table":"demo","primary_key":[{"column":"id","op":"=","value":{"kind":"number","value":"1"}}],"confirm":true}`},
	{"describeTable", "db-mysql.describeTable", `{"instance":"primary","database":"kore_fault","table":"demo"}`},
	{"indexes", "db-mysql.indexes", `{"instance":"primary","database":"kore_fault","table":"demo"}`},
	{"createIndex", "db-mysql.createIndex", `{"instance":"primary","database":"kore_fault","table":"demo","name":"idx_demo_id","columns":[{"column":"id"}],"confirm":true,"confirm_text":"CREATE INDEX"}`},
	{"dropIndex", "db-mysql.dropIndex", `{"instance":"primary","database":"kore_fault","table":"demo","name":"idx_demo_id","confirm":true,"confirm_text":"DROP INDEX"}`},
	{"explain", "db-mysql.explain", `{"instance":"primary","database":"kore_fault","sql":"SELECT * FROM demo"}`},
}

// faultContract 是「同一故障、同一错误契约」的唯一真源：合成注入（faultExecutor）与
// 真实故障（真实子进程 SIGKILL / 内核 ENOSPC）共用同一份期望——错误码 + 文案片段。
//
// 为什么不在两条路径各写一份断言：0.6.1 之前合成路径断言 E_INTERNAL「磁盘满」，真实
// 路径却是 E_UPSTREAM「No space left on device」，同一物理故障给出两个协议码；把期望
// 收敛到契约常量后，任一条路径改文案都会让另一条真实用例立刻变红。
type faultContract struct {
	code      string
	fragments []string
}

var (
	// killContract：进程被信号 9 终止（真实 SIGKILL 的 N 来自 WaitStatus，合成固定 SIGKILL）。
	killContract = faultContract{
		code:      pluginapi.E_UPSTREAM,
		fragments: []string{"进程被信号 9 终止", "（signal: killed）"},
	}
	// diskContract：磁盘满统一 E_INTERNAL +「磁盘空间不足」+ 可操作提示（真实内核 ENOSPC 同契）。
	diskContract = faultContract{
		code:      pluginapi.E_INTERNAL,
		fragments: []string{"磁盘空间不足", "KORE_DB_EXPORT_DIR"},
	}
	// timeoutContract / cgroupContract：合成注入侧的现状契约（13 方法面的
	// FaultKind→协议码映射）。真实超时（real_timeout_test.go）复用 timeoutContract 的
	// 「超时」片段，并额外硬断言生产文案「操作超时（100ms）…已终止 mysql 客户端」；
	// 真实 cgroup OOM（real_cgroup_test.go）由内核 SIGKILL 终结，归 killContract——合成
	// cgroup 的 E_UNSUPPORTED 只表示「插件不自己实现 cgroup 限额」，不是真实 OOM 的协议码。
	timeoutContract = faultContract{code: pluginapi.E_UPSTREAM, fragments: []string{"超时"}}
	cgroupContract  = faultContract{code: pluginapi.E_UNSUPPORTED, fragments: []string{"cgroup"}}
)

// assertFaultContract 断言一次失败符合给定契约：错误码相等且文案含全部片段。
// 合成用例与真实用例都调它——契约只有一份。
func assertFaultContract(t *testing.T, code, message string, contract faultContract) {
	t.Helper()
	if code != contract.code {
		t.Fatalf("错误码=%q，期望 %q（message=%q）", code, contract.code, message)
	}
	for _, fragment := range contract.fragments {
		if !strings.Contains(message, fragment) {
			t.Fatalf("错误信息 %q 未含契约片段 %q（错误码 %q）", message, fragment, code)
		}
	}
}

// assertFault 对每个方法注入故障，断言返回 nil 结果 + 符合契约的错误码与文案。
func assertFault(t *testing.T, kind mysqlop.FaultKind, contract faultContract) {
	t.Helper()
	exec := faultExecutor{kind: kind}
	for _, m := range methods {
		t.Run(m.name, func(t *testing.T) {
			result, perr := mysqlop.Call(m.method, json.RawMessage(m.params), testConfig, exec)
			if perr == nil {
				t.Fatalf("%s 注入 %s 后未返回错误（结果=%s）", m.method, kind, result)
			}
			if result != nil {
				t.Fatalf("%s 出错时不应带结果: %s", m.method, result)
			}
			assertFaultContract(t, perr.Code, perr.Message, contract)
		})
	}
}

// sanityNoFault 验证无故障时四方法正常返回，证明故障断言不是"永远失败"的假通过。
func sanityNoFault(t *testing.T) {
	t.Helper()
	for _, m := range methods {
		result, perr := mysqlop.Call(m.method, json.RawMessage(m.params), testConfig, okExecutor{})
		if perr != nil {
			t.Fatalf("无故障时 %s 意外返回错误: %v", m.method, perr)
		}
		if len(result) == 0 {
			t.Fatalf("无故障时 %s 返回空结果", m.method)
		}
	}
}

// verifyErrorContract 断言错误体是标准协议结构。
func verifyErrorContract(t *testing.T, perr *pluginapi.Error) {
	t.Helper()
	if perr == nil {
		t.Fatal("错误体为 nil")
	}
	if perr.Code == "" || perr.Message == "" {
		t.Fatalf("错误体字段不完整: %+v", perr)
	}
}
