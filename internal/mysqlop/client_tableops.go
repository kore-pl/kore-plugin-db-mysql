package mysqlop

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/pengtang1024/kore/pkg/pluginapi"
)

// 表操作真实执行面：所有 SQL 通过 stdin 交给 mysql 客户端；密码不进 argv。
// 标识符由调用层白名单校验并反引号包裹；? 占位符在本文件按服务端 sql_mode 单点绑定。

// bindSQL 按服务端 sql_mode 把模板的 ? 依次绑定为字面量。
func (c *Client) bindSQL(instance InstanceConfig, template string, values []string) (string, error) {
	escapes, err := c.backslashEscapes(instance)
	if err != nil {
		return "", err
	}
	bound, err := renderBoundStatement(template, values, escapes)
	if err != nil {
		return "", opErrorf(pluginapi.E_INTERNAL, "SQL 绑定失败: %v", err)
	}
	return bound, nil
}

// Tables 查询业务表列表。
func (c *Client) Tables(instance InstanceConfig, database string) ([]string, error) {
	if err := ValidateDatabaseName(database); err != nil {
		return nil, opErrorf(pluginapi.E_INVALID, "%s", err.Error())
	}
	sql, err := c.bindSQL(instance, tableListSQL(), []string{database})
	if err != nil {
		return nil, err
	}
	result, err := c.Query(instance, sql, maxQueryLimit)
	if err != nil {
		return nil, err
	}
	tables := make([]string, 0, len(result.Rows))
	for _, row := range result.Rows {
		var item struct {
			TableName string `json:"TABLE_NAME"`
		}
		if err := json.Unmarshal(row, &item); err != nil {
			return nil, opErrorf(pluginapi.E_INTERNAL, "解析表列表失败: %v", err)
		}
		if item.TableName != "" {
			tables = append(tables, item.TableName)
		}
	}
	return tables, nil
}

// columnNames 读取表的显式列名（用于禁止 SELECT *）。
func (c *Client) columnNames(instance InstanceConfig, database, table string) ([]string, error) {
	sql, err := c.bindSQL(instance,
		"SELECT COLUMN_NAME FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ? ORDER BY ORDINAL_POSITION",
		[]string{database, table})
	if err != nil {
		return nil, err
	}
	// 上限取 MaxTableColumns：MySQL 单表最多 1017 列。旧实现复用 maxQueryLimit(=1000)，
	// 宽度超过 1000 列的表会被**静默截断**——tableRows 只 SELECT 前 1000 列却仍报成功
	// （真机 2026-12-01：1010 列表 tableRows 直接返回 columns=[]）。这里额外校验
	// 是否真的读满上限，读满即说明可能还有列没读到，必须报错而不是交半张表。
	result, err := c.Query(instance, sql, MaxTableColumns)
	if err != nil {
		return nil, err
	}
	if len(result.Rows) >= MaxTableColumns {
		return nil, opErrorf(pluginapi.E_UNSUPPORTED,
			"表 %s.%s 的列数超过 %d 上限，无法安全读取完整列清单，请改用 db-mysql.query 指定列", database, table, MaxTableColumns)
	}
	columns := make([]string, 0, len(result.Rows))
	for _, raw := range result.Rows {
		var item struct {
			Name string `json:"COLUMN_NAME"`
		}
		if err := json.Unmarshal(raw, &item); err != nil {
			return nil, opErrorf(pluginapi.E_INTERNAL, "解析列名失败: %v", err)
		}
		if item.Name == "" {
			return nil, opErrorf(pluginapi.E_UPSTREAM, "information_schema 返回空列名")
		}
		columns = append(columns, item.Name)
	}
	if len(columns) == 0 {
		return nil, opErrorf(pluginapi.E_NOTFOUND, "表 %s.%s 不存在或没有列", database, table)
	}
	return columns, nil
}

