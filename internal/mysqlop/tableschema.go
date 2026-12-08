package mysqlop

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"

	"github.com/pengtang1024/kore/pkg/pluginapi"
)

// 表操作 SQL 构造的纯函数层。
//
// 安全纪律：库名/表名/列名/索引名先过白名单（identifiers.go），再用反引号包裹；
// 数据值只写 `?` 占位符，原始值以独立切片传给 Client，由 renderBoundStatement 在
// 查过服务端 sql_mode 后单点绑定。本文件不接受调用方原始 SQL 片段（explain 例外，
// 先过只读白名单）。

// 表操作统一上限。
const (
	DefaultTableRowsPageSize = 50
	MaxTableRowsPageSize     = 200
	MaxColumnNameLength      = 64
	MaxIndexNameLength       = 64
	MaxIndexColumns          = 16
	MaxPrimaryKeyColumns     = 8
	MaxWhereConditions       = 20
	MaxOrderColumns          = 8
	MaxExplainSQLBytes       = 16 * 1024
	// MaxTableColumns 是单表列清单的读取上限。MySQL 的硬上限是 1017 列，
	// 取 1024 留余量；**超过就报错而不是静默截断**——静默截断会让 tableRows
	// 只取部分列却仍然返回「成功」，调用方拿到的是残缺表结构。
	MaxTableColumns = 1024
)

// numberLiteralRE 约束 number 值进入 SQL 前是纯十进制字面量，绝不含表达式/注释。
var numberLiteralRE = regexp.MustCompile(`^-?(?:[0-9]+(?:\.[0-9]+)?|\.[0-9]+)$`)

// TableRowValue 是行数据里的显式类型值；对外 schema 不使用 any/object。
// Kind 只允许 null/string/number/bool；Value 是对应文本表示（null 可为空串）。
type TableRowValue struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

// TableWhereCondition 是 WHERE 的一个显式条件；Op 只允许 =/!=/>/>=/</<=/LIKE。
type TableWhereCondition struct {
	Column string        `json:"column"`
	Op     string        `json:"op"`
	Value  TableRowValue `json:"value"`
}

// TableOrderColumn 是 ORDER BY 的一列；Direction 只允许 asc/desc（空串按 asc）。
type TableOrderColumn struct {
	Column    string `json:"column"`
	Direction string `json:"direction"`
}

// TableColumnSchema 是从 information_schema.COLUMNS 解析出的显式列结构。
//
// DefaultValue / DefaultIsNull 必须成对读：MySQL 的 COLUMN_DEFAULT 为 NULL 表示
// 「没有默认值」，为空串表示「默认值是空串」，两者是不同的表结构。
type TableColumnSchema struct {
	Name            string `json:"name"`
	DataType        string `json:"data_type"`
	ColumnType      string `json:"column_type"`
	Nullable        bool   `json:"nullable"`
	DefaultValue    string `json:"default_value"`
	DefaultIsNull   bool   `json:"default_is_null"`
	Extra           string `json:"extra"`
	Comment         string `json:"comment"`
	CharacterSet    string `json:"character_set"`
	Collation       string `json:"collation"`
	OrdinalPosition int    `json:"ordinal_position"`
}

// nullableText 解码 information_schema 里「同一个列可能回数字、字符串或 NULL」的文本列。
//
// 为什么不能直接解到 string：mysql --batch 按**值的字面形态**输出，COLUMN_DEFAULT 是
// 表达式原文而不是带引号的字符串——`INT DEFAULT 0` 输出 `0`、`DECIMAL DEFAULT 1.50`
// 输出 `1.50`、甚至 `VARCHAR DEFAULT '1234'` 也输出 `1234`。这些都被 buildRow 编码成
// JSON number，直接 json.Unmarshal 到 string 会报
// `cannot unmarshal number into Go struct field .COLUMN_DEFAULT of type string`，
// 让 describeTable 对**任何带数字默认值的表**整体失败（真机 2026-12-01 复现）。
type nullableText struct {
	IsNull bool
	Text   string
}

