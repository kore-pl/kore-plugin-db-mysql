package mysqlop

import (
	"context"
	"errors"
	"fmt"
	"syscall"
	"time"

	"github.com/pengtang1024/kore/pkg/pluginapi"
)

// OpError 是执行面带协议错误码的错误，classify 优先用它，避免错误信息二次加工时丢码。
type OpError struct {
	Code    string
	Message string
	// cause 是被包装的底层错误（如 *os.PathError{Op:"fork/exec"}、*exec.ExitError、
	// context.DeadlineExceeded）。它不参与 Error() 与任何响应：Message 面向运维，
	// cause 只用于**结构化归因**——探测路径要据此判断「实例不可达」还是「宿主进程
	// 创建失败」，不能靠匹配自己写的中文文案。nil 表示没有底层错误。
	cause error
}

// Error 实现 error 接口。
func (e *OpError) Error() string { return e.Code + ": " + e.Message }

// Unwrap 暴露底层错误：errors.As 可继续向下匹配 *os.PathError / *exec.ExitError，
// 探测路径的归因判定依赖它（语义只加不改：OpError 自身的 Code/Message 不变）。
func (e *OpError) Unwrap() error { return e.cause }

// opErrorf 构造带协议错误码的执行面错误。
func opErrorf(code, format string, args ...any) *OpError {
	return &OpError{Code: code, Message: fmt.Sprintf(format, args...)}
}

// timeoutError 统一超时错误文案（含实际生效超时）。
//
// cause 固定为 context.DeadlineExceeded：调用方据此可结构化判定「按超时归因」，
// 不必匹配「操作超时」这段文案。
func timeoutError(d time.Duration) *OpError {
	op := opErrorf(pluginapi.E_UPSTREAM, "操作超时（%s），已终止 mysql 客户端", d)
	op.cause = context.DeadlineExceeded
	return op
}

// emptyStderrText 是 stderr 无任何可展示内容时的占位文案（0.5.x 起的对外文案，保持不变）。
const emptyStderrText = "mysql 客户端无错误输出"

// diskFullHint 是磁盘满（ENOSPC）的统一可操作提示。
//
// 为什么把两处磁盘都列出来：ENOSPC 既可能落在插件的导出目标分区（客户端写 stdout 失败），
// 也可能来自 MySQL 服务端数据目录（服务端把 errno 28 原样回给客户端，例如
// 「ERROR 3 (HY000): Error writing file ... (Errcode: 28)」）。只提示其中一处会让运维
// 查错机器；同时给可执行的迁徙项（KORE_DB_EXPORT_DIR），才叫可操作提示。
const diskFullHint = "请清理磁盘空间后重试（检查导出目标分区 KORE_DB_EXPORT_DIR 与 MySQL 数据目录所在分区）"

// signalTerminationMessage 生成「进程被信号 N 终止」统一文案。
//
// 真实路径（execError）的 N 来自子进程 WaitStatus；合成路径（classify 的 FaultKill）
// 固定 SIGKILL=9。两条路径共用本函数 = 同一故障同一文案，测试断言只需维护一份。
func signalTerminationMessage(signal int, detail string) string {
	message := fmt.Sprintf("进程被信号 %d 终止（signal: %s）", signal, syscall.Signal(signal).String())
	if detail != "" {
		message += "：" + detail
	}
	return message
}

// diskFullMessage 生成磁盘满统一文案：错误码由调用方给（统一 E_INTERNAL），
// 文案统一为「磁盘空间不足（ENOSPC）」+ 详情 + 可操作提示。
func diskFullMessage(detail string) string {
	message := "磁盘空间不足（ENOSPC）"
	if detail != "" {
		message += "：" + detail
	}
	return message + "；" + diskFullHint
}

// errorText 把执行面错误压成可放进 per-instance error 字段的文本（不含密码）。
func errorText(err error) string {
	var op *OpError
	if errors.As(err, &op) {
		return op.Message
	}
	return err.Error()
}
