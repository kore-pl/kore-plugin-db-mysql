package mysqlop

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pengtang1024/kore/pkg/pluginapi"
)

// writeFakeSystemctl 生成一个按状态文件回读的假 systemctl。
//
// 只覆盖 is-active / is-enabled / list-unit-files 三个只读子命令；真实写动作
// 由 fakeRootAction 模拟，不会执行外部命令。
func writeFakeSystemctl(t *testing.T, dir string) string {
	t.Helper()
	script := `#!/bin/sh
case "$1" in
is-active) cat "` + dir + `/active" ;;
is-enabled) cat "` + dir + `/enabled" ;;
list-unit-files) cat "` + dir + `/units" ;;
*) exit 0 ;;
esac
`
	path := filepath.Join(dir, "systemctl")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("写假 systemctl: %v", err)
	}
	return path
}

// setState 写入回读状态文件。
func setState(t *testing.T, dir, name, value string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(value+"\n"), 0o644); err != nil {
		t.Fatalf("写状态 %s: %v", name, err)
	}
}

// serverTestConfig 构造只含一个显式 unit 实例的配置。
func serverTestConfig(bin, unit string, rootAction RootActionFunc) Config {
	return Config{
		Instances:      []InstanceConfig{{Name: "default", SystemdUnit: unit}},
		SystemctlBin:   bin,
		UnitCandidates: []string{"mysql", "mariadb", "mysqld"},
		RootAction:     rootAction,
	}
}

func TestCallServerControlMapsActions(t *testing.T) {
	cases := []struct {
		action   string
		wantID   string
		readBack string
	}{
		{ServerActionStart, "systemctl-start", "active"},
		{ServerActionStop, "systemctl-stop", "inactive"},
		{ServerActionRestart, "systemctl-restart", "active"},
		{ServerActionReload, "systemctl-reload", "active"},
		{ServerActionEnable, "systemctl-enable", "enabled"},
		{ServerActionDisable, "systemctl-disable", "disabled"},
	}
	for _, tc := range cases {
		t.Run(tc.action, func(t *testing.T) {
			dir := t.TempDir()
			bin := writeFakeSystemctl(t, dir)
			setState(t, dir, "active", "inactive")
			setState(t, dir, "enabled", "disabled")
			var gotID string
			var gotArgs []string
			fake := func(id string, args []string) ([]byte, int, error) {
				gotID = id
				gotArgs = append([]string(nil), args...)
				switch id {
				case "systemctl-start", "systemctl-restart", "systemctl-reload":
					setState(t, dir, "active", "active")
				case "systemctl-stop":
					setState(t, dir, "active", "inactive")
				case "systemctl-enable":
					setState(t, dir, "enabled", "enabled")
				case "systemctl-disable":
					setState(t, dir, "enabled", "disabled")
				}
				return []byte("ok"), 0, nil
			}
			cfg := serverTestConfig(bin, "mysql", fake)
			raw, perr := callServerControl(json.RawMessage(`{"instance":"default","action":"`+tc.action+`"}`), cfg)
			if perr != nil {
				t.Fatalf("callServerControl(%s): %v", tc.action, perr)
			}
			if gotID != tc.wantID {
				t.Fatalf("action id = %q, want %q", gotID, tc.wantID)
			}
			if len(gotArgs) != 1 || gotArgs[0] != "mysql" {
				t.Fatalf("args = %v, want [mysql]", gotArgs)
			}
			var result ServerControlResult
			if err := json.Unmarshal(raw, &result); err != nil {
				t.Fatalf("解析结果: %v", err)
			}
			if !result.Executed || !result.Verified {
				t.Fatalf("结果 = %+v, want executed+verified", result)
			}
			if result.Unit != "mysql" || result.ReadBack != tc.readBack {
				t.Fatalf("回读 = %+v, want unit=mysql read_back=%s", result, tc.readBack)
			}
		})
	}
}

func TestCallServerControlNoChannel(t *testing.T) {
	cfg := serverTestConfig("systemctl", "mysql", nil)
	_, perr := callServerControl(json.RawMessage(`{"instance":"default","action":"start"}`), cfg)
	if perr == nil || perr.Code != pluginapi.E_NEED_ROOT {
		t.Fatalf("perr = %v, want E_NEED_ROOT", perr)
	}
}