// UnmarshalJSON 同时接受 null / string / number / bool，非字符串值保留原始字面量。
func (t *nullableText) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		t.IsNull, t.Text = true, ""
		return nil
	}
	var text string
	if err := json.Unmarshal(data, &text); err == nil {
		t.IsNull, t.Text = false, text
		return nil
	}
	// number / bool：默认值原文就是字面量本身，保留原文比转成 float 更保真
	// （1.50 不会退化成 1.5，大整数不会掉精度）。
	t.IsNull, t.Text = false, string(data)
	return nil
}

// TableIndexColumn 是索引中的一列；SubPart 为 0 表示整列。
type TableIndexColumn struct {
	Column  string `json:"column"`
	SubPart int    `json:"sub_part"`
}

// TableIndexSchema 是从 information_schema.STATISTICS 解析出的显式索引结构。
type TableIndexSchema struct {
	Name    string             `json:"name"`
	Unique  bool               `json:"unique"`
	Type    string             `json:"type"`
	Method  string             `json:"method"`
	Columns []TableIndexColumn `json:"columns"`
	Comment string             `json:"comment"`
	Visible string             `json:"visible"`
}

// TableForeignKey 是从 SHOW CREATE TABLE 解析出的外键约束摘要。
type TableForeignKey struct {
	Name            string `json:"name"`
	Columns         string `json:"columns"`
	ReferencedTable string `json:"referenced_table"`
	ReferencedCols  string `json:"referenced_columns"`
}

// TableSchema 是 describeTable 的显式结果结构。
type TableSchema struct {
	Instance    string              `json:"instance"`
	Database    string              `json:"database"`
	Table       string              `json:"table"`
	Engine      string              `json:"engine"`
	Charset     string              `json:"charset"`
	Collation   string              `json:"collation"`
	RowFormat   string              `json:"row_format"`
	Comment     string              `json:"comment"`
	Columns     []TableColumnSchema `json:"columns"`
	Indexes     []TableIndexSchema  `json:"indexes"`
	PrimaryKey  []string            `json:"primary_key"`
	ForeignKeys []TableForeignKey   `json:"foreign_keys"`
	CreateSQL   string              `json:"create_sql"`
}

// TableListResult 是 tables 的结构化结果。
type TableListResult struct {
	Instance string   `json:"instance"`
	Database string   `json:"database"`
	Tables   []string `json:"tables"`
	Count    int      `json:"count"`
}

// TableRowsResult 是 tableRows 的结构化结果；Count 单独查 COUNT(*)，不受分页影响。
type TableRowsResult struct {
	Instance  string            `json:"instance"`
	Database  string            `json:"database"`
	Table     string            `json:"table"`
	Columns   []string          `json:"columns"`
	Rows      []json.RawMessage `json:"rows"`
	Count     int64             `json:"count"`
	Page      int               `json:"page"`
	PageSize  int               `json:"page_size"`
	RowCount  int               `json:"row_count"`
	Truncated bool              `json:"truncated"`
}

// TableMutationResult 是 insertRow/updateRow/deleteRow/索引变更的统一结果。
type TableMutationResult struct {
	Instance  string `json:"instance"`
	Database  string `json:"database"`
	Table     string `json:"table"`
	Operation string `json:"operation"`
	Changed   bool   `json:"changed"`
	Rows      int64  `json:"rows"`
}

// TableIndexesResult 是 indexes 的结构化结果。
type TableIndexesResult struct {
	Instance string             `json:"instance"`
	Database string             `json:"database"`
	Table    string             `json:"table"`
	Indexes  []TableIndexSchema `json:"indexes"`
	Count    int                `json:"count"`
}

// ExplainResult 是 explain 的结构化结果。
type ExplainResult struct {
	Instance  string            `json:"instance"`
	Database  string            `json:"database"`
	SQL       string            `json:"sql"`
	Columns   []string          `json:"columns"`
	Rows      []json.RawMessage `json:"rows"`
	RowCount  int               `json:"row_count"`
	Truncated bool              `json:"truncated"`
}

// 方法入参形状（全部显式字段，禁止 any/object）。
type tableRowsParams struct {
	Instance string                `json:"instance"`
	Database string                `json:"database"`
	Table    string                `json:"table"`
	Where    []TableWhereCondition `json:"where"`
	Order    []TableOrderColumn    `json:"order"`
	Page     int                   `json:"page"`
	PageSize int                   `json:"page_size"`
}