// TableCount 查询分页总数。
func (c *Client) TableCount(instance InstanceConfig, database, table, whereSQL string, whereValues []string) (int64, error) {
	if err := ValidateDatabaseName(database); err != nil {
		return 0, opErrorf(pluginapi.E_INVALID, "%s", err.Error())
	}
	if err := ValidateTableName(table); err != nil {
		return 0, opErrorf(pluginapi.E_INVALID, "%s", err.Error())
	}
	template, values := tableCountSQL(database, table, whereSQL, whereValues)
	sql, err := c.bindSQL(instance, template, values)
	if err != nil {
		return 0, err
	}
	return c.scalarInt(instance, sql)
}

// TableRows 查询一页数据。
func (c *Client) TableRows(instance InstanceConfig, database, table, whereSQL, orderSQL string, whereValues []string, offset, pageSize int) (TableRowsResult, error) {
	if err := ValidateDatabaseName(database); err != nil {
		return TableRowsResult{}, opErrorf(pluginapi.E_INVALID, "%s", err.Error())
	}
	if err := ValidateTableName(table); err != nil {
		return TableRowsResult{}, opErrorf(pluginapi.E_INVALID, "%s", err.Error())
	}
	columnList, err := c.columnNames(instance, database, table)
	if err != nil {
		return TableRowsResult{}, err
	}
	template, values := tableRowsSQL(database, table, columnList, whereSQL, orderSQL, whereValues, pageSize, offset)
	sql, err := c.bindSQL(instance, template, values)
	if err != nil {
		return TableRowsResult{}, err
	}
	result, err := c.Query(instance, sql, pageSize)
	if err != nil {
		return TableRowsResult{}, err
	}
	// mysql --batch 在**零行结果**时不输出表头（真机 2026-12-01 复现：`SELECT id,note
	// FROM n WHERE id=999` 的 stdout 为空）。于是分页查不到数据时 columns 会退化成空
	// 数组，调用方拿不到「这张表有哪些列」。列清单已经在上一步从 information_schema
	// 读出，这里直接回填，保证「列清单」与「有没有行」解耦。
	columns := result.Columns
	if len(columns) == 0 {
		columns = columnList
	}
	return TableRowsResult{Columns: columns, Rows: result.Rows, Truncated: result.Truncated}, nil
}

// InsertRow 执行单行 INSERT。
//
// values 是调用层已校验的显式类型值：kind=null 在模板里落成 NULL 字面量、不产生绑定项，
// 因此不能先压成 []string 再从字符串还原（那会丢掉 NULL 并让列数与值数错位）。
func (c *Client) InsertRow(instance InstanceConfig, database, table string, columns []string, values []TableRowValue) (int64, error) {
	template, bindValues, perr := insertSQL(database, table, columns, values)
	if perr != nil {
		return 0, opErrorf(perr.Code, "%s", perr.Message)
	}
	return c.execDML(instance, template, bindValues)
}

// UpdateRow 执行按主键定位的 UPDATE。
func (c *Client) UpdateRow(instance InstanceConfig, database, table string, columns []string, values []TableRowValue, whereSQL string, whereValues []string) (int64, error) {
	template, bindValues, perr := updateSQL(database, table, columns, values, whereSQL, whereValues)
	if perr != nil {
		return 0, opErrorf(perr.Code, "%s", perr.Message)
	}
	return c.execDML(instance, template, bindValues)
}

// DeleteRow 执行按主键定位的 DELETE。
func (c *Client) DeleteRow(instance InstanceConfig, database, table, whereSQL string, whereValues []string) (int64, error) {
	template, values := deleteSQL(database, table, whereSQL, whereValues)
	return c.execDML(instance, template, values)
}

// toRowValues 已移除：InsertRow/UpdateRow 直接接收 []TableRowValue。
// 旧的「先压成 []string 再由执行面还原」路径会丢掉 kind=null，见 types.go 注释。

