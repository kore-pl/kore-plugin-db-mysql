package mysqlop

import (
	"strconv"
	"strings"
	"sync"
)

// serverFlavor 是服务端方言：同一份 information_schema 查询在 MySQL 与 MariaDB 上
// 的列集合并**不相同**，必须按方言选列，否则整条查询 `ERROR 1054 Unknown column`。
//
// 已实证差异（本机复现，2026-12-01）：
//   - MySQL 8.4 `information_schema.STATISTICS` 有 `IS_VISIBLE`（8.0 起支持不可见索引）；
//     MariaDB 11.8 **没有**这一列（它有 `IGNORED`，语义不同：IGNORED 是「优化器忽略」，
//     不是「不可见」）。按 MySQL 写死会让 indexes / describeTable 在 MariaDB 上全错。
//   - `COLUMN_DEFAULT` 的文本形态不同：MariaDB 对字符串默认值保留单引号原文
//     （`DEFAULT '4'` → `'4'`、`DEFAULT ”` → `”`、`it's` → `'it”s'`），
//     MySQL 则直接回裸文本（`4`、空串、`it's`）。
//
// 方言判定只看 `VERSION()` 是否含 "MariaDB"（MariaDB 的版本串固定带该后缀，
// 如 `11.8.10-MariaDB-ubu2404`；MySQL 不含），不做版本号猜测。
type serverFlavor int

const (
	// flavorMySQL 是 Oracle/Percona MySQL。
	flavorMySQL serverFlavor = iota
	// flavorMariaDB 是 MariaDB。
	flavorMariaDB
)

// flavorCache 按实例端点缓存方言判定结果：版本不会在运行期变化，
// 缓存避免每次表操作都额外发一条 `SELECT VERSION()`。
type flavorCache struct {
	mu     sync.Mutex
	byDial map[string]serverFlavor
}

// serverFlavor 返回实例的方言；同端点只探测一次。
func (c *Client) serverFlavor(instance InstanceConfig) (serverFlavor, error) {
	key := instance.Host + ":" + strconv.Itoa(instance.Port) + "/" + instance.User
	c.flavorOnc.mu.Lock()
	if cached, ok := c.flavorOnc.byDial[key]; ok {
		c.flavorOnc.mu.Unlock()
		return cached, nil
	}
	c.flavorOnc.mu.Unlock()

	version, err := c.scalarString(instance, "SELECT VERSION()")
	if err != nil {
		return flavorMySQL, err
	}
	flavor := flavorMySQL
	if strings.Contains(strings.ToUpper(version), "MARIADB") {
		flavor = flavorMariaDB
	}
	c.flavorOnc.mu.Lock()
	c.flavorOnc.byDial[key] = flavor
	c.flavorOnc.mu.Unlock()
	return flavor, nil
}

// normalizeServerDefault 把服务端回的 COLUMN_DEFAULT 原文归一成「与方言无关的裸文本」。
//
// MariaDB 回 `'4'` / `”` / `'it”s'`，MySQL 回 `4` / 空串 / `it's`。统一去掉外层单引号
// 并把 `”` 还原成 `'`，让同一张表在两个服务端上 describeTable 输出一致。
// 只处理**整体被单引号包裹**的值：`b'101'`（位字面量）、`current_timestamp()`、
// 数字 `0` / `1.50` 都不以单引号开头，保持原样。
func normalizeServerDefault(flavor serverFlavor, text string, isNull bool) string {
	if isNull || flavor != flavorMariaDB {
		return text
	}
	if len(text) < 2 || text[0] != '\'' || text[len(text)-1] != '\'' {
		return text
	}
	return strings.ReplaceAll(text[1:len(text)-1], "''", "'")
}
