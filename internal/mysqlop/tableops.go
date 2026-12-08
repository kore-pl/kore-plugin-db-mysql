package mysqlop

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/pengtang1024/kore/pkg/pluginapi"
)

// tableOps 是表/行/索引/EXPLAIN 方法的调用层：方法入参校验 + 执行面编排。
// SQL 模板中的 ? 由 Client 在服务端 sql_mode 探测后单点绑定（renderBoundStatement）。

// callTables 处理 db-mysql.tables：按库列表，不需要 table 参数。
func callTables(raw json.RawMessage, cfg Config, exec Executor) (json.RawMessage, *pluginapi.Error) {
	var p describeTableParams
	if perr := decodeParams(raw, &p); perr != nil {
		return nil, perr
	}
	// 只校验库名：tables 是「列出该库的表」，传 table 校验会强制要求表名（旧实现缺陷）。
	if err := ValidateDatabaseName(p.Database); err != nil {
		return nil, invalid(err.Error())
	}
	instance, perr := resolveInstance(cfg, p.Instance)
	if perr != nil {
		return nil, perr
	}
	tables, err := exec.Tables(instance, p.Database)
	if err != nil {
		return nil, classify(err)
	}
	if tables == nil {
		tables = []string{}
	}
	return encode(TableListResult{Instance: instance.Name, Database: p.Database, Tables: tables, Count: len(tables)})
}

// callTableRows 处理 db-mysql.tableRows：分页上限 200，count 单独查，不受分页影响。
func callTableRows(raw json.RawMessage, cfg Config, exec Executor) (json.RawMessage, *pluginapi.Error) {
	var p tableRowsParams
	if perr := decodeParams(raw, &p); perr != nil {
		return nil, perr
	}
	if perr := validateTableRef(p.Database, p.Table, false); perr != nil {
		return nil, perr
	}
	page, pageSize := p.Page, p.PageSize
	if page == 0 {
		page = 1
	}
	if pageSize == 0 {
		pageSize = DefaultTableRowsPageSize
	}
	if page < 1 || pageSize < 1 || pageSize > MaxTableRowsPageSize {
		return nil, invalid(fmt.Sprintf("page/page_size 越界：page≥1，page_size∈[1,%d]", MaxTableRowsPageSize))
	}
	where, whereValues, perr := whereSQL(p.Where)
	if perr != nil {
		return nil, perr
	}
	order, perr := orderSQL(p.Order)
	if perr != nil {
		return nil, perr
	}
	instance, perr := resolveInstance(cfg, p.Instance)
	if perr != nil {
		return nil, perr
	}
	count, err := exec.TableCount(instance, p.Database, p.Table, where, whereValues)
	if err != nil {
		return nil, classify(err)
	}
	offset := (page - 1) * pageSize
	result, err := exec.TableRows(instance, p.Database, p.Table, where, order, whereValues, offset, pageSize)
	if err != nil {
		return nil, classify(err)
	}
	result.Instance = instance.Name
	result.Database = p.Database
	result.Table = p.Table
	result.Count = count
	result.Page = page
	result.PageSize = pageSize
	if result.Columns == nil {
		result.Columns = []string{}
	}
	if result.Rows == nil {
		result.Rows = []json.RawMessage{}
	}
	result.RowCount = len(result.Rows)
	result.Truncated = int64(offset+result.RowCount) < count
	return encode(result)
}

// insertRow/updateRow/deleteRow 是**数据级**写入：system:admin + confirm=true。
// createIndex/dropIndex 是**DDL**：除 confirm=true 外还要求 confirm_text 手打首两个
// 关键字（"CREATE INDEX" / "DROP INDEX"），与 db-mysql.exec 的 writeguard 两级确认一致。

// callInsertRow 处理 db-mysql.insertRow。
func callInsertRow(raw json.RawMessage, cfg Config, exec Executor) (json.RawMessage, *pluginapi.Error) {
	if perr := requireAdmin(cfg); perr != nil {
		return nil, perr
	}
	var p insertRowParams
	if perr := decodeParams(raw, &p); perr != nil {
		return nil, perr
	}
	if !p.Confirm {
		return nil, invalid("insertRow 需要显式确认：请传 confirm=true")
	}
	if perr := validateTableRef(p.Database, p.Table, true); perr != nil {
		return nil, perr
	}
	if len(p.Values) == 0 {
		return nil, invalid("缺少 values：请显式给出每列的 kind/value")
	}
	if len(p.Columns) != len(p.Values) {
		return nil, invalid("columns 与 values 数量不一致，请逐列补齐后重试")
	}
	instance, perr := resolveInstance(cfg, p.Instance)
	if perr != nil {
		return nil, perr
	}
	if _, _, perr := insertSQL(p.Database, p.Table, p.Columns, p.Values); perr != nil {
		return nil, perr
	}
	affected, err := exec.InsertRow(instance, p.Database, p.Table, p.Columns, p.Values)
	if err != nil {
		return nil, classify(err)
	}
	return encode(TableMutationResult{Instance: instance.Name, Database: p.Database, Table: p.Table, Operation: "insert", Changed: affected > 0, Rows: affected})
}