// execDML 绑定 DML 模板、执行并读 ROW_COUNT()。
func (c *Client) execDML(instance InstanceConfig, template string, values []string) (int64, error) {
	sql, err := c.bindSQL(instance, template, values)
	if err != nil {
		return 0, err
	}
	// DML 与 ROW_COUNT 必须在同一会话里：用 stdin 一次送两条语句（-e 不允许含密码）。
	batch := sql + "; SELECT ROW_COUNT();"
	stdout, err := c.runStdin(instance, batch)
	if err != nil {
		return 0, err
	}
	rows, err := parseTSV(stdout, false)
	if err != nil {
		return 0, opErrorf(pluginapi.E_INTERNAL, "解析 DML 结果失败: %v", err)
	}
	if len(rows) == 0 || len(rows[len(rows)-1]) == 0 {
		return 0, opErrorf(pluginapi.E_UPSTREAM, "DML 未返回 ROW_COUNT()")
	}
	affected, err := strconv.ParseInt(strings.TrimSpace(rows[len(rows)-1][0]), 10, 64)
	if err != nil {
		return 0, opErrorf(pluginapi.E_UPSTREAM, "无法解析 ROW_COUNT(): %q", rows[len(rows)-1][0])
	}
	return affected, nil
}

// DescribeTable 解析 information_schema + SHOW CREATE TABLE 为显式结构。
func (c *Client) DescribeTable(instance InstanceConfig, database, table string) (TableSchema, error) {
	if perr := validateTableRef(database, table, false); perr != nil {
		return TableSchema{}, opErrorf(perr.Code, "%s", perr.Message)
	}
	flavor, err := c.serverFlavor(instance)
	if err != nil {
		return TableSchema{}, err
	}
	schema := TableSchema{Database: database, Table: table, Columns: []TableColumnSchema{}, Indexes: []TableIndexSchema{}, PrimaryKey: []string{}, ForeignKeys: []TableForeignKey{}}
	metaSQL, err := c.bindSQL(instance, tableMetaSQL(), []string{database, table})
	if err != nil {
		return TableSchema{}, err
	}
	meta, err := c.Query(instance, metaSQL, maxQueryLimit)
	if err != nil {
		return TableSchema{}, err
	}
	if len(meta.Rows) > 0 {
		var row struct {
			Engine       string `json:"ENGINE"`
			Collation    string `json:"TABLE_COLLATION"`
			RowFormat    string `json:"ROW_FORMAT"`
			TableComment string `json:"TABLE_COMMENT"`
		}
		if err := json.Unmarshal(meta.Rows[0], &row); err != nil {
			return TableSchema{}, opErrorf(pluginapi.E_INTERNAL, "解析表元数据失败: %v", err)
		}
		schema.Engine = row.Engine
		schema.Collation = row.Collation
		schema.RowFormat = row.RowFormat
		schema.Comment = row.TableComment
		if index := strings.IndexByte(schema.Collation, '_'); index > 0 {
			schema.Charset = schema.Collation[:index]
		}
	}
	columnSQL, err := c.bindSQL(instance, columnSchemaSQL(), []string{database, table})
	if err != nil {
		return TableSchema{}, err
	}
	columns, err := c.Query(instance, columnSQL, maxQueryLimit)
	if err != nil {
		return TableSchema{}, err
	}
	for _, raw := range columns.Rows {
		var item struct {
			Name       string       `json:"COLUMN_NAME"`
			DataType   string       `json:"DATA_TYPE"`
			ColumnType string       `json:"COLUMN_TYPE"`
			Nullable   string       `json:"IS_NULLABLE"`
			Default    nullableText `json:"COLUMN_DEFAULT"`
			Extra      string       `json:"EXTRA"`
			Comment    string       `json:"COLUMN_COMMENT"`
			Charset    string       `json:"CHARACTER_SET_NAME"`
			Collation  string       `json:"COLLATION_NAME"`
			Ordinal    int          `json:"ORDINAL_POSITION"`
		}
		if err := json.Unmarshal(raw, &item); err != nil {
			return TableSchema{}, opErrorf(pluginapi.E_INTERNAL, "解析列结构失败: %v", err)
		}
		schema.Columns = append(schema.Columns, TableColumnSchema{
			Name: item.Name, DataType: item.DataType, ColumnType: item.ColumnType,
			Nullable: strings.EqualFold(item.Nullable, "YES"),
			// MariaDB 的 COLUMN_DEFAULT 保留引号原文，统一归一成裸文本（见 flavor.go）。
			DefaultValue:  normalizeServerDefault(flavor, item.Default.Text, item.Default.IsNull),
			DefaultIsNull: item.Default.IsNull,
			Extra:         item.Extra, Comment: item.Comment, CharacterSet: item.Charset,
			Collation: item.Collation, OrdinalPosition: item.Ordinal,
		})
	}
	if len(schema.Columns) >= MaxTableColumns {
		return TableSchema{}, opErrorf(pluginapi.E_UNSUPPORTED,
			"表 %s.%s 的列数超过 %d 上限，无法返回完整结构，请改用 db-mysql.query 查 information_schema", database, table, MaxTableColumns)
	}
	indexes, err := c.Indexes(instance, database, table)
	if err != nil {
		return TableSchema{}, err
	}
	schema.Indexes = indexes
	for _, index := range indexes {
		if strings.EqualFold(index.Name, "PRIMARY") {
			for _, column := range index.Columns {
				schema.PrimaryKey = append(schema.PrimaryKey, column.Column)
			}
		}
	}
	// SHOW CREATE TABLE 的 create_sql 是多行文本：必须用**默认转义**模式（raw=false），
	// 让值里的换行落成字面 `\n` 由 parseTSV 还原；用 `--raw` 会让换行原样输出、
	// 被 TSV 按行拆开，create_sql 只剩首行（"CREATE TABLE `demo` ("）。
	createRows, err := c.run(instance, "SHOW CREATE TABLE "+qualifiedTable(database, table), true, false)
	if err != nil {
		return TableSchema{}, err
	}
	if len(createRows) > 0 && len(createRows[0]) >= 2 {
		schema.CreateSQL = createRows[0][1]
		schema.ForeignKeys = parseForeignKeys(schema.CreateSQL)
	}
	return schema, nil
}

