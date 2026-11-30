package fault

import (
	"testing"

	"github.com/pengtang1024/kore-plugin-db-mysql/internal/mysqlop"
)

// TestDiskFullFault 注入磁盘满，断言四方法符合 diskContract：
// E_INTERNAL +「磁盘空间不足（ENOSPC）」+ 可操作提示——与真实内核 ENOSPC 同一契约。
func TestDiskFullFault(t *testing.T) {
	assertFault(t, mysqlop.FaultDisk, diskContract)
}
