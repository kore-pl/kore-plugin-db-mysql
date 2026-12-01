package mysqlop

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/pengtang1024/kore/pkg/pluginapi"
)

func tableOpsConfig() Config {
	cfg := callTestConfig()
	cfg.Admin = true
	return cfg
}

// TestTableOpsMethodSurface 新增 10 个方法都进入 businessVerb 并能被 Call 分发。
func TestTableOpsMethodSurface(t *testing.T) {
	for _, verb := range []string{
		"tables", "tableRows", "insertRow", "updateRow", "deleteRow",
		"describeTable", "indexes", "createIndex", "dropIndex", "explain",
	} {
		got, ok := businessVerb("db-mysql." + verb)
		if !ok || got != verb {
			t.Fatalf("businessVerb(db-mysql.%s)=(%q,%v)", verb, got, ok)
		}
	}
}

// TestTableOpsSQLInjectionGuards SQL 构造纯函数：标识符白名单、值绑定、禁用 SELECT *。
func TestTableOpsSQLInjectionGuards(t *testing.T) {
	cases := []struct {
		name string
		fn   func() *pluginapi.Error
	}{
		{"database quote", func() *pluginapi.Error { return validateTableRef("db`; DROP TABLE x", "users", false) }},
		{"table semicolon", func() *pluginapi.Error { return validateTableRef("app", "u; DROP TABLE x", false) }},
		{"column quote", func() *pluginapi.Error { return validateColumnName("`id`") }},
		{"number expression", func() *pluginapi.Error {
			_, _, _, perr := normalizeRowValue(TableRowValue{Kind: "number", Value: "1 OR 1=1"})
			return perr
		}},
		{"primary key null", func() *pluginapi.Error {
			return validatePrimaryKey([]TableWhereCondition{{Column: "id", Op: "=", Value: TableRowValue{Kind: "null"}}})
		}},
		{"explain write", func() *pluginapi.Error { return validateExplainSQL("DELETE FROM users") }},
		{"explain explain analyze", func() *pluginapi.Error { return validateExplainSQL("EXPLAIN ANALYZE DELETE FROM users") }},
	}
	for _, c := range cases {
		if perr := c.fn(); perr == nil || perr.Code != pluginapi.E_INVALID {
			t.Fatalf("%s 未被 E_INVALID 拒绝: %v", c.name, perr)
		}
	}
	template, values, perr := insertSQL("app", "users", []string{"id", "name"}, []TableRowValue{
		{Kind: "number", Value: "1"}, {Kind: "string", Value: "a'; DROP TABLE users; --"},
	})
	if perr != nil {
		t.Fatalf("insertSQL 失败: %v", perr)
	}
	if !strings.Contains(template, "INSERT INTO `app`.`users` (`id`, `name`) VALUES (?, ?)") {
		t.Fatalf("insertSQL 模板异常: %s", template)
	}
	if len(values) != 2 || values[1] != "a'; DROP TABLE users; --" {
		t.Fatalf("insertSQL 绑定值异常: %v", values)
	}
	rowsSQL, _ := tableRowsSQL("app", "users", []string{"id", "name"}, "", " ORDER BY id ASC", nil, 10, 0)
	if strings.Contains(rowsSQL, "SELECT *") {
		t.Fatalf("tableRows 禁止 SELECT *: %s", rowsSQL)
	}
}

