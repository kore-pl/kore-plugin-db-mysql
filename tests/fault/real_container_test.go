//go:build linux

// 真实容器停机用例（可选类）：启动真实 mysql:8 容器 → 确认端点可达 → docker stop →
// 走生产方法查询，断言返回可读连接错误且无结果体。
//
// docker daemon / 镜像 / 启动失败一律 skip 并打印原因与复现命令；stop 之后的断言是硬的
// ——「容器停掉但方法还报成功」会直接失败。
package fault

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pengtang1024/kore-plugin-db-mysql/internal/mysqlop"
	"github.com/pengtang1024/kore/pkg/pluginapi"
)

const (
	// realContainerImage 是本机需预置的镜像（不联网拉取）。
	realContainerImage = "mysql:8"

	// realContainerReadyBudget 是容器初始化（建系统表 + 首次启动）的上限。
	realContainerReadyBudget = 120 * time.Second

	// realContainerStopGrace 是 docker stop 的宽限秒数（mysqld 收 SIGTERM 正常关闭）。
	realContainerStopGrace = "10"
)

// TestRealContainerStopReadableFailure 真实容器停机：mysql:8 停止后，db-mysql.query
// 必须返回可读的 E_UPSTREAM（连接拒绝原文），且不得返回结果体。
func TestRealContainerStopReadableFailure(t *testing.T) {
	requireRealFault(t)
	docker := requireBin(t, "docker",
		"复现命令 `docker run -d --rm -p 127.0.0.1:13306:3306 -e MYSQL_ROOT_PASSWORD=<随机> mysql:8`")
	mysqlBin := requireBin(t, "mysql",
		"复现命令 `mysql --no-defaults -h 127.0.0.1 -P 13306 -u root -e 'SELECT 1'`")

	if out, err := exec.Command(docker, "info", "--format", "{{.ServerVersion}}").CombinedOutput(); err != nil {
		skipRealFault(t, fmt.Sprintf("不可用环境：docker daemon 不可用（%v；原文：%s）",
			err, lastLine(string(out))))
	}
	if out, err := exec.Command(docker, "image", "inspect", "--format", "{{.Id}}", realContainerImage).CombinedOutput(); err != nil {
		skipRealFault(t, fmt.Sprintf("不可用环境：本机无 %s 镜像（%v；原文：%s）；复现命令 `docker pull %s`",
			realContainerImage, err, lastLine(string(out)), realContainerImage))
	}

	name := fmt.Sprintf("kore-dbmysql-real-%d-%d", os.Getpid(), time.Now().UnixNano())
	password := randomSecret(t)
	port := freeTCPPort(t)
	t.Cleanup(func() { _ = exec.Command(docker, "rm", "-f", name).Run() })

	runArgs := []string{
		"run", "-d", "--rm", "--name", name,
		"-e", "MYSQL_ROOT_PASSWORD=" + password,
		"-e", "MYSQL_ROOT_HOST=%",
		"-p", fmt.Sprintf("127.0.0.1:%d:3306", port),
		realContainerImage,
	}
	if out, err := exec.Command(docker, runArgs...).CombinedOutput(); err != nil {
		skipRealFault(t, fmt.Sprintf("不可用环境：%s 容器启动失败（%v；原文：%s）",
			realContainerImage, err, lastLine(string(out))))
	}
	if err := waitContainerReady(docker, name, password, realContainerReadyBudget); err != nil {
		skipRealFault(t, fmt.Sprintf("不可用环境：%s 未在 %s 内就绪（%v）；复现命令 `docker logs %s`",
			realContainerImage, realContainerReadyBudget, err, name))
	}

	// 对照：容器在跑时端点确实接受 TCP（不是「一开始就连不上」的假故障）。
	requireEndpoint(t, port, true)

	if out, err := exec.Command(docker, "stop", "-t", realContainerStopGrace, name).CombinedOutput(); err != nil {
		t.Fatalf("docker stop %s 失败：%v（原文：%s）", name, err, lastLine(string(out)))
	}
	if running, err := containerRunning(docker, name); err != nil || running {
		t.Fatalf("docker stop 后容器仍在运行（running=%v，err=%v）", running, err)
	}
	requireEndpoint(t, port, false)

	cfg := mysqlop.Config{
		Bin:     mysqlBin,
		Timeout: 10 * time.Second,
		Instances: []mysqlop.InstanceConfig{
			{Name: "primary", Host: "127.0.0.1", Port: port, User: "root", Password: password},
		},
	}
	raw, perr := mysqlop.Call("db-mysql.query",
		json.RawMessage(`{"instance":"primary","sql":"SELECT 1"}`), cfg, nil)
	requireReadableFailure(t, callOutcome{raw: raw, perr: perr}, pluginapi.E_UPSTREAM, "Can't connect")
	if strings.Contains(perr.Message, "超时") {
		t.Fatalf("停机场景落到超时分支（连接拒绝应当立即失败）：%q", perr.Message)
	}
	t.Logf("真实容器停机证据：%s 容器 %s 已停、127.0.0.1:%d 拒绝 TCP；db-mysql.query 返回 %s（%q）；结果体为空",
		realContainerImage, name, port, perr.Code, perr.Message)
}

// waitContainerReady 轮询容器内的 mysqladmin ping，直到就绪或超时。
func waitContainerReady(docker, name, password string, budget time.Duration) error {
	deadline := time.Now().Add(budget)
	var last string
	for time.Now().Before(deadline) {
		if running, err := containerRunning(docker, name); err == nil && !running {
			return fmt.Errorf("容器已退出（State.Running=false）：%s", last)
		}
		out, err := exec.Command(docker, "exec", name, "mysqladmin",
			"ping", "-uroot", "-p"+password, "--silent").CombinedOutput()
		if err == nil {
			return nil
		}
		last = lastLine(string(out))
		time.Sleep(500 * time.Millisecond)
	}
	return fmt.Errorf("等待就绪超时；最后一次输出：%s", last)
}

// containerRunning 读取容器运行状态。
func containerRunning(docker, name string) (bool, error) {
	out, err := exec.Command(docker, "inspect", "--format", "{{.State.Running}}", name).Output()
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(string(out)) == "true", nil
}

// requireEndpoint 断言 127.0.0.1:port 是否接受 TCP 连接（停机前后各做一次对照）。
func requireEndpoint(t *testing.T, port int, want bool) {
	t.Helper()
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if want {
		if err != nil {
			t.Fatalf("容器运行中但 %s 不接受 TCP：%v", addr, err)
		}
		_ = conn.Close()
		return
	}
	if err == nil {
		_ = conn.Close()
		t.Fatalf("容器已停机但 %s 仍接受 TCP", addr)
	}
}

// freeTCPPort 取一个当前空闲的 127.0.0.1 端口给容器映射用。
func freeTCPPort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("申请空闲端口失败：%v", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatalf("释放探测端口失败：%v", err)
	}
	return port
}

// randomSecret 生成一次性随机口令：容器是临时件，口令不落盘、不进日志。
func randomSecret(t *testing.T) string {
	t.Helper()
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		t.Fatalf("生成随机口令失败：%v", err)
	}
	return hex.EncodeToString(buf)
}