type insertRowParams struct {
	Instance string          `json:"instance"`
	Database string          `json:"database"`
	Table    string          `json:"table"`
	Columns  []string        `json:"columns"`
	Values   []TableRowValue `json:"values"`
	Confirm  bool            `json:"confirm"`
}

type updateRowParams struct {
	Instance   string                `json:"instance"`
	Database   string                `json:"database"`
	Table      string                `json:"table"`
	Columns    []string              `json:"columns"`
	Values     []TableRowValue       `json:"values"`
	PrimaryKey []TableWhereCondition `json:"primary_key"`
	Confirm    bool                  `json:"confirm"`
}

type deleteRowParams struct {
	Instance   string                `json:"instance"`
	Database   string                `json:"database"`
	Table      string                `json:"table"`
	PrimaryKey []TableWhereCondition `json:"primary_key"`
	Confirm    bool                  `json:"confirm"`
}

type describeTableParams struct {
	Instance string `json:"instance"`
	Database string `json:"database"`
	Table    string `json:"table"`
}

type indexesParams struct {
	Instance string `json:"instance"`
	Database string `json:"database"`
	Table    string `json:"table"`
}

type createIndexParams struct {
	Instance    string             `json:"instance"`
	Database    string             `json:"database"`
	Table       string             `json:"table"`
	Name        string             `json:"name"`
	Columns     []TableIndexColumn `json:"columns"`
	Unique      bool               `json:"unique"`
	Confirm     bool               `json:"confirm"`
	ConfirmText string             `json:"confirm_text"`
}

type dropIndexParams struct {
	Instance    string `json:"instance"`
	Database    string `json:"database"`
	Table       string `json:"table"`
	Name        string `json:"name"`
	Confirm     bool   `json:"confirm"`
	ConfirmText string `json:"confirm_text"`
}

type explainParams struct {
	Instance string `json:"instance"`
	SQL      string `json:"sql"`
	Database string `json:"database"`
}

// validateTableRef 校验库/表标识符，并拒绝系统库的写操作。
func validateTableRef(database, table string, write bool) *pluginapi.Error {
	if err := ValidateDatabaseName(database); err != nil {
		return invalid(err.Error())
	}
	if err := ValidateTableName(table); err != nil {
		return invalid(err.Error())
	}
	if write {
		if _, system := systemDatabases[strings.ToLower(database)]; system {
			return unauthorized("禁止操作系统库 " + database + "：请在业务库中操作")
		}
	}
	return nil
}

// validateColumnName 校验列名（只接受 ASCII 字母数字下划线，不含点号）。
func validateColumnName(name string) *pluginapi.Error {
	if name == "" || len(name) > MaxColumnNameLength {
		return invalid("列名不得为空，且长度不应超过 " + strconv.Itoa(MaxColumnNameLength) + "，请检查列名后重试")
	}
	if !tableNameRE.MatchString(name) {
		return invalid("列名无效，请检查后改名重试: " + name + " 非法：只应使用字母、数字与下划线，请改名后重试")
	}
	return nil
}

// normalizeRowValue 校验并归一化显式值：返回 SQL 模板片段（? 或 NULL）与原始绑定值。
func normalizeRowValue(value TableRowValue) (string, string, bool, *pluginapi.Error) {
	if len(value.Value) > maxSQLBytes {
		return "", "", false, invalid("行数据值超过 64 KiB 上限，请缩短内容后重试")
	}
	switch value.Kind {
	case "null":
		return "NULL", "", false, nil
	case "string":
		return "?", value.Value, true, nil
	case "number":
		text := strings.TrimSpace(value.Value)
		if text == "" || !numberLiteralRE.MatchString(text) {
			return "", "", false, invalid("number 值非法：应为十进制数字（可带负号与小数），请修正后重试")
		}
		return "?", text, true, nil
	case "bool":
		switch strings.ToLower(strings.TrimSpace(value.Value)) {
		case "true", "1":
			return "?", "1", true, nil
		case "false", "0":
			return "?", "0", true, nil
		default:
			return "", "", false, invalid("bool 值非法：只应为 true/false，请修正后重试")
		}
	default:
		return "", "", false, invalid("行数据 kind 非法：应为 null/string/number/bool 之一，请修正后重试")
	}
}

