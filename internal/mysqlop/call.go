package mysqlop

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"syscall"

	"github.com/pengtang1024/kore/pkg/pluginapi"
)

// Call 执行一个 db-mysql 方法：先校验方法名与参数，再调用执行面并结构化结果。
// exec 为 nil 时使用基于本机 mysql 客户端的 Client。
func Call(method string, params json.RawMessage, cfg Config, exec Executor) (json.RawMessage, *pluginapi.Error) {
	verb, ok := businessVerb(method)
	if !ok {
		return nil, errNotFound(method)
	}
	if cfg.Err != nil {
		return nil, invalid("MySQL 实例配置非法: " + cfg.Err.Error())
	}
	if exec == nil {
		exec = NewClient(cfg)
	}
	switch verb {
	case "server.start", "server.stop", "server.restart", "server.reload",
		"server.enable", "server.disable":
		return callServerControl(params, cfg)
	case "server.logs":
		return callServerLogs(params, cfg)
	case "package.plan":
		return callPackagePlan(params, cfg)
	case "package.install":
		return callPackageInstall(params, cfg)
	case "package.upgrade":
		return callPackageUpgrade(params, cfg)
	case "package.uninstall":
		return callPackageUninstall(params, cfg)
	case "instances":
		return callInstances(params, cfg, exec)
	case "databases":
		return callDatabases(params, cfg, exec)
	case "query":
		return callQuery(params, cfg, exec)
	case "exec":
		return callExec(params, cfg, exec)
	case "status":
		return callStatus(params, cfg, exec)
	case "createDatabase":
		return callCreateDatabase(params, cfg, exec)
	case "dropDatabase":
		return callDropDatabase(params, cfg, exec)
	case "createUser":
		return callCreateUser(params, cfg, exec)
	case "changePassword":
		return callChangePassword(params, cfg, exec)
	case "dropUser":
		return callDropUser(params, cfg, exec)
	case "grant":
		return callGrant(params, cfg, exec)
	case "export":
		return callExport(params, cfg, exec)
	case "import":
		return callImport(params, cfg, exec)
	case "slowlog":
		return callSlowlog(params, cfg, exec)
	case "tables":
		return callTables(params, cfg, exec)
	case "tableRows":
		return callTableRows(params, cfg, exec)
	case "insertRow":
		return callInsertRow(params, cfg, exec)
	case "updateRow":
		return callUpdateRow(params, cfg, exec)
	case "deleteRow":
		return callDeleteRow(params, cfg, exec)
	case "describeTable":
		return callDescribeTable(params, cfg, exec)
	case "indexes":
		return callIndexes(params, cfg, exec)
	case "createIndex":
		return callCreateIndex(params, cfg, exec)
	case "dropIndex":
		return callDropIndex(params, cfg, exec)
	case "explain":
		return callExplain(params, cfg, exec)
	}
	return nil, errNotFound(method)
}

// methodPrefix 是方法名的插件域前缀：协议要求 `<plugin-id>.<action>`（PLUGIN-PROTOCOL §7.2）。
const methodPrefix = "db-mysql."

// businessVerb 把 db-mysql.<verb> 归一为动词名；域不是本插件 id 的一律拒绝（不再接受裸动词）。
func businessVerb(method string) (string, bool) {
	verb, ok := strings.CutPrefix(method, methodPrefix)
	if !ok {
		return "", false
	}
	switch verb {
	case "instances", "databases", "query", "exec", "status",
		"createDatabase", "dropDatabase", "createUser", "changePassword", "dropUser", "grant",
		"export", "import", "slowlog",
		"tables", "tableRows", "insertRow", "updateRow", "deleteRow",
		"describeTable", "indexes", "createIndex", "dropIndex", "explain",
		"server.start", "server.stop", "server.restart", "server.reload",
		"server.enable", "server.disable", "server.logs",
		"package.plan", "package.install", "package.upgrade", "package.uninstall":
		return verb, true
	}
	return "", false
}

