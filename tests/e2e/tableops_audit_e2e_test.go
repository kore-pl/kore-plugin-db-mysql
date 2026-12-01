package e2e_test

import (
	"os"
	"strings"
	"testing"

	"github.com/pengtang1024/kore-plugin-db-mysql/internal/mysqlop"
)

// TestTableOpsRealAuditE2E 是 0.7.0 收口的**真机执行面审计**用例：专打
// TestTableOpsE2E 正常路径覆盖不到、但真机上确实会错的地方。
//
// 为什么单开一个文件而不是加进 TestTableOpsE2E：后者是「12 步正常闭环」的验收基线，
// 断言一条都不放宽；本文件是审计取证，每条用例对应一个真机复现过的缺陷，失败信息里
// 直接写清「旧实现会怎样错」，便于下次回归一眼定位。
//
// 默认跳过；真跑口径同 TestTableOpsE2E：
//
//	KORE_DBM_E2E=1 \
//	KORE_MYSQL_INSTANCES='[{"name":"primary","host":"127.0.0.1","port":13307,"user":"root","password_env":"KORE_MYSQL_PASSWORD"}]' \
//	KORE_MYSQL_PASSWORD='***' \
//	go test -count=1 -run TestTableOpsRealAuditE2E -v ./tests/e2e
func TestTableOpsRealAuditE2E(t *testing.T) {
	if os.Getenv("KORE_DBM_E2E") != "1" {
		t.Skip("设置 KORE_DBM_E2E=1 并指向隔离 mysql:8 实例后运行")
	}
	cfg, err := mysqlop.LoadConfig()
	if err != nil {
		t.Fatalf("加载实例配置失败: %v", err)
	}
	cfg.Admin = true
	const database = "kore_dbm_audit"
	t.Cleanup(func() {
		if _, perr := mysqlop.Call("db-mysql.dropDatabase",
			mustJSON(t, map[string]any{"instance": "primary", "name": database, "confirm": true}), cfg, nil); perr != nil {
			t.Logf("清理测试库失败（可手工删除 %s）: %s %s", database, perr.Code, perr.Message)
		}
	})

	call(t, cfg, "db-mysql.createDatabase", map[string]any{"instance": "primary", "name": database})
	// 一张表里同时覆盖：数字默认值、字符串形式的数字默认值、空串默认值、NULL 默认值、
	// 可空列、复合主键、单列外键与复合外键。
	call(t, cfg, "db-mysql.exec", map[string]any{
		"instance": "primary",
		"sql":      "CREATE TABLE " + database + ".parent (a BIGINT NOT NULL, b BIGINT NOT NULL, PRIMARY KEY (a, b))",
		"confirm":  true, "confirm_text": "CREATE TABLE",
	})
	call(t, cfg, "db-mysql.exec", map[string]any{
		"instance": "primary",
		"sql": "CREATE TABLE " + database + ".audit (" +
			"id BIGINT PRIMARY KEY AUTO_INCREMENT, " +
			"score INT NOT NULL DEFAULT 0, " +
			"ratio DECIMAL(10,2) NOT NULL DEFAULT 1.50, " +
			"code VARCHAR(20) NOT NULL DEFAULT '1234', " +
			"blank VARCHAR(8) NOT NULL DEFAULT '', " +
			"note VARCHAR(64) NULL, " +
			"pa BIGINT NULL, pb BIGINT NULL, " +
			"CONSTRAINT fk_audit_parent FOREIGN KEY (pa, pb) REFERENCES " + database + ".parent (a, b))",
		"confirm": true, "confirm_text": "CREATE TABLE",
	})

	// ---- 审计点 1：数字/表达式默认值不得让 describeTable 整体失败 ----
	// 旧实现把 COLUMN_DEFAULT 解到 string，而 mysql --batch 对 `DEFAULT 0` 输出裸 `0`
	// → JSON number → `cannot unmarshal number into ... COLUMN_DEFAULT of type string`
	// → describeTable 对任何带数字默认值的表返回 E_INTERNAL。
	raw := call(t, cfg, "db-mysql.describeTable", map[string]any{
		"instance": "primary", "database": database, "table": "audit",
	})
	logJSON(t, "AUDIT1 describeTable 数字默认值", raw)
	var schema mysqlop.TableSchema
	mustUnmarshal(t, raw, &schema)
	if len(schema.Columns) != 8 {
		t.Fatalf("describeTable 应返回 8 列，实际 %d（旧实现遇数字默认值直接 E_INTERNAL）", len(schema.Columns))
	}
	defaults := map[string]mysqlop.TableColumnSchema{}
	for _, column := range schema.Columns {
		defaults[column.Name] = column
	}
	if got := defaults["score"]; got.DefaultValue != "0" || got.DefaultIsNull {
		t.Fatalf("score 默认值应为 \"0\" 且非 NULL，实际 %q isNull=%v", got.DefaultValue, got.DefaultIsNull)
	}
	// DECIMAL 的标度必须保真：1.50 不能退化成 1.5。
	if got := defaults["ratio"]; got.DefaultValue != "1.50" {
		t.Fatalf("ratio 默认值应为 \"1.50\"（保留标度），实际 %q", got.DefaultValue)
	}
	if got := defaults["code"]; got.DefaultValue != "1234" {
		t.Fatalf("code 默认值应为 \"1234\"，实际 %q", got.DefaultValue)
	}
	// ---- 审计点 2：DEFAULT '' 与 DEFAULT NULL 必须可区分 ----
	if got := defaults["blank"]; got.DefaultValue != "" || got.DefaultIsNull {
		t.Fatalf("blank 应是「空串默认值」而不是 NULL：default=%q isNull=%v", got.DefaultValue, got.DefaultIsNull)
	}
	if got := defaults["note"]; !got.DefaultIsNull {
		t.Fatalf("note 没有默认值，default_is_null 应为 true：default=%q", got.DefaultValue)
	}
	if got := defaults["id"]; !got.DefaultIsNull || !strings.Contains(got.Extra, "auto_increment") {
		t.Fatalf("id 默认值应为 NULL 且 extra 含 auto_increment：%+v", got)
	}
	// ---- 审计点 3：复合外键列清单不得残留反引号 ----
	if len(schema.ForeignKeys) != 1 {
		t.Fatalf("应解析出 1 个外键，实际 %d: %+v", len(schema.ForeignKeys), schema.ForeignKeys)
	}
	key := schema.ForeignKeys[0]
	if strings.Contains(key.Columns, "`") || strings.Contains(key.ReferencedCols, "`") {
		t.Fatalf("外键列清单残留反引号（旧实现输出 a`, `b）: columns=%q ref=%q", key.Columns, key.ReferencedCols)
	}
	if key.Columns != "pa,pb" || key.ReferencedCols != "a,b" {
		t.Fatalf("复合外键列清单应为 pa,pb → a,b，实际 %q → %q", key.Columns, key.ReferencedCols)
	}

	// 准备两行数据：一行 note 为 NULL，一行 note 非 NULL。
	call(t, cfg, "db-mysql.insertRow", map[string]any{
		"instance": "primary", "database": database, "table": "audit",
		"columns": []string{"id", "note"},
		"values": []mysqlop.TableRowValue{
			{Kind: "number", Value: "1"}, {Kind: "null"},
		},
		"confirm": true,
	})
	call(t, cfg, "db-mysql.insertRow", map[string]any{
		"instance": "primary", "database": database, "table": "audit",
		"columns": []string{"id", "note"},
		"values": []mysqlop.TableRowValue{
			{Kind: "number", Value: "2"}, {Kind: "string", Value: "hello"},
		},
		"confirm": true,
	})

	// ---- 审计点 4：where kind=null 必须走 IS NULL，不能被拼成恒假的 col = NULL ----
	// 旧实现拼出 `note = NULL`，SQL 三值逻辑下恒不成立 → COUNT(*)=0，静默返回空集。
	raw = call(t, cfg, "db-mysql.tableRows", map[string]any{
		"instance": "primary", "database": database, "table": "audit",
		"where": []mysqlop.TableWhereCondition{
			{Column: "note", Op: "=", Value: mysqlop.TableRowValue{Kind: "null"}},
		},
	})
	logJSON(t, "AUDIT4 tableRows WHERE note IS NULL", raw)
	var nullRows mysqlop.TableRowsResult
	mustUnmarshal(t, raw, &nullRows)
	if nullRows.Count != 1 || nullRows.RowCount != 1 {
		t.Fatalf("IS NULL 应命中 1 行，实际 count=%d rows=%d（旧实现拼 `note = NULL` 恒为 0 行）",
			nullRows.Count, nullRows.RowCount)
	}
	if len(nullRows.Columns) != 8 {
		t.Fatalf("命中的行应返回 8 列，实际 %d: %v", len(nullRows.Columns), nullRows.Columns)
	}

	raw = call(t, cfg, "db-mysql.tableRows", map[string]any{
		"instance": "primary", "database": database, "table": "audit",
		"where": []mysqlop.TableWhereCondition{
			{Column: "note", Op: "!=", Value: mysqlop.TableRowValue{Kind: "null"}},
		},
	})
	var notNullRows mysqlop.TableRowsResult
	mustUnmarshal(t, raw, &notNullRows)
	if notNullRows.Count != 1 || notNullRows.RowCount != 1 {
		t.Fatalf("IS NOT NULL 应命中 1 行，实际 count=%d rows=%d", notNullRows.Count, notNullRows.RowCount)
	}

	// ---- 审计点 5：零行结果仍必须返回列清单 ----
	// mysql --batch 对零行结果完全不输出表头，旧实现于是把 columns 交成空数组，
	// 调用方看不出这张表有哪些列。
	raw = call(t, cfg, "db-mysql.tableRows", map[string]any{
		"instance": "primary", "database": database, "table": "audit",
		"where": []mysqlop.TableWhereCondition{
			{Column: "id", Op: "=", Value: mysqlop.TableRowValue{Kind: "number", Value: "999999"}},
		},
	})
	logJSON(t, "AUDIT5 tableRows 零行", raw)
	var emptyPage mysqlop.TableRowsResult
	mustUnmarshal(t, raw, &emptyPage)
	if emptyPage.Count != 0 || emptyPage.RowCount != 0 {
		t.Fatalf("该条件应命中 0 行，实际 count=%d rows=%d", emptyPage.Count, emptyPage.RowCount)
	}
	if len(emptyPage.Columns) != 8 {
		t.Fatalf("零行结果仍应返回 8 列（旧实现返回空列清单），实际 %d: %v",
			len(emptyPage.Columns), emptyPage.Columns)
	}
	if !contains(emptyPage.Columns, "note") || !contains(emptyPage.Columns, "ratio") {
		t.Fatalf("零行列清单内容异常: %v", emptyPage.Columns)
	}

	// ---- 审计点 6：索引必须真的建在目标库的目标表上 ----
	call(t, cfg, "db-mysql.createIndex", map[string]any{
		"instance": "primary", "database": database, "table": "audit",
		"name": "idx_audit_code", "columns": []mysqlop.TableIndexColumn{{Column: "code"}},
		"confirm": true, "confirm_text": "CREATE INDEX",
	})
	raw = call(t, cfg, "db-mysql.indexes", map[string]any{
		"instance": "primary", "database": database, "table": "audit",
	})
	var indexes mysqlop.TableIndexesResult
	mustUnmarshal(t, raw, &indexes)
	found := false
	for _, index := range indexes.Indexes {
		if index.Name == "idx_audit_code" && len(index.Columns) == 1 && index.Columns[0].Column == "code" {
			found = true
		}
	}
	if !found {
		t.Fatalf("createIndex 后目标表上看不到 idx_audit_code: %+v", indexes.Indexes)
	}
	// 同一实例的**另一个库**里不得出现同名索引（防「连错库」）。
	call(t, cfg, "db-mysql.createDatabase", map[string]any{"instance": "primary", "name": database + "_other"})
	t.Cleanup(func() {
		if _, perr := mysqlop.Call("db-mysql.dropDatabase",
			mustJSON(t, map[string]any{"instance": "primary", "name": database + "_other", "confirm": true}), cfg, nil); perr != nil {
			t.Logf("清理 %s_other 失败: %s", database, perr.Code)
		}
	})
	call(t, cfg, "db-mysql.exec", map[string]any{
		"instance": "primary",
		"sql":      "CREATE TABLE " + database + "_other.audit (id BIGINT PRIMARY KEY, code VARCHAR(20))",
		"confirm":  true, "confirm_text": "CREATE TABLE",
	})
	raw = call(t, cfg, "db-mysql.indexes", map[string]any{
		"instance": "primary", "database": database + "_other", "table": "audit",
	})
	var otherIndexes mysqlop.TableIndexesResult
	mustUnmarshal(t, raw, &otherIndexes)
	for _, index := range otherIndexes.Indexes {
		if index.Name == "idx_audit_code" {
			t.Fatalf("索引被建到了错误的库 %s_other 上（跨库建索引）", database)
		}
	}

	// ---- 审计点 7：affected 数必须是真实行数，不能恒 0 ----
	raw = call(t, cfg, "db-mysql.updateRow", map[string]any{
		"instance": "primary", "database": database, "table": "audit",
		"columns": []string{"note"},
		"values":  []mysqlop.TableRowValue{{Kind: "string", Value: "updated"}},
		"primary_key": []mysqlop.TableWhereCondition{
			{Column: "id", Op: "=", Value: mysqlop.TableRowValue{Kind: "number", Value: "2"}},
		},
		"confirm": true,
	})
	var updated mysqlop.TableMutationResult
	mustUnmarshal(t, raw, &updated)
	if !updated.Changed || updated.Rows != 1 {
		t.Fatalf("updateRow 应报告 affected=1，实际 %+v（affected 恒 0 是已知真机缺陷模式）", updated)
	}
	// 主键不存在时必须如实报 0 行，不能假装成功。
	raw = call(t, cfg, "db-mysql.updateRow", map[string]any{
		"instance": "primary", "database": database, "table": "audit",
		"columns": []string{"note"},
		"values":  []mysqlop.TableRowValue{{Kind: "string", Value: "ghost"}},
		"primary_key": []mysqlop.TableWhereCondition{
			{Column: "id", Op: "=", Value: mysqlop.TableRowValue{Kind: "number", Value: "987654"}},
		},
		"confirm": true,
	})
	var noMatch mysqlop.TableMutationResult
	mustUnmarshal(t, raw, &noMatch)
	if noMatch.Changed || noMatch.Rows != 0 {
		t.Fatalf("主键不存在时应报告 0 行，实际 %+v", noMatch)
	}

	// ---- 审计点 8：explain 必须返回真实计划，且能命中刚建的索引 ----
	raw = call(t, cfg, "db-mysql.explain", map[string]any{
		"instance": "primary", "database": database,
		"sql": "SELECT id, code FROM audit WHERE code = '1234'",
	})
	logJSON(t, "AUDIT8 explain", raw)
	var plan mysqlop.ExplainResult
	mustUnmarshal(t, raw, &plan)
	if plan.RowCount == 0 {
		t.Fatalf("explain 未返回任何计划行: %+v", plan)
	}
	planText := string(plan.Rows[0])
	if !strings.Contains(planText, "idx_audit_code") {
		t.Fatalf("explain 计划未命中刚创建的 idx_audit_code（计划可能来自别的库/表）: %s", planText)
	}

	// ---- 审计点 9：时间精度不得丢失（DATETIME(6) 的微秒必须保真） ----
	call(t, cfg, "db-mysql.exec", map[string]any{
		"instance": "primary",
		"sql":      "ALTER TABLE " + database + ".audit ADD COLUMN ts DATETIME(6) NULL",
		"confirm":  true, "confirm_text": "ALTER TABLE",
	})
	call(t, cfg, "db-mysql.updateRow", map[string]any{
		"instance": "primary", "database": database, "table": "audit",
		"columns": []string{"ts"},
		"values":  []mysqlop.TableRowValue{{Kind: "string", Value: "2026-12-01 21:16:31.123456"}},
		"primary_key": []mysqlop.TableWhereCondition{
			{Column: "id", Op: "=", Value: mysqlop.TableRowValue{Kind: "number", Value: "2"}},
		},
		"confirm": true,
	})
	raw = call(t, cfg, "db-mysql.tableRows", map[string]any{
		"instance": "primary", "database": database, "table": "audit",
		"where": []mysqlop.TableWhereCondition{
			{Column: "id", Op: "=", Value: mysqlop.TableRowValue{Kind: "number", Value: "2"}},
		},
	})
	var tsRows mysqlop.TableRowsResult
	mustUnmarshal(t, raw, &tsRows)
	if tsRows.RowCount != 1 {
		t.Fatalf("应命中 1 行，实际 %d", tsRows.RowCount)
	}
	if got := string(tsRows.Rows[0]); !strings.Contains(got, "2026-12-01 21:16:31.123456") {
		t.Fatalf("DATETIME(6) 微秒被丢弃: %s", got)
	}

	// ---- 审计点 10：导出链路仍可用（收口不破坏既有能力） ----
	// 导出根来自 Config.ExportDir（由宿主从 KORE_DB_EXPORT_DIR / KORE_STATE_DIR 解析后注入），
	// 不是运行期现读环境变量，所以这里必须改 cfg 而不是 t.Setenv。
	cfg.ExportDir = t.TempDir()
	raw = call(t, cfg, "db-mysql.export", map[string]any{
		"instance": "primary", "database": database, "file_path": "audit.sql",
	})
	var exported struct {
		FilePath  string `json:"file_path"`
		SizeBytes int64  `json:"size_bytes"`
	}
	mustUnmarshal(t, raw, &exported)
	if exported.SizeBytes <= 0 {
		t.Fatalf("导出文件字节数应为正，实际 %d", exported.SizeBytes)
	}
	// 导出内容必须真的包含这张表（而不是空文件冒充成功）。
	content, err := os.ReadFile(exported.FilePath)
	if err != nil {
		t.Fatalf("读取导出文件失败: %v", err)
	}
	if !strings.Contains(string(content), "audit") {
		t.Fatalf("导出内容不含目标表 audit: %d 字节", len(content))
	}
}