// TestTableRowsPaginationAndCount tableRows 页码/上限/总数闭环。
func TestTableRowsPaginationAndCount(t *testing.T) {
	fake := &fakeExecutor{}
	params := json.RawMessage(`{"instance":"primary","database":"app","table":"users","page":2,"page_size":10,"where":[{"column":"status","op":"=","value":{"kind":"string","value":"active"}}],"order":[{"column":"id","direction":"desc"}]}`)
	raw, perr := Call("db-mysql.tableRows", params, tableOpsConfig(), fake)
	if perr != nil {
		t.Fatalf("tableRows 失败: %v", perr)
	}
	var result TableRowsResult
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatalf("解析结果失败: %v", err)
	}
	if result.Page != 2 || result.PageSize != 10 || result.Count != 1 || result.RowCount != 1 {
		t.Fatalf("tableRows 结果异常: %+v", result)
	}
	if fake.lastOffset != 10 || fake.lastPageSize != 10 {
		t.Fatalf("分页未透传: offset=%d size=%d", fake.lastOffset, fake.lastPageSize)
	}
	if !strings.Contains(fake.lastSQLTemplate, "`status` = ?") || !strings.Contains(fake.lastSQLTemplate, "ORDER BY `id` DESC") {
		t.Fatalf("where/order 未正确构造: %s", fake.lastSQLTemplate)
	}
	if len(fake.lastValues) != 1 || fake.lastValues[0] != "active" {
		t.Fatalf("绑定值异常: %v", fake.lastValues)
	}
	_, perr = Call("db-mysql.tableRows", json.RawMessage(`{"database":"app","table":"users","page_size":201}`), tableOpsConfig(), fake)
	if perr == nil || perr.Code != pluginapi.E_INVALID {
		t.Fatalf("page_size 越界未被拒绝: %v", perr)
	}
}

// TestRowWritesRequireAdminConfirmAndPrimaryKey 写操作两级确认 + 主键定位。
func TestRowWritesRequireAdminConfirmAndPrimaryKey(t *testing.T) {
	writes := []struct {
		method string
		params string
	}{
		{"insertRow", `{"database":"app","table":"users","confirm":true,"columns":["id"],"values":[{"kind":"number","value":"1"}]}`},
		{"updateRow", `{"database":"app","table":"users","confirm":true,"columns":["name"],"values":[{"kind":"string","value":"x"}],"primary_key":[{"column":"id","op":"=","value":{"kind":"number","value":"1"}}]}`},
		{"deleteRow", `{"database":"app","table":"users","confirm":true,"primary_key":[{"column":"id","op":"=","value":{"kind":"number","value":"1"}}]}`},
		{"createIndex", `{"database":"app","table":"users","confirm":true,"name":"idx_users_id","columns":[{"column":"id","sub_part":0}]}`},
		{"dropIndex", `{"database":"app","table":"users","confirm":true,"name":"idx_users_id"}`},
	}
	for _, w := range writes {
		cfg := tableOpsConfig()
		cfg.Admin = false
		if _, perr := Call("db-mysql."+w.method, json.RawMessage([]byte(w.params)), cfg, &fakeExecutor{}); perr == nil || perr.Code != pluginapi.E_UNAUTHORIZED {
			t.Fatalf("%s 非 admin 未被拒绝: %v", w.method, perr)
		}
		noConfirm := strings.Replace(w.params, `"confirm":true`, `"confirm":false`, 1)
		if _, perr := Call("db-mysql."+w.method, json.RawMessage([]byte(noConfirm)), tableOpsConfig(), &fakeExecutor{}); perr == nil || perr.Code != pluginapi.E_INVALID {
			t.Fatalf("%s 缺 confirm 未被拒绝: %v", w.method, perr)
		}
	}
	// deleteRow 缺主键必须拒绝。
	if _, perr := Call("db-mysql.deleteRow", json.RawMessage(`{"database":"app","table":"users","confirm":true}`), tableOpsConfig(), &fakeExecutor{}); perr == nil || perr.Code != pluginapi.E_INVALID {
		t.Fatalf("deleteRow 缺主键未被拒绝: %v", perr)
	}
	// 系统库写操作必须拒绝。
	if _, perr := Call("db-mysql.deleteRow", json.RawMessage(`{"database":"mysql","table":"user","confirm":true,"primary_key":[{"column":"id","op":"=","value":{"kind":"number","value":"1"}}]}`), tableOpsConfig(), &fakeExecutor{}); perr == nil || perr.Code != pluginapi.E_UNAUTHORIZED {
		t.Fatalf("系统库写未被拒绝: %v", perr)
	}
}