// whereSQL 把显式条件列表拼成 WHERE 模板与绑定值；null 直接写 NULL，其余用 ?。
func whereSQL(conditions []TableWhereCondition) (string, []string, *pluginapi.Error) {
	if len(conditions) == 0 {
		return "", nil, nil
	}
	if len(conditions) > MaxWhereConditions {
		return "", nil, invalid("where 条件数超过上限，请拆分查询后重试: " + strconv.Itoa(MaxWhereConditions))
	}
	operators := map[string]string{
		"=": "=", "!=": "!=", ">": ">", ">=": ">=", "<": "<", "<=": "<=", "like": "LIKE",
	}
	parts := make([]string, 0, len(conditions))
	values := make([]string, 0, len(conditions))
	for _, condition := range conditions {
		if perr := validateColumnName(condition.Column); perr != nil {
			return "", nil, perr
		}
		op, ok := operators[strings.ToLower(strings.TrimSpace(condition.Op))]
		if !ok {
			return "", nil, invalid("where.op 非法：应为 = != > >= < <= LIKE 之一，请修正后重试")
		}
		// SQL 三值逻辑：`col = NULL` 永远不成立（结果集为空），`col != NULL` 同样永远
		// 不成立。真正的 NULL 判等必须用 `IS NULL` / `IS NOT NULL`。这里按操作符把
		// null 值翻译成 IS 判断，否则「查所有 note 为空的记录」会静默返回 0 行。
		if condition.Value.Kind == "null" {
			switch op {
			case "=":
				parts = append(parts, tickIdentifier(condition.Column)+" IS NULL")
			case "!=":
				parts = append(parts, tickIdentifier(condition.Column)+" IS NOT NULL")
			default:
				return "", nil, invalid("where.value=null 只支持 = 或 !=：其它比较操作符对 NULL 无意义，请改用 IS NULL / IS NOT NULL")
			}
			continue
		}
		placeholder, value, bind, perr := normalizeRowValue(condition.Value)
		if perr != nil {
			return "", nil, perr
		}
		parts = append(parts, tickIdentifier(condition.Column)+" "+op+" "+placeholder)
		if bind {
			values = append(values, value)
		}
	}
	return " WHERE " + strings.Join(parts, " AND "), values, nil
}

// orderSQL 把显式排序列拼成 ORDER BY 子句。
func orderSQL(columns []TableOrderColumn) (string, *pluginapi.Error) {
	if len(columns) == 0 {
		return "", nil
	}
	if len(columns) > MaxOrderColumns {
		return "", invalid("order 列数超过上限，请减少排序列后重试: " + strconv.Itoa(MaxOrderColumns))
	}
	parts := make([]string, 0, len(columns))
	for _, item := range columns {
		if perr := validateColumnName(item.Column); perr != nil {
			return "", perr
		}
		direction := strings.ToLower(strings.TrimSpace(item.Direction))
		if direction == "" {
			direction = "asc"
		}
		if direction != "asc" && direction != "desc" {
			return "", invalid("order.direction 非法：应为 asc/desc，请修正后重试")
		}
		parts = append(parts, tickIdentifier(item.Column)+" "+strings.ToUpper(direction))
	}
	return " ORDER BY " + strings.Join(parts, ", "), nil
}

// validatePrimaryKey 校验主键/行定位条件：至少一列、最多 8 列，禁止 LIKE 与 null。
func validatePrimaryKey(conditions []TableWhereCondition) *pluginapi.Error {
	if len(conditions) == 0 {
		return invalid("缺少 primary_key：请显式给出主键定位条件，例如 [{column:\"id\",op:\"=\",value:{kind:\"number\",value:\"1\"}}]")
	}
	if len(conditions) > MaxPrimaryKeyColumns {
		return invalid("primary_key 列数超过上限，请减少定位列后重试: " + strconv.Itoa(MaxPrimaryKeyColumns))
	}
	for _, condition := range conditions {
		if strings.EqualFold(strings.TrimSpace(condition.Op), "like") {
			return invalid("primary_key 不支持 LIKE：请改用 = 精确定位单行")
		}
		if condition.Value.Kind == "null" {
			return invalid("primary_key 不接受 null：请给出精确的主键值后再重试")
		}
	}
	return nil
}