// callUpdateRow 处理 db-mysql.updateRow：primary_key 精确定位。
func callUpdateRow(raw json.RawMessage, cfg Config, exec Executor) (json.RawMessage, *pluginapi.Error) {
	if perr := requireAdmin(cfg); perr != nil {
		return nil, perr
	}
	var p updateRowParams
	if perr := decodeParams(raw, &p); perr != nil {
		return nil, perr
	}
	if !p.Confirm {
		return nil, invalid("updateRow 需要显式确认：请传 confirm=true")
	}
	if perr := validateTableRef(p.Database, p.Table, true); perr != nil {
		return nil, perr
	}
	if perr := validatePrimaryKey(p.PrimaryKey); perr != nil {
		return nil, perr
	}
	if len(p.Values) == 0 || len(p.Columns) != len(p.Values) {
		return nil, invalid("updateRow 需要 columns/values 且数量一致，请逐列补齐后重试")
	}
	where, whereValues, perr := whereSQL(p.PrimaryKey)
	if perr != nil {
		return nil, perr
	}
	instance, perr := resolveInstance(cfg, p.Instance)
	if perr != nil {
		return nil, perr
	}
	if _, _, perr := updateSQL(p.Database, p.Table, p.Columns, p.Values, where, whereValues); perr != nil {
		return nil, perr
	}
	affected, err := exec.UpdateRow(instance, p.Database, p.Table, p.Columns, p.Values, where, whereValues)
	if err != nil {
		return nil, classify(err)
	}
	return encode(TableMutationResult{Instance: instance.Name, Database: p.Database, Table: p.Table, Operation: "update", Changed: affected > 0, Rows: affected})
}

// callDeleteRow 处理 db-mysql.deleteRow：必须提供 primary_key。
func callDeleteRow(raw json.RawMessage, cfg Config, exec Executor) (json.RawMessage, *pluginapi.Error) {
	if perr := requireAdmin(cfg); perr != nil {
		return nil, perr
	}
	var p deleteRowParams
	if perr := decodeParams(raw, &p); perr != nil {
		return nil, perr
	}
	if !p.Confirm {
		return nil, invalid("deleteRow 需要显式确认：请传 confirm=true")
	}
	if perr := validateTableRef(p.Database, p.Table, true); perr != nil {
		return nil, perr
	}
	if perr := validatePrimaryKey(p.PrimaryKey); perr != nil {
		return nil, perr
	}
	where, whereValues, perr := whereSQL(p.PrimaryKey)
	if perr != nil {
		return nil, perr
	}
	instance, perr := resolveInstance(cfg, p.Instance)
	if perr != nil {
		return nil, perr
	}
	affected, err := exec.DeleteRow(instance, p.Database, p.Table, where, whereValues)
	if err != nil {
		return nil, classify(err)
	}
	return encode(TableMutationResult{Instance: instance.Name, Database: p.Database, Table: p.Table, Operation: "delete", Changed: affected > 0, Rows: affected})
}

// callDescribeTable 处理 db-mysql.describeTable。
func callDescribeTable(raw json.RawMessage, cfg Config, exec Executor) (json.RawMessage, *pluginapi.Error) {
	var p describeTableParams
	if perr := decodeParams(raw, &p); perr != nil {
		return nil, perr
	}
	if perr := validateTableRef(p.Database, p.Table, false); perr != nil {
		return nil, perr
	}
	instance, perr := resolveInstance(cfg, p.Instance)
	if perr != nil {
		return nil, perr
	}
	schema, err := exec.DescribeTable(instance, p.Database, p.Table)
	if err != nil {
		return nil, classify(err)
	}
	schema.Instance = instance.Name
	return encode(schema)
}

// callIndexes 处理 db-mysql.indexes。
func callIndexes(raw json.RawMessage, cfg Config, exec Executor) (json.RawMessage, *pluginapi.Error) {
	var p indexesParams
	if perr := decodeParams(raw, &p); perr != nil {
		return nil, perr
	}
	if perr := validateTableRef(p.Database, p.Table, false); perr != nil {
		return nil, perr
	}
	instance, perr := resolveInstance(cfg, p.Instance)
	if perr != nil {
		return nil, perr
	}
	indexes, err := exec.Indexes(instance, p.Database, p.Table)
	if err != nil {
		return nil, classify(err)
	}
	if indexes == nil {
		indexes = []TableIndexSchema{}
	}
	return encode(TableIndexesResult{Instance: instance.Name, Database: p.Database, Table: p.Table, Indexes: indexes, Count: len(indexes)})
}

