package boundary

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/pengtang1024/kore-plugin-db-mysql/internal/mysqlop"
	"github.com/pengtang1024/kore/pkg/pluginapi"
)

// TestBoundaryMalformedInput 汇总异常输入的代表性用例（从既有单元测试的 11 类攻击面
// 里取代表，走 mysqlop.Call 的公开方法面重放）：
//
//   - SQL 注入 / 多语句 / 写语句进只读入口
//   - 非法库名（反引号、分号）、超长标识符（>64）
//   - 用户/授权参数注入、ALL PRIVILEGES
//   - 超长 SQL、NUL 字节、params 非对象、limit 越界、未知方法/实例
//
// 每个用例都断言「精确错误码 + 关键提示 + 未触达执行面」：校验必须发生在执行面之前。
func TestBoundaryMalformedInput(t *testing.T) {
	longIdentifier := strings.Repeat("a", 65)
	longSQL := "SELECT '" + strings.Repeat("a", 64<<10) + "'"
	cases := []struct {
		name   string
		method string
		params string
		code   string
		wants  []string
	}{
		{
			name:   "createDatabase_sql_injection",
			method: "db-mysql.createDatabase",
			params: fmt.Sprintf(`{"instance":"primary","name":%q}`, "kore; DROP DATABASE kore"),
			code:   pluginapi.E_INVALID,
			wants:  []string{"数据库名"},
		},
		{
			name:   "createDatabase_backtick_identifier",
			method: "db-mysql.createDatabase",
			params: fmt.Sprintf(`{"instance":"primary","name":%q}`, "bad`name"),
			code:   pluginapi.E_INVALID,
			wants:  []string{"数据库名"},
		},
		{
			name:   "createDatabase_overlong_identifier",
			method: "db-mysql.createDatabase",
			params: fmt.Sprintf(`{"instance":"primary","name":%q}`, longIdentifier),
			code:   pluginapi.E_INVALID,
			wants:  []string{"数据库名"},
		},
		{
			name:   "dropDatabase_system_database",
			method: "db-mysql.dropDatabase",
			params: `{"instance":"primary","name":"mysql","confirm":true}`,
			code:   pluginapi.E_UNAUTHORIZED,
			wants:  []string{"系统库"},
		},
		{
			name:   "createUser_quote_injection",
			method: "db-mysql.createUser",
			params: `{"instance":"primary","user":"root'--","host":"localhost"}`,
			code:   pluginapi.E_INVALID,
			wants:  []string{"user"},
		},
		{
			name:   "grant_all_privileges",
			method: "db-mysql.grant",
			params: `{"instance":"primary","user":"app","database":"kore","privileges":["ALL PRIVILEGES"]}`,
			code:   pluginapi.E_INVALID,
			wants:  []string{"ALL PRIVILEGES"},
		},
		{
			name:   "grant_database_injection",
			method: "db-mysql.grant",
			params: `{"instance":"primary","user":"app","database":"kore; DROP DATABASE kore","privileges":["SELECT"]}`,
			code:   pluginapi.E_INVALID,
			wants:  []string{"数据库名"},
		},
		{
			name:   "changePassword_identifier_injection",
			method: "db-mysql.changePassword",
			params: `{"instance":"primary","user":"app` + "`" + `;--","password":"Str0ngPass!"}`,
			code:   pluginapi.E_INVALID,
			wants:  []string{"user"},
		},
		{
			name:   "query_write_statement",
			method: "db-mysql.query",
			params: `{"instance":"primary","sql":"DELETE FROM kore"}`,
			code:   pluginapi.E_INVALID,
			wants:  []string{"只读白名单"},
		},
		{
			name:   "query_multi_statement",
			method: "db-mysql.query",
			params: `{"instance":"primary","sql":"SELECT 1; DROP TABLE kore"}`,
			code:   pluginapi.E_INVALID,
			wants:  []string{"多条语句"},
		},
		{
			name:   "query_nul_byte",
			method: "db-mysql.query",
			params: "{\"instance\":\"primary\",\"sql\":\"SELECT 1\\u0000\"}",
			code:   pluginapi.E_INVALID,
			wants:  []string{"NUL"},
		},
		{
			name:   "query_overlong_sql",
			method: "db-mysql.query",
			params: fmt.Sprintf(`{"instance":"primary","sql":%q}`, longSQL),
			code:   pluginapi.E_INVALID,
			wants:  []string{"64 KiB"},
		},
		{
			name:   "query_params_not_object",
			method: "db-mysql.query",
			params: `["primary"]`,
			code:   pluginapi.E_INVALID,
			wants:  []string{"JSON 对象"},
		},
		{
			name:   "query_params_truncated_json",
			method: "db-mysql.query",
			params: `{"instance":`,
			code:   pluginapi.E_INVALID,
			wants:  []string{"解析失败"},
		},
		{
			name:   "query_limit_out_of_range",
			method: "db-mysql.query",
			params: `{"instance":"primary","sql":"SELECT 1","limit":1001}`,
			code:   pluginapi.E_INVALID,
			wants:  []string{"limit"},
		},
		{
			name:   "unknown_method",
			method: "db-mysql.nonexistent",
			params: `{}`,
			code:   pluginapi.E_NOTFOUND,
			wants:  []string{"未知方法"},
		},
		{
			name:   "unknown_instance",
			method: "db-mysql.query",
			params: `{"instance":"ghost","sql":"SELECT 1"}`,
			code:   pluginapi.E_NOTFOUND,
			wants:  []string{"未配置实例"},
		},
	}

	cfg := boundaryConfig("/bin/false", "/bin/false", t.TempDir())
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			exec := &tripwireExecutor{}
			result, perr := mysqlop.Call(tc.method, json.RawMessage(tc.params), cfg, exec)
			requireCode(t, perr, tc.code, tc.wants...)
			if result != nil {
				t.Fatalf("出错时不应带结果: %s", result)
			}
			if exec.calls != 0 {
				t.Fatalf("校验失败仍在执行面调用了 %d 次，期望 0 次", exec.calls)
			}
		})
	}
}