// Indexes 查询索引结构。
func (c *Client) Indexes(instance InstanceConfig, database, table string) ([]TableIndexSchema, error) {
	if perr := validateTableRef(database, table, false); perr != nil {
		return nil, opErrorf(perr.Code, "%s", perr.Message)
	}
	flavor, err := c.serverFlavor(instance)
	if err != nil {
		return nil, err
	}
	sql, err := c.bindSQL(instance, indexSchemaSQL(flavor), []string{database, table})
	if err != nil {
		return nil, err
	}
	result, err := c.Query(instance, sql, maxQueryLimit)
	if err != nil {
		return nil, err
	}
	byName := make(map[string]*TableIndexSchema)
	order := make([]string, 0)
	for _, raw := range result.Rows {
		var item struct {
			Name      string `json:"INDEX_NAME"`
			NonUnique int    `json:"NON_UNIQUE"`
			Type      string `json:"INDEX_TYPE"`
			Column    string `json:"COLUMN_NAME"`
			Seq       int    `json:"SEQ_IN_INDEX"`
			SubPart   int    `json:"SUB_PART"`
			Comment   string `json:"INDEX_COMMENT"`
			Visible   string `json:"IS_VISIBLE"`
		}
		if err := json.Unmarshal(raw, &item); err != nil {
			return nil, opErrorf(pluginapi.E_INTERNAL, "解析索引结构失败: %v", err)
		}
		index, ok := byName[item.Name]
		if !ok {
			index = &TableIndexSchema{Name: item.Name, Unique: item.NonUnique == 0, Type: item.Type, Method: item.Type, Comment: item.Comment, Visible: item.Visible, Columns: []TableIndexColumn{}}
			byName[item.Name] = index
			order = append(order, item.Name)
		}
		index.Columns = append(index.Columns, TableIndexColumn{Column: item.Column, SubPart: item.SubPart})
	}
	out := make([]TableIndexSchema, 0, len(order))
	for _, name := range order {
		out = append(out, *byName[name])
	}
	return out, nil
}

// CreateIndex 创建索引（DDL 走 stdin）。
func (c *Client) CreateIndex(instance InstanceConfig, database, table, name string, columns []TableIndexColumn, unique bool) error {
	if perr := validateTableRef(database, table, true); perr != nil {
		return opErrorf(perr.Code, "%s", perr.Message)
	}
	if err := ValidateTableName(name); err != nil {
		return opErrorf(pluginapi.E_INVALID, "%s", err.Error())
	}
	statement := createIndexSQL(database, table, name, columns, unique)
	return c.execSQL(instance, statement)
}