// callCreateIndex 处理 db-mysql.createIndex：DDL 级写，confirm + confirm_text 两级确认。
func callCreateIndex(raw json.RawMessage, cfg Config, exec Executor) (json.RawMessage, *pluginapi.Error) {
	if perr := requireAdmin(cfg); perr != nil {
		return nil, perr
	}
	var p createIndexParams
	if perr := decodeParams(raw, &p); perr != nil {
		return nil, perr
	}
	if perr := requireDDLConfirm(p.Confirm, p.ConfirmText, "CREATE INDEX"); perr != nil {
		return nil, perr
	}
	if perr := validateTableRef(p.Database, p.Table, true); perr != nil {
		return nil, perr
	}
	if err := ValidateTableName(p.Name); err != nil || len(p.Name) > MaxIndexNameLength {
		return nil, invalid("索引名非法：只允许字母数字下划线，长度 1-64，请改名后重试")
	}
	if len(p.Columns) == 0 || len(p.Columns) > MaxIndexColumns {
		return nil, invalid(fmt.Sprintf("columns 数量须在 [1,%d]", MaxIndexColumns))
	}
	for _, column := range p.Columns {
		if perr := validateColumnName(column.Column); perr != nil {
			return nil, perr
		}
	}
	instance, perr := resolveInstance(cfg, p.Instance)
	if perr != nil {
		return nil, perr
	}
	if err := exec.CreateIndex(instance, p.Database, p.Table, p.Name, p.Columns, p.Unique); err != nil {
		return nil, classify(err)
	}
	return encode(TableMutationResult{Instance: instance.Name, Database: p.Database, Table: p.Table, Operation: "create_index", Changed: true, Rows: 0})
}

// callDropIndex 处理 db-mysql.dropIndex：DDL 级写，confirm + confirm_text 两级确认。
func callDropIndex(raw json.RawMessage, cfg Config, exec Executor) (json.RawMessage, *pluginapi.Error) {
	if perr := requireAdmin(cfg); perr != nil {
		return nil, perr
	}
	var p dropIndexParams
	if perr := decodeParams(raw, &p); perr != nil {
		return nil, perr
	}
	if perr := requireDDLConfirm(p.Confirm, p.ConfirmText, "DROP INDEX"); perr != nil {
		return nil, perr
	}
	if perr := validateTableRef(p.Database, p.Table, true); perr != nil {
		return nil, perr
	}
	if err := ValidateTableName(p.Name); err != nil || len(p.Name) > MaxIndexNameLength {
		return nil, invalid("索引名非法：只允许字母数字下划线，长度 1-64，请改名后重试")
	}
	instance, perr := resolveInstance(cfg, p.Instance)
	if perr != nil {
		return nil, perr
	}
	if err := exec.DropIndex(instance, p.Database, p.Table, p.Name); err != nil {
		return nil, classify(err)
	}
	return encode(TableMutationResult{Instance: instance.Name, Database: p.Database, Table: p.Table, Operation: "drop_index", Changed: true, Rows: 0})
}

// requireDDLConfirm 是 DDL 级写操作的两级确认：confirm=true 之外，还必须手打
// 首两个关键字（与 db-mysql.exec 的 writeguard 两级确认语义一致，把不可回滚动作
// 从「点一下」抬到「想清楚再打一遍」）。
func requireDDLConfirm(confirm bool, confirmText, phrase string) *pluginapi.Error {
	if !confirm {
		return invalid("结构写操作需要显式确认：请传 confirm=true")
	}
	if strings.TrimSpace(confirmText) == "" {
		return invalid("危险语句需要手打确认短语：请把 confirm_text 设为 \"" + phrase + "\"")
	}
	if !strings.EqualFold(strings.TrimSpace(confirmText), phrase) {
		return invalid("confirm_text 与语句不匹配，应填 \"" + phrase + "\"")
	}
	return nil
}

// callExplain 处理 db-mysql.explain：只读前缀白名单 + 行数上限 + 可选 USE 库。
func callExplain(raw json.RawMessage, cfg Config, exec Executor) (json.RawMessage, *pluginapi.Error) {
	var p explainParams
	if perr := decodeParams(raw, &p); perr != nil {
		return nil, perr
	}
	if perr := validateExplainSQL(p.SQL); perr != nil {
		return nil, perr
	}
	if p.Database != "" {
		if perr := validateTableRef(p.Database, "explain_placeholder", false); perr != nil {
			return nil, perr
		}
	}
	instance, perr := resolveInstance(cfg, p.Instance)
	if perr != nil {
		return nil, perr
	}
	result, err := exec.Explain(instance, p.Database, p.SQL, maxQueryLimit)
	if err != nil {
		return nil, classify(err)
	}
	result.Instance = instance.Name
	result.Database = p.Database
	result.SQL = p.SQL
	if result.Columns == nil {
		result.Columns = []string{}
	}
	if result.Rows == nil {
		result.Rows = []json.RawMessage{}
	}
	result.RowCount = len(result.Rows)
	return encode(result)
}