// TestTableSchemaAndIndexesExplicit describeTable/indexes 返回显式结构。
func TestTableSchemaAndIndexesExplicit(t *testing.T) {
	fake := &fakeExecutor{
		lastTableSchema: TableSchema{Database: "app", Table: "users", Engine: "InnoDB", Columns: []TableColumnSchema{{Name: "id", DataType: "bigint", OrdinalPosition: 1}}, PrimaryKey: []string{"id"}},
		lastIndexes:     []TableIndexSchema{{Name: "PRIMARY", Unique: true, Columns: []TableIndexColumn{{Column: "id"}}}},
	}
	raw, perr := Call("db-mysql.describeTable", json.RawMessage(`{"database":"app","table":"users"}`), tableOpsConfig(), fake)
	if perr != nil {
		t.Fatalf("describeTable 失败: %v", perr)
	}
	var schema TableSchema
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatalf("解析 describeTable 结果失败: %v", err)
	}
	if schema.Engine != "InnoDB" || len(schema.Columns) != 1 || schema.Columns[0].Name != "id" {
		t.Fatalf("describeTable 结果异常: %+v", schema)
	}
	raw, perr = Call("db-mysql.indexes", json.RawMessage(`{"database":"app","table":"users"}`), tableOpsConfig(), fake)
	if perr != nil {
		t.Fatalf("indexes 失败: %v", perr)
	}
	var idx TableIndexesResult
	if err := json.Unmarshal(raw, &idx); err != nil || idx.Count != 1 || idx.Indexes[0].Name != "PRIMARY" {
		t.Fatalf("indexes 结果异常: %s %v", raw, err)
	}
}

// TestExplainReadOnlyPrefix explain 只接受 SELECT/SHOW/EXPLAIN，写语句拒绝且不触达执行面。
func TestExplainReadOnlyPrefix(t *testing.T) {
	for _, sql := range []string{"UPDATE users SET name='x'", "SELECT 1; DROP TABLE users", "SHOW TABLES; SELECT 1"} {
		fake := &fakeExecutor{}
		params, _ := json.Marshal(map[string]string{"sql": sql, "database": "app"})
		if _, perr := Call("db-mysql.explain", params, tableOpsConfig(), fake); perr == nil || perr.Code != pluginapi.E_INVALID {
			t.Fatalf("explain sql=%q 未被拒绝: %v", sql, perr)
		}
		if fake.tableOpsCalls != 0 {
			t.Fatalf("explain sql=%q 被拒后仍触达执行面", sql)
		}
	}
	fake := &fakeExecutor{}
	raw, perr := Call("db-mysql.explain", json.RawMessage(`{"database":"app","sql":"SELECT * FROM users"}`), tableOpsConfig(), fake)
	if perr != nil {
		t.Fatalf("explain SELECT 失败: %v", perr)
	}
	var result ExplainResult
	if err := json.Unmarshal(raw, &result); err != nil || result.SQL != "SELECT * FROM users" {
		t.Fatalf("explain 结果异常: %s %v", raw, err)
	}
}

// TestTablesListNeedsNoTable tables 是「按库列表」，只传 database 必须成功。
//
// 回归 task-193 遗留实现缺陷：callTables 复用 validateTableRef(database, table)，
// 于是 tables 被强制要求 table 参数（"表名不得为空"），E2E STEP3 与任何正常调用都过不去。
func TestTablesListNeedsNoTable(t *testing.T) {
	fake := &fakeExecutor{}
	raw, perr := Call("db-mysql.tables", json.RawMessage(`{"database":"app"}`), tableOpsConfig(), fake)
	if perr != nil {
		t.Fatalf("tables 只给 database 应成功，实际: %s: %s", perr.Code, perr.Message)
	}
	var result TableListResult
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatalf("解析 tables 结果失败: %v", err)
	}
	if result.Count != 2 || result.Database != "app" || result.Instance != "primary" {
		t.Fatalf("tables 结果异常: %+v", result)
	}
	// 库名仍必须过白名单（放开 table 不等于放开 database）。
	if _, perr := Call("db-mysql.tables", json.RawMessage(`{"database":"app; DROP TABLE x"}`), tableOpsConfig(), &fakeExecutor{}); perr == nil || perr.Code != pluginapi.E_INVALID {
		t.Fatalf("非法库名未被拒绝: %v", perr)
	}
	// 系统库读是允许的（禁写不禁读），但要真的落到执行面。
	sysFake := &fakeExecutor{}
	if _, perr := Call("db-mysql.tables", json.RawMessage(`{"database":"mysql"}`), tableOpsConfig(), sysFake); perr != nil {
		t.Fatalf("系统库只读列表不应被拒绝: %v", perr)
	}
	if sysFake.tableOpsCalls != 1 {
		t.Fatalf("系统库只读列表应触达执行面 1 次，实际 %d", sysFake.tableOpsCalls)
	}
}

