package e2e_test

import (
	"os"
	"testing"

	"github.com/pengtang1024/kore-plugin-db-mysql/internal/mysqlop"
)

// TestTableOpsE2E 在隔离的 docker mysql:8 实例上验证本卡新增的表/行/索引/EXPLAIN 方法闭环。
//
// 默认跳过；真跑口径（隔离实例，不碰任何宿主生产库）：
//
//	KORE_DBM_E2E=1 \
//	KORE_MYSQL_INSTANCES='[{"name":"primary","host":"127.0.0.1","port":13307,"user":"root","password_env":"KORE_MYSQL_PASSWORD"}]' \
//	KORE_MYSQL_PASSWORD='***' \
//	go test -count=1 -run TestTableOpsE2E -v ./tests/e2e
//
// 步骤：createDatabase → exec(CREATE TABLE) → tables → insertRow → tableRows(含 count) →
// updateRow → createIndex → indexes → dropIndex → describeTable → explain → deleteRow。
// 断言全部落在「结果结构 + 真实库状态」上，不靠接口 200 冒充通过。
func TestTableOpsE2E(t *testing.T) {
	if os.Getenv("KORE_DBM_E2E") != "1" {
		t.Skip("设置 KORE_DBM_E2E=1 并指向隔离 mysql:8 实例后运行")
	}
	cfg, err := mysqlop.LoadConfig()
	if err != nil {
		t.Fatalf("加载实例配置失败: %v", err)
	}
	cfg.Admin = true
	t.Cleanup(func() {
		if _, perr := mysqlop.Call("db-mysql.dropDatabase",
			mustJSON(t, map[string]any{"instance": "primary", "name": "kore_dbm_e2e", "confirm": true}), cfg, nil); perr != nil {
			t.Logf("清理测试库失败（可手工删除 kore_dbm_e2e）: %s %s", perr.Code, perr.Message)
		}
	})

	// 库名参数在既有契约里是 name（建库/删库），表操作里是 database。
	raw := call(t, cfg, "db-mysql.createDatabase", map[string]any{"instance": "primary", "name": "kore_dbm_e2e"})
	logJSON(t, "STEP1 createDatabase", raw)

	raw = call(t, cfg, "db-mysql.exec", map[string]any{
		"instance": "primary",
		"sql":      "CREATE TABLE kore_dbm_e2e.demo (id BIGINT PRIMARY KEY, name VARCHAR(64) NOT NULL, note VARCHAR(64) NULL)",
		"confirm":  true, "confirm_text": "CREATE TABLE",
	})
	logJSON(t, "STEP2 exec CREATE TABLE", raw)

	raw = call(t, cfg, "db-mysql.tables", map[string]any{"instance": "primary", "database": "kore_dbm_e2e"})
	logJSON(t, "STEP3 tables", raw)
	var tables mysqlop.TableListResult
	mustUnmarshal(t, raw, &tables)
	if !contains(tables.Tables, "demo") || tables.Count != 1 {
		t.Fatalf("tables 未包含 demo: %+v", tables)
	}

	// 两条数据：一条用于更新/删除，一条用于验证分页 count 与排序。
	raw = call(t, cfg, "db-mysql.insertRow", map[string]any{
		"instance": "primary",
		"database": "kore_dbm_e2e", "table": "demo",
		"columns": []string{"id", "name", "note"},
		"values": []mysqlop.TableRowValue{
			{Kind: "number", Value: "1"}, {Kind: "string", Value: "alice"}, {Kind: "null"},
		},
		"confirm": true,
	})
	logJSON(t, "STEP4 insertRow #1", raw)
	var inserted mysqlop.TableMutationResult
	mustUnmarshal(t, raw, &inserted)
	if !inserted.Changed || inserted.Rows != 1 {
		t.Fatalf("insertRow 结果异常: %+v", inserted)
	}
	call(t, cfg, "db-mysql.insertRow", map[string]any{
		"instance": "primary",
		"database": "kore_dbm_e2e", "table": "demo",
		"columns": []string{"id", "name"},
		"values":  []mysqlop.TableRowValue{{Kind: "number", Value: "2"}, {Kind: "string", Value: "carol"}},
		"confirm": true,
	})

	raw = call(t, cfg, "db-mysql.tableRows", map[string]any{
		"instance": "primary",
		"database": "kore_dbm_e2e", "table": "demo",
		"order":     []mysqlop.TableOrderColumn{{Column: "id", Direction: "desc"}},
		"page":      1,
		"page_size": 1,
	})
	logJSON(t, "STEP5 tableRows page=1 size=1", raw)
	var page mysqlop.TableRowsResult
	mustUnmarshal(t, raw, &page)
	if page.Count != 2 {
		t.Fatalf("tableRows count=%d，期望 2（全表总数，不受分页影响）", page.Count)
	}
	if page.RowCount != 1 || !page.Truncated {
		t.Fatalf("tableRows 分页结果异常: rows=%d truncated=%v", page.RowCount, page.Truncated)
	}
	if first := string(page.Rows[0]); first != `{"id":2,"name":"carol","note":null}` {
		t.Fatalf("tableRows 排序/列值异常: %s", first)
	}

	raw = call(t, cfg, "db-mysql.updateRow", map[string]any{
		"instance": "primary",
		"database": "kore_dbm_e2e", "table": "demo",
		"columns": []string{"name"},
		"values":  []mysqlop.TableRowValue{{Kind: "string", Value: "bob"}},
		"primary_key": []mysqlop.TableWhereCondition{
			{Column: "id", Op: "=", Value: mysqlop.TableRowValue{Kind: "number", Value: "1"}},
		},
		"confirm": true,
	})
	logJSON(t, "STEP6 updateRow", raw)
	var updated mysqlop.TableMutationResult
	mustUnmarshal(t, raw, &updated)
	if !updated.Changed || updated.Rows != 1 {
		t.Fatalf("updateRow 结果异常: %+v", updated)
	}

	raw = call(t, cfg, "db-mysql.createIndex", map[string]any{
		"instance": "primary",
		"database": "kore_dbm_e2e", "table": "demo", "name": "idx_demo_name",
		"columns": []mysqlop.TableIndexColumn{{Column: "name"}}, "unique": false,
		"confirm": true, "confirm_text": "CREATE INDEX",
	})
	logJSON(t, "STEP7 createIndex", raw)

	raw = call(t, cfg, "db-mysql.indexes", map[string]any{"instance": "primary", "database": "kore_dbm_e2e", "table": "demo"})
	logJSON(t, "STEP8 indexes", raw)
	var indexes mysqlop.TableIndexesResult
	mustUnmarshal(t, raw, &indexes)
	found := false
	for _, index := range indexes.Indexes {
		if index.Name == "idx_demo_name" && len(index.Columns) == 1 && index.Columns[0].Column == "name" {
			found = true
		}
	}
	if !found {
		t.Fatalf("indexes 未返回 idx_demo_name: %+v", indexes.Indexes)
	}

	raw = call(t, cfg, "db-mysql.describeTable", map[string]any{"instance": "primary", "database": "kore_dbm_e2e", "table": "demo"})
	logJSON(t, "STEP9 describeTable", raw)
	var schema mysqlop.TableSchema
	mustUnmarshal(t, raw, &schema)
	if schema.Engine == "" || len(schema.Columns) != 3 || len(schema.PrimaryKey) != 1 || schema.PrimaryKey[0] != "id" {
		t.Fatalf("describeTable 结构异常: engine=%q cols=%d pk=%v", schema.Engine, len(schema.Columns), schema.PrimaryKey)
	}
	if schema.Columns[1].Nullable || !schema.Columns[2].Nullable {
		t.Fatalf("describeTable 可空性解析错误: %+v", schema.Columns)
	}
	if schema.CreateSQL == "" {
		t.Fatal("describeTable 未返回 SHOW CREATE TABLE 原文")
	}

	raw = call(t, cfg, "db-mysql.explain", map[string]any{"instance": "primary", "database": "kore_dbm_e2e", "sql": "SELECT * FROM demo WHERE id = 1"})
	logJSON(t, "STEP10 explain", raw)
	var explain mysqlop.ExplainResult
	mustUnmarshal(t, raw, &explain)
	if explain.RowCount == 0 || len(explain.Columns) == 0 {
		t.Fatalf("explain 未返回执行计划: %+v", explain)
	}

	raw = call(t, cfg, "db-mysql.dropIndex", map[string]any{
		"instance": "primary",
		"database": "kore_dbm_e2e", "table": "demo", "name": "idx_demo_name",
		"confirm": true, "confirm_text": "DROP INDEX",
	})
	logJSON(t, "STEP11 dropIndex", raw)

	raw = call(t, cfg, "db-mysql.deleteRow", map[string]any{
		"instance": "primary",
		"database": "kore_dbm_e2e", "table": "demo",
		"primary_key": []mysqlop.TableWhereCondition{
			{Column: "id", Op: "=", Value: mysqlop.TableRowValue{Kind: "number", Value: "1"}},
		},
		"confirm": true,
	})
	logJSON(t, "STEP12 deleteRow", raw)
	var deleted mysqlop.TableMutationResult
	mustUnmarshal(t, raw, &deleted)
	if !deleted.Changed || deleted.Rows != 1 {
		t.Fatalf("deleteRow 结果异常: %+v", deleted)
	}
}