// findInstance 按名字取实例配置；名字非法返回 E_INVALID，未配置返回 E_NOTFOUND。
func findInstance(cfg Config, name string) (InstanceConfig, *pluginapi.Error) {
	if name == "" {
		return InstanceConfig{}, invalid("缺少必填参数 instance，请填写实例名后重试")
	}
	if err := validateInstanceName(name); err != nil {
		return InstanceConfig{}, invalid(err.Error())
	}
	for _, instance := range cfg.Instances {
		if instance.Name == name {
			return instance, nil
		}
	}
	return InstanceConfig{}, &pluginapi.Error{
		Code:    pluginapi.E_NOTFOUND,
		Message: fmt.Sprintf("未配置实例 %q（已配置: %s）", name, configuredNames(cfg)),
	}
}

// configuredNames 返回已配置实例名摘要，用于 E_NOTFOUND 提示（不含主机/密码）。
func configuredNames(cfg Config) string {
	if len(cfg.Instances) == 0 {
		return "无"
	}
	names := make([]string, 0, len(cfg.Instances))
	for i, instance := range cfg.Instances {
		if i == 10 {
			names = append(names, "…")
			break
		}
		names = append(names, instance.Name)
	}
	return strings.Join(names, ", ")
}

// classify 把执行面错误映射为协议错误码：四类故障各有对应，其余走 OpError / E_UPSTREAM。
func classify(err error) *pluginapi.Error {
	var opErr *OpError
	if errors.As(err, &opErr) {
		return &pluginapi.Error{Code: opErr.Code, Message: opErr.Message}
	}
	var faultErr *FaultError
	if errors.As(err, &faultErr) {
		switch faultErr.Kind {
		case FaultKill:
			// 合成路径固定 SIGKILL：与真实 execError 共用 signalTerminationMessage，
			// 同一故障在合成/真实两条路径上文案一致（运维无需区分来源）。
			return upstream(signalTerminationMessage(int(syscall.SIGKILL), faultErr.Message))
		case FaultTimeout:
			return upstream("调用超时: " + faultErr.Message)
		case FaultDisk:
			// 与真实 ENOSPC（execError）共用 diskFullMessage：错误码统一 E_INTERNAL，
			// 文案统一「磁盘空间不足」+ 可操作提示。
			return internalErr(diskFullMessage(faultErr.Message))
		case FaultCgroup:
			return unsupported("cgroup 限额触发: " + faultErr.Message)
		}
	}
	return internalErr("执行面失败: " + err.Error())
}

func invalid(msg string) *pluginapi.Error {
	return &pluginapi.Error{Code: pluginapi.E_INVALID, Message: msg}
}

func errNotFound(method string) *pluginapi.Error {
	return &pluginapi.Error{Code: pluginapi.E_NOTFOUND, Message: "未知方法: " + method}
}

func upstream(msg string) *pluginapi.Error {
	return &pluginapi.Error{Code: pluginapi.E_UPSTREAM, Message: msg}
}

func internalErr(msg string) *pluginapi.Error {
	return &pluginapi.Error{Code: pluginapi.E_INTERNAL, Message: msg}
}

func unsupported(msg string) *pluginapi.Error {
	return &pluginapi.Error{Code: pluginapi.E_UNSUPPORTED, Message: msg}
}

// decodeParams 校验 params 是 JSON 对象并反序列化到目标形状。
func decodeParams(raw json.RawMessage, target any) *pluginapi.Error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return invalid("缺少必填参数对象，请补充参数后重试")
	}
	if trimmed[0] != '{' {
		return invalid("params 必须是 JSON 对象，请改为对象后重试")
	}
	if err := json.Unmarshal(trimmed, target); err != nil {
		return invalid("params 解析失败，请检查参数格式后重试: " + err.Error())
	}
	return nil
}

// encode 把结果编码为 json.RawMessage；序列化失败归 E_INTERNAL。
func encode(v any) (json.RawMessage, *pluginapi.Error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, internalErr("序列化结果失败: " + err.Error())
	}
	return data, nil
}