// validateExplainSQL 只接受 SELECT/SHOW/EXPLAIN 开头的单条只读语句（复用 query 的读白名单）。
func validateExplainSQL(sql string) *pluginapi.Error {
	if len(sql) > MaxExplainSQLBytes {
		return invalid("sql 超过 16 KiB 上限，请缩短语句后重试")
	}
	if perr := ValidateReadOnlySQL(sql); perr != nil {
		return invalid("explain 只接受只读语句，请改用 SELECT/SHOW/EXPLAIN：" + perr.Message)
	}
	switch firstKeyword(strings.TrimSpace(sql)) {
	case "SELECT", "SHOW", "EXPLAIN":
		return nil
	default:
		return invalid("explain 只接受 SELECT/SHOW/EXPLAIN 开头的语句，请修正后重试")
	}
}

// explainStatement 生成最终下发语句：只给 SELECT 补 EXPLAIN 前缀。
//
// 旧实现对任何语句都无条件拼 "EXPLAIN "，于是 explain("SHOW TABLES") 变成
// "EXPLAIN SHOW TABLES"、explain("EXPLAIN SELECT ...") 变成 "EXPLAIN EXPLAIN ..."，
// 两条都是语法错。这里按首关键字分流：EXPLAIN/SHOW/DESCRIBE 原样透传（它们本身
// 已是只读元语句），只有 SELECT 才需要 EXPLAIN 前缀。
func explainStatement(sql string) string {
	statement := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(sql), ";"))
	switch firstKeyword(statement) {
	case "SELECT":
		return "EXPLAIN " + statement
	default:
		return statement
	}
}

// 显式列 SQL（禁用 SELECT *）。
func tableListSQL() string {
	return "SELECT TABLE_NAME FROM information_schema.TABLES WHERE TABLE_SCHEMA = ? AND TABLE_TYPE = 'BASE TABLE' ORDER BY TABLE_NAME"
}

func columnSchemaSQL() string {
	return "SELECT COLUMN_NAME, DATA_TYPE, COLUMN_TYPE, IS_NULLABLE, COLUMN_DEFAULT, EXTRA, COLUMN_COMMENT, CHARACTER_SET_NAME, COLLATION_NAME, ORDINAL_POSITION " +
		"FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ? ORDER BY ORDINAL_POSITION"
}

// indexSchemaSQL 生成索引查询；visibleColumn 为空表示服务端没有可见性列。
//
// MySQL 8.0+ 的 information_schema.STATISTICS 有 IS_VISIBLE（不可见索引），
// MariaDB 没有该列（映射到 IGNORED，语义不同），硬写会让 MariaDB 上整条查询报
// ERROR 1054 Unknown column 'IS_VISIBLE'。缺失时用常量 'YES' 占位，保持结果结构稳定。
func indexSchemaSQL(flavor serverFlavor) string {
	visible := "'YES'"
	if flavor == flavorMySQL {
		visible = "IS_VISIBLE"
	}
	return "SELECT INDEX_NAME, NON_UNIQUE, INDEX_TYPE, COLUMN_NAME, SEQ_IN_INDEX, SUB_PART, INDEX_COMMENT, " + visible + " AS IS_VISIBLE " +
		"FROM information_schema.STATISTICS WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ? ORDER BY INDEX_NAME, SEQ_IN_INDEX"
}

func tableMetaSQL() string {
	return "SELECT ENGINE, TABLE_COLLATION, ROW_FORMAT, TABLE_COMMENT FROM information_schema.TABLES WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?"
}

// tableRowsSQL/tableCountSQL 返回带 ? 占位符的模板与绑定值。
//
// LIMIT/OFFSET 只能是**整数字面量**：MySQL 不接受把 LIMIT/OFFSET 写成字符串字面量
// （`LIMIT '1' OFFSET '0'` → ERROR 1064）。这两个值来自调用层已做范围的 int
// （page≥1、page_size∈[1,200]），不是用户字符串，直接以十进制写入模板不存在注入面；
// WHERE 里的数据值仍全部走 ? 绑定。
func tableRowsSQL(database, table string, columns []string, where, order string, whereValues []string, limit, offset int) (string, []string) {
	columnParts := make([]string, 0, len(columns))
	for _, column := range columns {
		columnParts = append(columnParts, tickIdentifier(column))
	}
	if len(columnParts) == 0 {
		// 空表列清单由调用层报错；这里给一个合法但不返回用户数据的占位避免 SELECT *。
		columnParts = append(columnParts, "1")
	}
	sql := "SELECT " + strings.Join(columnParts, ", ") + " FROM " + qualifiedTable(database, table) + where + order +
		" LIMIT " + strconv.Itoa(limit) + " OFFSET " + strconv.Itoa(offset)
	return sql, append([]string{}, whereValues...)
}