// TestInsertRowNullValueIsPreserved 行写入必须保留 NULL：kind=null 在模板里落成 NULL
// 字面量、不产生绑定项，因此执行面收到的必须是完整 []TableRowValue，而不是被压成
// []string 再还原（旧实现会丢 NULL 并让 columns/values 数量不一致 → E_INVALID）。
func TestInsertRowNullValueIsPreserved(t *testing.T) {
	fake := &fakeExecutor{}
	params := `{"database":"app","table":"demo","columns":["id","name","note"],` +
		`"values":[{"kind":"number","value":"1"},{"kind":"string","value":"alice"},{"kind":"null"}],"confirm":true}`
	if _, perr := Call("db-mysql.insertRow", json.RawMessage(params), tableOpsConfig(), fake); perr != nil {
		t.Fatalf("insertRow 带 NULL 应成功，实际: %s: %s", perr.Code, perr.Message)
	}
	if len(fake.lastRowValues) != 3 {
		t.Fatalf("执行面应收到 3 个显式值，实际 %d: %+v", len(fake.lastRowValues), fake.lastRowValues)
	}
	if fake.lastRowValues[2].Kind != "null" {
		t.Fatalf("第 3 个值应为 null，实际 %+v", fake.lastRowValues[2])
	}
	// SQL 模板层：NULL 落字面量、不绑定。
	template, values, perr := insertSQL("app", "demo", []string{"id", "name", "note"}, fake.lastRowValues)
	if perr != nil {
		t.Fatalf("insertSQL 失败: %v", perr)
	}
	if !strings.HasSuffix(template, "VALUES (?, ?, NULL)") {
		t.Fatalf("NULL 未落成 SQL 字面量: %s", template)
	}
	if len(values) != 2 {
		t.Fatalf("绑定值应为 2（NULL 不绑定），实际 %d: %v", len(values), values)
	}
	// updateRow 同路径：SET note = NULL 且只绑定两个值。
	updateParams := `{"database":"app","table":"demo","columns":["name","note"],` +
		`"values":[{"kind":"string","value":"bob"},{"kind":"null"}],` +
		`"primary_key":[{"column":"id","op":"=","value":{"kind":"number","value":"1"}}],"confirm":true}`
	updateFake := &fakeExecutor{}
	if _, perr := Call("db-mysql.updateRow", json.RawMessage(updateParams), tableOpsConfig(), updateFake); perr != nil {
		t.Fatalf("updateRow 带 NULL 应成功，实际: %s: %s", perr.Code, perr.Message)
	}
	if len(updateFake.lastRowValues) != 2 || updateFake.lastRowValues[1].Kind != "null" {
		t.Fatalf("updateRow NULL 未透传: %+v", updateFake.lastRowValues)
	}
}