func TestCallServerControlReadBackMismatch(t *testing.T) {
	dir := t.TempDir()
	bin := writeFakeSystemctl(t, dir)
	setState(t, dir, "active", "inactive")
	fake := func(id string, args []string) ([]byte, int, error) {
		return []byte("ok"), 0, nil // 假装成功，但不改状态
	}
	cfg := serverTestConfig(bin, "mysql", fake)
	_, perr := callServerControl(json.RawMessage(`{"instance":"default","action":"start"}`), cfg)
	if perr == nil || perr.Code != pluginapi.E_UPSTREAM {
		t.Fatalf("perr = %v, want E_UPSTREAM（回读不符）", perr)
	}
}

func TestCallServerControlChannelError(t *testing.T) {
	dir := t.TempDir()
	bin := writeFakeSystemctl(t, dir)
	setState(t, dir, "active", "inactive")
	fake := func(id string, args []string) ([]byte, int, error) {
		return nil, -1, &ChannelError{Code: pluginapi.E_NEED_ROOT, Message: "内核未以 root 运行"}
	}
	cfg := serverTestConfig(bin, "mysql", fake)
	_, perr := callServerControl(json.RawMessage(`{"instance":"default","action":"start"}`), cfg)
	if perr == nil || perr.Code != pluginapi.E_NEED_ROOT {
		t.Fatalf("perr = %v, want E_NEED_ROOT", perr)
	}
}

func TestResolveUnitByCandidates(t *testing.T) {
	dir := t.TempDir()
	bin := writeFakeSystemctl(t, dir)
	setState(t, dir, "units", "mariadb.service enabled")
	cfg := Config{
		Instances:      []InstanceConfig{{Name: "default"}},
		SystemctlBin:   bin,
		UnitCandidates: []string{"mysql", "mariadb", "mysqld"},
	}
	unit, perr := resolveUnit(cfg, cfg.Instances[0])
	if perr != nil {
		t.Fatalf("resolveUnit: %v", perr)
	}
	if unit != "mariadb" {
		t.Fatalf("unit = %q, want mariadb", unit)
	}
}

func TestValidateUnitRejectsReserved(t *testing.T) {
	for _, unit := range []string{"sshd", "ssh", "kore-agent", "systemd-journald", "network"} {
		if _, perr := validateUnit(unit); perr == nil {
			t.Fatalf("validateUnit(%q) 应拒绝", unit)
		}
	}
	if unit, perr := validateUnit("mysql.service"); perr != nil || unit != "mysql" {
		t.Fatalf("validateUnit(mysql.service) = %q, %v", unit, perr)
	}
}

func TestCallServerLogs(t *testing.T) {
	dir := t.TempDir()
	journal := filepath.Join(dir, "journalctl")
	if err := os.WriteFile(journal, []byte("#!/bin/sh\necho '2026-12-04 hello mysql log'\n"), 0o755); err != nil {
		t.Fatalf("写假 journalctl: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	cfg := serverTestConfig("systemctl", "mysql", nil)
	raw, perr := callServerLogs(json.RawMessage(`{"instance":"default","lines":50}`), cfg)
	if perr != nil {
		t.Fatalf("callServerLogs: %v", perr)
	}
	var result ServerLogsResult
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatalf("解析结果: %v", err)
	}
	if result.Unit != "mysql" || result.Lines != 50 || !strings.Contains(result.Content, "hello mysql log") {
		t.Fatalf("result = %+v", result)
	}
}

func TestCallRoutesServerMethods(t *testing.T) {
	dir := t.TempDir()
	bin := writeFakeSystemctl(t, dir)
	setState(t, dir, "active", "inactive")
	called := ""
	fake := func(id string, args []string) ([]byte, int, error) {
		called = id
		setState(t, dir, "active", "active")
		return []byte("ok"), 0, nil
	}
	cfg := serverTestConfig(bin, "mysql", fake)
	if _, perr := Call("db-mysql.server.start",
		json.RawMessage(`{"instance":"default","action":"start"}`), cfg, nil); perr != nil {
		t.Fatalf("Call: %v", perr)
	}
	if called != "systemctl-start" {
		t.Fatalf("called = %q, want systemctl-start", called)
	}
}