// TestBoundaryIdentifierBoundaries 覆盖标识符长度边界：64 合法通过校验、65 拒绝。
// 边界值必须两侧都测，只测拒绝无法证明上限值本身就是允许的。
func TestBoundaryIdentifierBoundaries(t *testing.T) {
	exec := &tripwireExecutor{}
	// 64 字符是合法上限：校验通过后落到执行面（tripwire 会返回错误），说明未在参数层被拒。
	okParams := fmt.Sprintf(`{"instance":"primary","name":%q}`, strings.Repeat("a", 64))
	_, perr := mysqlop.Call("db-mysql.createDatabase", json.RawMessage(okParams), boundaryConfig("/bin/false", "", ""), exec)
	if perr == nil || perr.Code != pluginapi.E_INTERNAL {
		t.Fatalf("64 字符标识符应通过参数校验并落到执行面（期望 tripwire 的 E_INTERNAL），实际=%v", perr)
	}
	if exec.calls != 1 {
		t.Fatalf("64 字符标识符应触达执行面 1 次，实际=%d", exec.calls)
	}
}

// TestBoundaryTableOpsReject 表/行/索引方法面的校验边界：非法标识符、超分页上限、
// 系统库禁写、缺 confirm/confirm_text 都必须在**触达执行面之前**返回精确错误码。
//
// 这一层是 0.7.0 新增方法的安全边界（标识符白名单 + 分页上限 + 系统库禁写），
// 与既有 TestBoundaryMalformedInput 同纪律：错误码精确、关键提示可见、exec.calls==0。
func TestBoundaryTableOpsReject(t *testing.T) {
	cfg := boundaryConfig("/bin/false", "/bin/false", t.TempDir())

	cases := []struct {
		name   string
		method string
		params string
		code   string
		wants  []string
	}{
		// 非法标识符：库名 / 表名 / 列名 / 索引名都必须过白名单。
		{
			name:   "tables_illegal_database",
			method: "db-mysql.tables",
			params: `{"instance":"primary","database":"app; DROP TABLE users"}`,
			code:   pluginapi.E_INVALID,
			wants:  []string{"数据库名"},
		},
		{
			name:   "tableRows_table_backtick",
			method: "db-mysql.tableRows",
			params: "{\"instance\":\"primary\",\"database\":\"app\",\"table\":\"users`; DROP TABLE x --\"}",
			code:   pluginapi.E_INVALID,
			wants:  []string{"表名"},
		},
		{
			name:   "tableRows_overlong_table",
			method: "db-mysql.tableRows",
			params: fmt.Sprintf(`{"instance":"primary","database":"app","table":%q}`, strings.Repeat("a", 65)),
			code:   pluginapi.E_INVALID,
			wants:  []string{"表名"},
		},
		{
			name:   "tableRows_illegal_column_in_where",
			method: "db-mysql.tableRows",
			params: `{"instance":"primary","database":"app","table":"users","where":[{"column":"id` + "`" + `","op":"=","value":{"kind":"number","value":"1"}}]}`,
			code:   pluginapi.E_INVALID,
			wants:  []string{"列名"},
		},
		{
			name:   "tableRows_illegal_where_op",
			method: "db-mysql.tableRows",
			params: `{"instance":"primary","database":"app","table":"users","where":[{"column":"id","op":"OR 1=1","value":{"kind":"number","value":"1"}}]}`,
			code:   pluginapi.E_INVALID,
			wants:  []string{"where.op"},
		},
		{
			name:   "tableRows_number_expression_value",
			method: "db-mysql.tableRows",
			params: `{"instance":"primary","database":"app","table":"users","where":[{"column":"id","op":"=","value":{"kind":"number","value":"1 OR 1=1"}}]}`,
			code:   pluginapi.E_INVALID,
			wants:  []string{"number 值非法"},
		},
		// 分页上限：0 取默认、1 与 200 是合法边界、201 必须拒绝。
		{
			name:   "tableRows_page_size_over_max",
			method: "db-mysql.tableRows",
			params: `{"instance":"primary","database":"app","table":"users","page_size":201}`,
			code:   pluginapi.E_INVALID,
			wants:  []string{"page_size", "200"},
		},
		{
			name:   "tableRows_page_size_zero_explicit",
			method: "db-mysql.tableRows",
			params: `{"instance":"primary","database":"app","table":"users","page_size":0,"page":1}`,
			code:   "", // 0 表示取默认值，不报错
		},
		{
			name:   "tableRows_negative_page",
			method: "db-mysql.tableRows",
			params: `{"instance":"primary","database":"app","table":"users","page":-1}`,
			code:   pluginapi.E_INVALID,
			wants:  []string{"page"},
		},
		// 系统库禁写：读允许（见 TestSystemDatabaseReadAllowed），写一律 E_UNAUTHORIZED。
		{
			name:   "insertRow_system_database",
			method: "db-mysql.insertRow",
			params: `{"instance":"primary","database":"mysql","table":"user","columns":["id"],"values":[{"kind":"number","value":"1"}],"confirm":true}`,
			code:   pluginapi.E_UNAUTHORIZED,
			wants:  []string{"系统库"},
		},
		{
			name:   "updateRow_system_database",
			method: "db-mysql.updateRow",
			params: `{"instance":"primary","database":"information_schema","table":"TABLES","columns":["x"],"values":[{"kind":"string","value":"y"}],"primary_key":[{"column":"id","op":"=","value":{"kind":"number","value":"1"}}],"confirm":true}`,
			code:   pluginapi.E_UNAUTHORIZED,
			wants:  []string{"系统库"},
		},
		{
			name:   "deleteRow_system_database",
			method: "db-mysql.deleteRow",
			params: `{"instance":"primary","database":"performance_schema","table":"t","primary_key":[{"column":"id","op":"=","value":{"kind":"number","value":"1"}}],"confirm":true}`,
			code:   pluginapi.E_UNAUTHORIZED,
			wants:  []string{"系统库"},
		},
		{
			name:   "createIndex_system_database",
			method: "db-mysql.createIndex",
			params: `{"instance":"primary","database":"sys","table":"t","name":"idx_t","columns":[{"column":"id"}],"confirm":true,"confirm_text":"CREATE INDEX"}`,
			code:   pluginapi.E_UNAUTHORIZED,
			wants:  []string{"系统库"},
		},
		{
			name:   "dropIndex_system_database",
			method: "db-mysql.dropIndex",
			params: `{"instance":"primary","database":"mysql","table":"user","name":"idx_u","confirm":true,"confirm_text":"DROP INDEX"}`,
			code:   pluginapi.E_UNAUTHORIZED,
			wants:  []string{"系统库"},
		},
		// 写操作确认语义：行写要 confirm=true，索引 DDL 还要 confirm_text。
		{
			name:   "insertRow_missing_confirm",
			method: "db-mysql.insertRow",
			params: `{"instance":"primary","database":"app","table":"users","columns":["id"],"values":[{"kind":"number","value":"1"}]}`,
			code:   pluginapi.E_INVALID,
			wants:  []string{"confirm"},
		},
		{
			name:   "dropIndex_missing_confirm_text",
			method: "db-mysql.dropIndex",
			params: `{"instance":"primary","database":"app","table":"users","name":"idx","confirm":true}`,
			code:   pluginapi.E_INVALID,
			wants:  []string{"confirm_text", "DROP INDEX"},
		},
		{
			name:   "createIndex_wrong_confirm_text",
			method: "db-mysql.createIndex",
			params: `{"instance":"primary","database":"app","table":"users","name":"idx","columns":[{"column":"id"}],"confirm":true,"confirm_text":"DROP TABLE"}`,
			code:   pluginapi.E_INVALID,
			wants:  []string{"confirm_text"},
		},
		// 行定位必须显式主键，且不接受 LIKE / null。
		{
			name:   "deleteRow_missing_primary_key",
			method: "db-mysql.deleteRow",
			params: `{"instance":"primary","database":"app","table":"users","confirm":true}`,
			code:   pluginapi.E_INVALID,
			wants:  []string{"primary_key"},
		},
		{
			name:   "deleteRow_primary_key_like",
			method: "db-mysql.deleteRow",
			params: `{"instance":"primary","database":"app","table":"users","confirm":true,"primary_key":[{"column":"name","op":"LIKE","value":{"kind":"string","value":"%a%"}}]}`,
			code:   pluginapi.E_INVALID,
			wants:  []string{"LIKE"},
		},
		{
			name:   "deleteRow_primary_key_null",
			method: "db-mysql.deleteRow",
			params: `{"instance":"primary","database":"app","table":"users","confirm":true,"primary_key":[{"column":"id","op":"=","value":{"kind":"null"}}]}`,
			code:   pluginapi.E_INVALID,
			wants:  []string{"null"},
		},
		// EXPLAIN 只读白名单：写语句 / 多语句 / 二次前缀都要在参数层被拦。
		{
			name:   "explain_write_statement",
			method: "db-mysql.explain",
			params: `{"instance":"primary","sql":"DELETE FROM users"}`,
			code:   pluginapi.E_INVALID,
			wants:  []string{"只读"},
		},
		{
			name:   "explain_multi_statement",
			method: "db-mysql.explain",
			params: `{"instance":"primary","sql":"SELECT 1; DROP TABLE users"}`,
			code:   pluginapi.E_INVALID,
			wants:  []string{"单条"},
		},
		{
			name:   "explain_illegal_database",
			method: "db-mysql.explain",
			params: "{\"instance\":\"primary\",\"database\":\"app`.users\",\"sql\":\"SELECT 1\"}",
			code:   pluginapi.E_INVALID,
			wants:  []string{"数据库名"},
		},
		// 索引列数上限 16。
		{
			name:   "createIndex_too_many_columns",
			method: "db-mysql.createIndex",
			params: `{"instance":"primary","database":"app","table":"users","name":"idx_many","columns":[` +
				strings.Repeat(`{"column":"c"},`, 16) + `{"column":"c"}],"confirm":true,"confirm_text":"CREATE INDEX"}`,
			code:  pluginapi.E_INVALID,
			wants: []string{"columns"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			exec := &tripwireExecutor{}
			result, perr := mysqlop.Call(tc.method, json.RawMessage(tc.params), cfg, exec)
			if tc.code == "" {
				// 合法边界：应触达执行面一次（tripwire 返回错误证明校验已通过）。
				if exec.calls != 1 {
					t.Fatalf("合法边界应触达执行面 1 次，实际 %d（错误=%v）", exec.calls, perr)
				}
				return
			}
			requireCode(t, perr, tc.code, tc.wants...)
			if result != nil {
				t.Fatalf("出错时不应带结果: %s", result)
			}
			if exec.calls != 0 {
				t.Fatalf("校验失败仍在执行面调用了 %d 次，期望 0 次", exec.calls)
			}
		})
	}
}