// TestExplainStatementPrefixOnlyForSelect explain 只给 SELECT 加前缀；SHOW/EXPLAIN 原样透传。
//
// 回归 task-193 遗留实现缺陷：无条件拼 "EXPLAIN " 会把 SHOW TABLES 变成
// "EXPLAIN SHOW TABLES"、把 EXPLAIN SELECT 变成 "EXPLAIN EXPLAIN ..."，两条都是语法错。
func TestExplainStatementPrefixOnlyForSelect(t *testing.T) {
	cases := []struct{ in, want string }{
		{"SELECT 1", "EXPLAIN SELECT 1"},
		{"SELECT 1;", "EXPLAIN SELECT 1"},
		{"  select * from users  ", "EXPLAIN select * from users"},
		{"SHOW TABLES", "SHOW TABLES"},
		{"SHOW CREATE TABLE `app`.`demo`", "SHOW CREATE TABLE `app`.`demo`"},
		{"EXPLAIN SELECT 1", "EXPLAIN SELECT 1"},
		{"EXPLAIN ANALYZE SELECT 1", "EXPLAIN ANALYZE SELECT 1"},
	}
	for _, c := range cases {
		if got := explainStatement(c.in); got != c.want {
			t.Fatalf("explainStatement(%q)=%q，期望 %q", c.in, got, c.want)
		}
	}
}

// TestIndexDDLRequiresTwoLevelConfirm 索引 DDL 是结构级写：confirm_text 必须手打
// "CREATE INDEX" / "DROP INDEX"，与 db-mysql.exec 的 writeguard 两级确认对齐。
func TestIndexDDLRequiresTwoLevelConfirm(t *testing.T) {
	cfg := tableOpsConfig()
	create := `{"database":"app","table":"users","name":"idx_users_name","columns":[{"column":"name"}],"confirm":true%s}`
	drop := `{"database":"app","table":"users","name":"idx_users_name","confirm":true%s}`

	// 缺 confirm_text / 错的 confirm_text 都必须 E_INVALID，且不触达执行面。
	for _, bad := range []string{``, `,"confirm_text":"DROP TABLE"`, `,"confirm_text":"INDEX"`} {
		fake := &fakeExecutor{}
		if _, perr := Call("db-mysql.createIndex", json.RawMessage(fmt.Sprintf(create, bad)), cfg, fake); perr == nil || perr.Code != pluginapi.E_INVALID {
			t.Fatalf("createIndex confirm_text=%q 应被拒，实际: %v", bad, perr)
		}
		if fake.tableOpsCalls != 0 {
			t.Fatalf("createIndex confirm_text=%q 被拒后仍触达执行面", bad)
		}
		if _, perr := Call("db-mysql.dropIndex", json.RawMessage(fmt.Sprintf(drop, bad)), cfg, fake); perr == nil || perr.Code != pluginapi.E_INVALID {
			t.Fatalf("dropIndex confirm_text=%q 应被拒，实际: %v", bad, perr)
		}
		if fake.tableOpsCalls != 0 {
			t.Fatalf("dropIndex confirm_text=%q 被拒后仍触达执行面", bad)
		}
	}
	// 正确短语（大小写不敏感）通过。
	fake := &fakeExecutor{}
	if _, perr := Call("db-mysql.createIndex", json.RawMessage(fmt.Sprintf(create, `,"confirm_text":"create index"`)), cfg, fake); perr != nil {
		t.Fatalf("createIndex 正确 confirm_text 应通过，实际: %s: %s", perr.Code, perr.Message)
	}
	if _, perr := Call("db-mysql.dropIndex", json.RawMessage(fmt.Sprintf(drop, `,"confirm_text":"DROP INDEX"`)), cfg, fake); perr != nil {
		t.Fatalf("dropIndex 正确 confirm_text 应通过，实际: %s: %s", perr.Code, perr.Message)
	}
	// confirm=false 仍然优先报「需要显式确认」。
	if _, perr := Call("db-mysql.dropIndex", json.RawMessage(`{"database":"app","table":"users","name":"idx","confirm":false,"confirm_text":"DROP INDEX"}`), cfg, &fakeExecutor{}); perr == nil || perr.Code != pluginapi.E_INVALID {
		t.Fatalf("dropIndex confirm=false 应被拒: %v", perr)
	}
}