// DropIndex 删除索引（DDL 走 stdin）。
func (c *Client) DropIndex(instance InstanceConfig, database, table, name string) error {
	if perr := validateTableRef(database, table, true); perr != nil {
		return opErrorf(perr.Code, "%s", perr.Message)
	}
	if err := ValidateTableName(name); err != nil {
		return opErrorf(pluginapi.E_INVALID, "%s", err.Error())
	}
	return c.execSQL(instance, dropIndexSQL(database, table, name))
}

// Explain 执行只读 EXPLAIN；可选 database 用 USE 切换，但整批仍是单条只读语句。
//
// SELECT 补 EXPLAIN 前缀；SHOW/EXPLAIN/DESCRIBE 原样透传（不再二次加前缀）。
func (c *Client) Explain(instance InstanceConfig, database, sql string, limit int) (ExplainResult, error) {
	statement := explainStatement(sql)
	if database != "" {
		if err := ValidateDatabaseName(database); err != nil {
			return ExplainResult{}, opErrorf(pluginapi.E_INVALID, "%s", err.Error())
		}
		statement = "USE " + tickIdentifier(database) + "; " + statement
	}
	result, err := c.Query(instance, statement, limit)
	if err != nil {
		return ExplainResult{}, err
	}
	return ExplainResult{Columns: result.Columns, Rows: result.Rows, Truncated: result.Truncated}, nil
}

// parseForeignKeys 从 SHOW CREATE TABLE 的 CONSTRAINT 行解析外键摘要（显式结构，不解析成 map）。
//
// 复合外键形如 `FOREIGN KEY (\`a\`, \`b\`) REFERENCES \`cparent\` (\`a\`, \`b\`)`：
// 旧实现只 Trim 首尾反引号，于是中间那个反引号残留，输出成 "a`, `b"（真机 2026-12-01 复现）。
// 这里按逗号切分后逐个剥离反引号，复合键输出成 "a,b"，单列键输出成 "a"（与旧输出兼容）。
func parseForeignKeys(createSQL string) []TableForeignKey {
	out := []TableForeignKey{}
	for _, line := range strings.Split(createSQL, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(strings.ToUpper(trimmed), "CONSTRAINT ") || !strings.Contains(strings.ToUpper(trimmed), "FOREIGN KEY") {
			continue
		}
		fields := strings.Fields(trimmed)
		if len(fields) < 6 {
			continue
		}
		name := strings.Trim(fields[1], "`")
		columns := ""
		if start, end := strings.Index(trimmed, "FOREIGN KEY ("), strings.Index(trimmed, ") REFERENCES "); start >= 0 && end > start {
			columns = splitBacktickList(trimmed[start+len("FOREIGN KEY (") : end])
		}
		refTable, refColumns := "", ""
		if index := strings.Index(strings.ToUpper(trimmed), "REFERENCES "); index >= 0 {
			remainder := strings.TrimSpace(trimmed[index+len("REFERENCES "):])
			parts := strings.SplitN(remainder, " ", 2)
			refTable = strings.Trim(parts[0], "`")
			if len(parts) == 2 {
				if start := strings.Index(parts[1], "("); start >= 0 {
					if end := strings.Index(parts[1][start+1:], ")"); end >= 0 {
						refColumns = splitBacktickList(parts[1][start+1 : start+1+end])
					}
				}
			}
		}
		out = append(out, TableForeignKey{Name: name, Columns: columns, ReferencedTable: refTable, ReferencedCols: refColumns})
	}
	return out
}

// splitBacktickList 把 “ `a`, `b` “ 这类列清单还原成 "a,b"；单列时输出 "a"。
func splitBacktickList(raw string) string {
	parts := strings.Split(raw, ",")
	names := make([]string, 0, len(parts))
	for _, part := range parts {
		name := strings.Trim(strings.TrimSpace(part), "`")
		if name != "" {
			names = append(names, name)
		}
	}
	return strings.Join(names, ",")
}

var _ Executor = (*Client)(nil)