func tableCountSQL(database, table, where string, whereValues []string) (string, []string) {
	return "SELECT COUNT(*) FROM " + qualifiedTable(database, table) + where, whereValues
}

func qualifiedTable(database, table string) string {
	return tickIdentifier(database) + "." + tickIdentifier(table)
}

// insertSQL/updateSQL/deleteSQL 构造 DML 模板与绑定值（SET/WHERE 全用 ?）。
func insertSQL(database, table string, columns []string, values []TableRowValue) (string, []string, *pluginapi.Error) {
	if len(values) == 0 {
		return "", nil, invalid("缺少 values：请显式给出每列的 kind/value")
	}
	if len(columns) != len(values) {
		return "", nil, invalid("columns 与 values 数量不一致，请逐列补齐后重试")
	}
	columnParts := make([]string, 0, len(columns))
	placeholders := make([]string, 0, len(values))
	bindValues := make([]string, 0, len(values))
	for i, column := range columns {
		if perr := validateColumnName(column); perr != nil {
			return "", nil, perr
		}
		placeholder, value, bind, perr := normalizeRowValue(values[i])
		if perr != nil {
			return "", nil, perr
		}
		columnParts = append(columnParts, tickIdentifier(column))
		placeholders = append(placeholders, placeholder)
		if bind {
			bindValues = append(bindValues, value)
		}
	}
	sql := "INSERT INTO " + qualifiedTable(database, table) + " (" + strings.Join(columnParts, ", ") +
		") VALUES (" + strings.Join(placeholders, ", ") + ")"
	return sql, bindValues, nil
}

func updateSQL(database, table string, columns []string, values []TableRowValue, where string, whereValues []string) (string, []string, *pluginapi.Error) {
	if len(values) == 0 || len(columns) != len(values) {
		return "", nil, invalid("updateRow 需要 columns/values 且数量一致，请逐列补齐后重试")
	}
	setParts := make([]string, 0, len(columns))
	bindValues := make([]string, 0, len(values)+len(whereValues))
	for i, column := range columns {
		if perr := validateColumnName(column); perr != nil {
			return "", nil, perr
		}
		placeholder, value, bind, perr := normalizeRowValue(values[i])
		if perr != nil {
			return "", nil, perr
		}
		setParts = append(setParts, tickIdentifier(column)+" = "+placeholder)
		if bind {
			bindValues = append(bindValues, value)
		}
	}
	bindValues = append(bindValues, whereValues...)
	return "UPDATE " + qualifiedTable(database, table) + " SET " + strings.Join(setParts, ", ") + where, bindValues, nil
}

func deleteSQL(database, table, where string, whereValues []string) (string, []string) {
	return "DELETE FROM " + qualifiedTable(database, table) + where, whereValues
}

// createIndexSQL 构造 CREATE [UNIQUE] INDEX 语句；所有标识符已过白名单并反引号包裹。
func createIndexSQL(database, table, name string, columns []TableIndexColumn, unique bool) string {
	parts := make([]string, 0, len(columns))
	for _, column := range columns {
		identifier := tickIdentifier(column.Column)
		if column.SubPart > 0 {
			identifier += "(" + strconv.Itoa(column.SubPart) + ")"
		}
		parts = append(parts, identifier)
	}
	keyword := "INDEX"
	if unique {
		keyword = "UNIQUE INDEX"
	}
	return "CREATE " + keyword + " " + tickIdentifier(name) + " ON " + qualifiedTable(database, table) +
		" (" + strings.Join(parts, ", ") + ")"
}

func dropIndexSQL(database, table, name string) string {
	return "DROP INDEX " + tickIdentifier(name) + " ON " + qualifiedTable(database, table)
}