// TestSystemDatabaseReadAllowed 系统库禁写不禁读：tables/tableRows/describeTable/
// indexes/explain 对系统库必须放行（否则巡检与只读审计无法进行）。
func TestSystemDatabaseReadAllowed(t *testing.T) {
	cfg := boundaryConfig("/bin/false", "/bin/false", t.TempDir())
	reads := []struct {
		name   string
		method string
		params string
	}{
		{"tables", "db-mysql.tables", `{"instance":"primary","database":"mysql"}`},
		{"tableRows", "db-mysql.tableRows", `{"instance":"primary","database":"information_schema","table":"TABLES"}`},
		{"describeTable", "db-mysql.describeTable", `{"instance":"primary","database":"performance_schema","table":"threads"}`},
		{"indexes", "db-mysql.indexes", `{"instance":"primary","database":"sys","table":"x"}`},
		{"explain", "db-mysql.explain", `{"instance":"primary","database":"mysql","sql":"SELECT * FROM user"}`},
	}
	for _, tc := range reads {
		t.Run(tc.name, func(t *testing.T) {
			exec := &tripwireExecutor{}
			_, _ = mysqlop.Call(tc.method, json.RawMessage(tc.params), cfg, exec)
			if exec.calls != 1 {
				t.Fatalf("系统库只读方法应触达执行面 1 次（禁写不禁读），实际 %d", exec.calls)
			}
		})
	}
}
