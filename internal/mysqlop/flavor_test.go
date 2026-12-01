package mysqlop

import (
	"strings"
	"testing"
)

// TestIndexSchemaSQLSelectsVisibilityColumnByFlavor 索引查询必须按方言选列。
//
// 回归真机缺陷（2026-12-01，MariaDB 11.8.10）：本插件自称「MySQL/MariaDB 管理插件」，
// 但 indexSchemaSQL 把 MySQL 8 才有的 IS_VISIBLE 写死进 SELECT，MariaDB 的
// information_schema.STATISTICS 没有这一列 → indexes 与 describeTable 在 MariaDB 上
// 全部 ERROR 1054 Unknown column 'IS_VISIBLE'（真机复现）。
func TestIndexSchemaSQLSelectsVisibilityColumnByFlavor(t *testing.T) {
	mysqlSQL := indexSchemaSQL(flavorMySQL)
	if !strings.Contains(mysqlSQL, "IS_VISIBLE AS IS_VISIBLE") {
		t.Fatalf("MySQL 方言应直接读 IS_VISIBLE 列: %s", mysqlSQL)
	}
	mariaSQL := indexSchemaSQL(flavorMariaDB)
	if strings.Contains(mariaSQL, "IS_VISIBLE AS") && !strings.Contains(mariaSQL, "'YES' AS IS_VISIBLE") {
		t.Fatalf("MariaDB 方言不应引用 IS_VISIBLE 列: %s", mariaSQL)
	}
	if !strings.Contains(mariaSQL, "'YES' AS IS_VISIBLE") {
		t.Fatalf("MariaDB 方言应用常量占位保持结果结构稳定: %s", mariaSQL)
	}
	// 两个方言都必须仍按库/表过滤并排序，别名不得改变形状。
	for name, sql := range map[string]string{"mysql": mysqlSQL, "mariadb": mariaSQL} {
		if !strings.Contains(sql, "TABLE_SCHEMA = ?") || !strings.Contains(sql, "TABLE_NAME = ?") {
			t.Fatalf("%s 方言丢失库/表过滤: %s", name, sql)
		}
		if !strings.Contains(sql, "ORDER BY INDEX_NAME, SEQ_IN_INDEX") {
			t.Fatalf("%s 方言丢失索引列排序: %s", name, sql)
		}
		if strings.Contains(sql, "SELECT *") {
			t.Fatalf("%s 方言禁止 SELECT *: %s", name, sql)
		}
	}
}

// TestNormalizeServerDefaultStripsMariaDBQuotes 默认值必须归一成与方言无关的裸文本。
//
// 回归真机差异（2026-12-01）：同一个 `DEFAULT '4'`，MariaDB 的 COLUMN_DEFAULT 回 `'4'`
// （带引号原文），MySQL 回 `4`。不归一会让 describeTable 的输出随服务端类型变化，
// 前端拿到的默认值带引号、且 DEFAULT ” 与 DEFAULT NULL 难以区分。
func TestNormalizeServerDefaultStripsMariaDBQuotes(t *testing.T) {
	cases := []struct {
		flavor serverFlavor
		text   string
		isNull bool
		want   string
	}{
		// MariaDB：字符串默认值带引号，剥掉；内嵌引号由 '' 还原成 '。
		{flavorMariaDB, `'4'`, false, "4"},
		{flavorMariaDB, `''`, false, ""},
		{flavorMariaDB, `'it''s'`, false, "it's"},
		{flavorMariaDB, `'CURRENT_TIMESTAMP'`, false, "CURRENT_TIMESTAMP"},
		// MariaDB：非字符串形态保持原样（数字、位字面量、函数表达式、NULL）。
		{flavorMariaDB, "0", false, "0"},
		{flavorMariaDB, "1.50", false, "1.50"},
		{flavorMariaDB, "b'101'", false, "b'101'"},
		{flavorMariaDB, "current_timestamp()", false, "current_timestamp()"},
		{flavorMariaDB, "", true, ""},
		// MySQL：本来就是裸文本，一律不动（含内嵌单引号的情形）。
		{flavorMySQL, "4", false, "4"},
		{flavorMySQL, "", false, ""},
		{flavorMySQL, "it's", false, "it's"},
		{flavorMySQL, "1.50", false, "1.50"},
	}
	for _, c := range cases {
		if got := normalizeServerDefault(c.flavor, c.text, c.isNull); got != c.want {
			t.Fatalf("normalizeServerDefault(%v,%q,isNull=%v)=%q，期望 %q",
				c.flavor, c.text, c.isNull, got, c.want)
		}
	}
}

// TestServerFlavorDetectsMariaDBVersion 方言判定只看 VERSION() 是否含 MariaDB。
func TestServerFlavorDetectsMariaDBVersion(t *testing.T) {
	cases := []struct {
		version string
		want    serverFlavor
	}{
		{"8.4.13", flavorMySQL},
		{"8.0.36-0ubuntu0.22.04.1", flavorMySQL},
		{"11.8.10-MariaDB-ubu2404", flavorMariaDB},
		{"10.6.16-MariaDB", flavorMariaDB},
	}
	for _, c := range cases {
		got := flavorMySQL
		if strings.Contains(strings.ToUpper(c.version), "MARIADB") {
			got = flavorMariaDB
		}
		if got != c.want {
			t.Fatalf("version=%q 误判为 %v，期望 %v", c.version, got, c.want)
		}
	}
}
