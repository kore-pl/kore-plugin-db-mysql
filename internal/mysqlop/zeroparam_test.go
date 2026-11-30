package mysqlop

import (
	"encoding/json"
	"testing"

	"github.com/pengtang1024/kore/pkg/pluginapi"
)

// TestCreateDatabaseZeroParamUsesFakeExecutor 是 G-33 规则 A1（写操作零参数不得返回
// E_INVALID）的 in-process 回归证明。
//
// 覆盖的写方法：db-mysql.createDatabase（info.json 声明为 system:admin，
// callCreateDatabase → exec.CreateDatabase）。本插件没有「完全零参数」的写方法：
// 建库/删库/建用户/改密/授权都必须显式给出目标对象（name / user / database），
// 猜一个目标会让数据库写到用户没指定的地方，属 UX 事故；所以严格按「最小不可约参数
// + 零值可选项」取证：只传 name，instance / charset / collation 留空（分别由
// resolveInstance 选唯一实例、callCreateDatabase 填 utf8mb4 默认值）。
//
// 为什么不用 db-mysql.exec {} 做 A1：exec 的 SQL 是「执行什么写动作」本身，空 SQL
// 返回 E_INVALID「sql 不得为空」是正确且带行动指引的校验，强行让它成功等于放任
// 替用户猜测并执行写 SQL；这与「不猜目标」是同一条纪律。
//
// 全程 in-process、fake 级替身：直接调本包的 Call()，注入本仓已有的 fakeExecutor，
// 不执行任何 mysql 命令、不联网、不需要 root、不碰宿主系统状态（G-29）。断言：
//   - 结果不是 E_INVALID（A1 要消灭的失效模式：用户按默认动作点一下就被判参数非法）；
//   - 执行面真被走到（fake 收到一次 CreateDatabase），不是被参数校验挡回的假成功；
//   - charset / collation 的默认值确实在执行面生效，证明零值可选项不是空口声明。
func TestCreateDatabaseZeroParamUsesFakeExecutor(t *testing.T) {
	fake := &fakeExecutor{created: true}
	// Admin=true：info.json 已声明 system:admin，能力门控放行；唯一实例由 cfg 提供，
	// 所以 instance 为零值时 resolveInstance 能确定性选中，不需要用户猜实例名。
	cfg := callTestConfig()
	cfg.Admin = true

	// 最小不可约参数：只有库名；其余字段全部取 JSON/Go 零值。
	result, perr := Call("db-mysql.createDatabase", json.RawMessage(`{"name":"a1_zero_param"}`), cfg, fake)
	if perr != nil {
		if perr.Code == pluginapi.E_INVALID {
			t.Fatalf("写操作零可选参数返回 E_INVALID（A1 违规）: %s %s", perr.Code, perr.Message)
		}
		t.Fatalf("零参数写返回不允许的错误: %s %s", perr.Code, perr.Message)
	}

	var created CreateDatabaseResult
	if err := json.Unmarshal(result, &created); err != nil {
		t.Fatalf("解析零参数写结果失败: %v (%s)", err, result)
	}
	if !created.Created || created.Name != "a1_zero_param" {
		t.Fatalf("零参数写结果异常: %+v", created)
	}

	// 证明真的走到执行面（不是参数校验阶段的假成功）：fake 恰好收到一次调用，
	// 且零值可选项在方法层被规范化为默认值，实例确定性地解析为唯一实例。
	if fake.adminCalls != 1 {
		t.Fatalf("fake 执行面收到 %d 次管理写调用，期望 1 次", fake.adminCalls)
	}
	if fake.lastDatabase != "a1_zero_param" || fake.lastCharset != "utf8mb4" ||
		fake.lastCollation != "utf8mb4_unicode_ci" {
		t.Fatalf("fake 收到的建库参数异常: name=%q charset=%q collation=%q，期望 name=a1_zero_param charset=utf8mb4 collation=utf8mb4_unicode_ci",
			fake.lastDatabase, fake.lastCharset, fake.lastCollation)
	}
	// adminCalls==1 同时证明 resolveInstance 已确定性选中唯一实例
	// （若解析失败会在触达执行面前就返回，不会记到这次调用）。
}