// TestTableRowsLimitOffsetAsIntegerLiteral LIMIT/OFFSET 必须是整数字面量，不能当字符串绑定。
//
// 回归真实 E2E 发现：tableRowsSQL 把 LIMIT/OFFSET 也写进 ? 占位符，renderBoundStatement
// 把它们绑成字符串字面量 → `LIMIT '1' OFFSET '0'` → MySQL ERROR 1064。这两个值来自
// 调用层已做范围的 int（page≥1、page_size∈[1,200]），不是用户字符串，直接写整数。
func TestTableRowsLimitOffsetAsIntegerLiteral(t *testing.T) {
	sql, values := tableRowsSQL("app", "users", []string{"id", "name"}, " WHERE `status` = ?", "", []string{"active"}, 10, 20)
	if strings.Contains(sql, "LIMIT '") || strings.Contains(sql, "OFFSET '") {
		t.Fatalf("LIMIT/OFFSET 不应被字符串绑定: %s", sql)
	}
	if !strings.HasSuffix(sql, " LIMIT 10 OFFSET 20") {
		t.Fatalf("LIMIT/OFFSET 应为整数字面量: %s", sql)
	}
	if len(values) != 1 || values[0] != "active" {
		t.Fatalf("WHERE 绑定值应只有 active，实际 %v", values)
	}
}

// TestColumnDefaultAcceptsNumericLiteral 列默认值必须同时接受数字字面量与字符串。
//
// 回归真机缺陷（2026-12-01）：information_schema.COLUMN_DEFAULT 回的是**表达式原文**
// 而不是带引号的字符串——`INT DEFAULT 0` → `0`、`DECIMAL DEFAULT 1.50` → `1.50`，
// 甚至 `VARCHAR DEFAULT '1234'` 也是 `1234`。这些经 buildRow 编码成 JSON number，
// 直接解到 string 会报 `cannot unmarshal number into ... of type string`，
// 让 describeTable 对任何带数字默认值的表整体失败。
func TestColumnDefaultAcceptsNumericLiteral(t *testing.T) {
	cases := []struct {
		name     string
		payload  string
		wantText string
		wantNull bool
	}{
		{"sql null", `{"COLUMN_NAME":"id","COLUMN_DEFAULT":null}`, "", true},
		{"integer literal", `{"COLUMN_NAME":"n","COLUMN_DEFAULT":0}`, "0", false},
		{"decimal keeps scale", `{"COLUMN_NAME":"f","COLUMN_DEFAULT":1.50}`, "1.50", false},
		{"numeric looking string", `{"COLUMN_NAME":"code","COLUMN_DEFAULT":1234}`, "1234", false},
		{"plain string", `{"COLUMN_NAME":"txt","COLUMN_DEFAULT":"x"}`, "x", false},
		{"empty string is not null", `{"COLUMN_NAME":"e","COLUMN_DEFAULT":""}`, "", false},
		{"expression text", `{"COLUMN_NAME":"ts","COLUMN_DEFAULT":"CURRENT_TIMESTAMP"}`, "CURRENT_TIMESTAMP", false},
	}
	for _, c := range cases {
		var item struct {
			Default nullableText `json:"COLUMN_DEFAULT"`
		}
		if err := json.Unmarshal([]byte(c.payload), &item); err != nil {
			t.Fatalf("%s: 解析失败: %v", c.name, err)
		}
		if item.Default.IsNull != c.wantNull || item.Default.Text != c.wantText {
			t.Fatalf("%s: got text=%q isNull=%v，期望 text=%q isNull=%v",
				c.name, item.Default.Text, item.Default.IsNull, c.wantText, c.wantNull)
		}
	}
}

// TestWhereNullUsesIsNullPredicate NULL 判等必须翻译成 IS NULL / IS NOT NULL。
//
// 回归真机缺陷（2026-12-01）：where 里 kind=null 被拼成 `col = NULL`，而 SQL 三值逻辑下
// 该表达式恒不成立（COUNT(*)=0）——「查所有 note 为空的记录」静默返回 0 行。
func TestWhereNullUsesIsNullPredicate(t *testing.T) {
	equal, values, perr := whereSQL([]TableWhereCondition{{Column: "note", Op: "=", Value: TableRowValue{Kind: "null"}}})
	if perr != nil {
		t.Fatalf("= null 应被接受，实际: %s", perr.Message)
	}
	if !strings.Contains(equal, "`note` IS NULL") {
		t.Fatalf("= null 应翻译成 IS NULL，实际: %s", equal)
	}
	if len(values) != 0 {
		t.Fatalf("IS NULL 不应产生绑定值，实际: %v", values)
	}

	notEqual, values, perr := whereSQL([]TableWhereCondition{{Column: "note", Op: "!=", Value: TableRowValue{Kind: "null"}}})
	if perr != nil {
		t.Fatalf("!= null 应被接受，实际: %s", perr.Message)
	}
	if !strings.Contains(notEqual, "`note` IS NOT NULL") {
		t.Fatalf("!= null 应翻译成 IS NOT NULL，实际: %s", notEqual)
	}
	if len(values) != 0 {
		t.Fatalf("IS NOT NULL 不应产生绑定值，实际: %v", values)
	}

	// 其它比较操作符对 NULL 无意义：必须显式拒绝，不能拼出恒假的 SQL。
	for _, op := range []string{">", ">=", "<", "<=", "LIKE"} {
		if _, _, perr := whereSQL([]TableWhereCondition{{Column: "note", Op: op, Value: TableRowValue{Kind: "null"}}}); perr == nil || perr.Code != pluginapi.E_INVALID {
			t.Fatalf("op=%q 配 null 应被 E_INVALID 拒绝，实际: %v", op, perr)
		}
	}
	// 非 null 值仍走占位符绑定，语义不变。
	plain, plainValues, perr := whereSQL([]TableWhereCondition{{Column: "status", Op: "=", Value: TableRowValue{Kind: "string", Value: "active"}}})
	if perr != nil || !strings.Contains(plain, "`status` = ?") || len(plainValues) != 1 {
		t.Fatalf("非 null 值绑定被破坏: %s %v %v", plain, plainValues, perr)
	}
}

// TestCompositeForeignKeyColumnsHaveNoBackticks 复合外键的列清单不得残留反引号。
//
// 回归真机缺陷（2026-12-01）：`FOREIGN KEY (\`a\`, \`b\`)` 只 Trim 首尾反引号，
// 输出成 "a`, `b"；按逗号切分后逐列剥离才正确。
func TestCompositeForeignKeyColumnsHaveNoBackticks(t *testing.T) {
	createSQL := "CREATE TABLE `cchild` (\n" +
		"  `id` bigint NOT NULL,\n" +
		"  `a` bigint DEFAULT NULL,\n" +
		"  `b` bigint DEFAULT NULL,\n" +
		"  PRIMARY KEY (`id`),\n" +
		"  CONSTRAINT `fk_multi` FOREIGN KEY (`a`, `b`) REFERENCES `cparent` (`a`, `b`)\n" +
		") ENGINE=InnoDB DEFAULT CHARSET=utf8mb4"
	keys := parseForeignKeys(createSQL)
	if len(keys) != 1 {
		t.Fatalf("应解析出 1 个外键，实际 %d: %+v", len(keys), keys)
	}
	got := keys[0]
	if got.Name != "fk_multi" || got.ReferencedTable != "cparent" {
		t.Fatalf("外键名/引用表解析错误: %+v", got)
	}
	if strings.Contains(got.Columns, "`") || strings.Contains(got.ReferencedCols, "`") {
		t.Fatalf("列清单残留反引号: columns=%q ref=%q", got.Columns, got.ReferencedCols)
	}
	if got.Columns != "a,b" || got.ReferencedCols != "a,b" {
		t.Fatalf("复合列清单应为 a,b，实际 columns=%q ref=%q", got.Columns, got.ReferencedCols)
	}
	// 单列外键输出与旧契约一致（"pid" 而不是 "`pid`"）。
	single := parseForeignKeys("CREATE TABLE `c` (\n  CONSTRAINT `fk_one` FOREIGN KEY (`pid`) REFERENCES `p` (`id`)\n)")
	if len(single) != 1 || single[0].Columns != "pid" || single[0].ReferencedCols != "id" {
		t.Fatalf("单列外键解析错误: %+v", single)
	}
}
