# Changelog

## [0.10.1] - 2026-12-24

- 抬 `requires_kore` 上界至 `<0.3.0`，兼容内核 0.2.0；按 RELEASE.md §1 因 `info.json` 改变 dist sha 做 patch bump

## 0.10.0 (2026-12-04)

- feat(卸载): 新增 `package.uninstall`——经内核 root-action 执行包管理器 remove，
  **保留数据目录**；执行后回读，仍已安装即 `E_UPSTREAM`，不把「命令退出 0」当生效。
- feat(安装回滚): 安装动作要求目标未安装，并声明 `writes_host` + `purge_kind=package.remove`，
  使账本回滚能真正撤销本次安装而不是误删原有软件。
- chore: 版本 bump 0.9.0 → 0.10.0；`info.json` / `manifest.json` 同步，新增 2 条 remove root_actions。
- test: 覆盖卸载成功、未安装时拒绝、已安装再安装被拒绝三条路径。

## 0.9.0 (2026-12-04)

- feat(包管理): 新增 `package.plan`（只读）/ `package.install` / `package.upgrade` 三个方法。
- feat(执行面): 经内核 root-action 调用 apt-get 或 dnf 的 update + install/only-upgrade；
  包名限定受控闭集，执行后回读 dpkg/rpm 版本——版本未变化不伪造成功。
- chore: 版本 bump 0.8.0 → 0.9.0；`info.json` / `manifest.json` 同步，新增 6 条 root_actions；
  root-action 客户端超时提高到 330s，覆盖最长安装动作。
- test: fault 测试的 systemd scope 收进 `kore-test.slice`，避免 OOM 污染系统日志。

## 0.8.0 (2026-12-04)

**生命周期面补齐（对标校正）**，`0.7.1 → 0.8.0`（feat = minor）。

- feat(实例生命周期): 新增 `server.start` / `stop` / `restart` / `reload` / `enable` / `disable`。低权插件经内核 root-action 通道执行 `systemctl <verb> <unit>`，unit 由实例的 `service` 字段或 `KORE_MYSQL_SERVICE` 指定，未指定时按 `mysql`/`mariadb`/`mysqld` 候选探测；受保护单元（`ssh*`/`kore*`/`systemd-*` 等）在插件侧与内核形状层双重拒绝
- feat(回读校验): 每个启停动作后回读 `systemctl is-active` / `is-enabled`，期望状态不符即 `E_UPSTREAM`，不把「命令退出 0」当作已生效
- feat(日志排查): 新增 `server.logs`（`journalctl -u <unit> -n <lines>`，只读 `system:read`，条数上限 1000）
- chore(定位校正): 数据内容方法（`query`/`tables`/行编辑/`explain` 等）**保留**但明确为次级数据工作台，不参与软件生命周期对标；插件核心对象改为 MySQL/MariaDB 软件与实例
- chore: 版本 `0.7.1 → 0.8.0`，`info.json` / `manifest.json` 同步；`requires_kore` 提升到 `>=0.1.15 <0.2.0`（systemctl Tail 形状），新增 6 条 `systemctl-*` root_actions

## 0.7.1 (2026-12-01)

**真机执行面审计修复**，`0.7.0 → 0.7.1`（fix = patch）。0.7.0 的 12 步 E2E 只走正常路径，本次以 `docker mysql:8`（8.4.13）与 `docker mariadb:11`（11.8.10）双服务端实测全链路，发现并修复 8 处真机缺陷；**0.7.0 的 dist 已作废**（同 id@version 只保留一个 sha，见下方 dist 记录）。

- fix(describeTable P0): `information_schema.COLUMNS.COLUMN_DEFAULT` 是表达式原文而非带引号字符串——`INT DEFAULT 0` 输出裸 `0`（JSON number）、`DECIMAL DEFAULT 1.50` 输出 `1.50`、`VARCHAR DEFAULT '1234'` 也输出 `1234`。旧实现直接解到 `string`，于是**任何带数字默认值的表**都让 `describeTable` 整体 `E_INTERNAL: cannot unmarshal number into ... COLUMN_DEFAULT of type string`。新增 `nullableText` 同时接受 null/string/number/bool 并保留原始字面量（`1.50` 不退化成 `1.5`、大整数不掉精度）
- fix(describeTable P2): `DEFAULT NULL`（无默认值）与 `DEFAULT ''`（空串默认值）在旧输出里都是 `default_value:""`，无法区分 → 新增 `default_is_null` 显式布尔字段
- fix(tableRows P0): `mysql --batch` 对**零行结果不输出表头**（真机复现：`SELECT id,note FROM n WHERE id=999` 的 stdout 完全为空），旧实现把 `columns` 交成空数组 → 现在从 `information_schema` 已读出的列清单回填，零行也返回完整列清单
- fix(tableRows P1): 列清单查询旧用 `maxQueryLimit=1000`，超过 1000 列的表被**静默截断**（真机 1010 列表：describeTable 只回 1000 列、tableRows 直接 `columns=[]` 却报成功）→ 上限改为 `MaxTableColumns=1024` 且读满即报错，绝不交半张表
- fix(tableRows P1): `where` 里 `kind=null` 被拼成 `col = NULL`，SQL 三值逻辑下恒不成立——真机 `SELECT COUNT(*) FROM n WHERE note = NULL` = **0**，查空值记录静默返回空集 → `=` / `!=` 分别翻译成 `IS NULL` / `IS NOT NULL`；其余比较操作符配 null 显式 `E_INVALID`
- fix(describeTable P2): 复合外键 `FOREIGN KEY (\`a\`, \`b\`)` 只 Trim 首尾反引号，输出 `a`, `b` 残留反引号 → 按逗号切分逐列剥离，输出 `a,b`
- fix(indexes/describeTable P0，MariaDB): 本插件自称「MySQL/MariaDB 管理插件」，但索引查询写死 MySQL 8 才有的 `information_schema.STATISTICS.IS_VISIBLE`，MariaDB 11.8 **没有该列** → 两个方法全部 `ERROR 1054 Unknown column 'IS_VISIBLE'`。新增方言识别（`VERSION()` 是否含 MariaDB，按端点缓存），MariaDB 用常量 `'YES' AS IS_VISIBLE` 占位保持结果结构；同时归一 `COLUMN_DEFAULT` 方言差异（MariaDB 字符串默认值回 `'4'` / `''` / `'it''s'`，MySQL 回裸文本）
- fix(导出验证): 审计 E2E 覆盖导出链路，确认 `export` 结果字段是 `size_bytes`（测试解析口径修正，实现无变更）
- test(真机双服务端): 新增 `tests/e2e/tableops_audit_e2e_test.go` 的 `TestTableOpsRealAuditE2E`，10 个审计点逐条断言真实返回值（数字默认值/标度保真、`default_is_null`、复合外键、`IS NULL` 命中行数、零行列清单、索引建在正确库且另一库看不到、affected 真值/`no-match` 0 行、explain 真命中刚建的索引、`DATETIME(6)` 微秒保真、导出文件非空且含目标表）。**MySQL 8.4.13 与 MariaDB 11.8.10 两端均 exit 0**，原 `TestTableOpsE2E` 12 步断言未改动
- test(常驻回归): `internal/mysqlop/tableops_test.go` 新增 `TestColumnDefaultAcceptsNumericLiteral` / `TestWhereNullUsesIsNullPredicate` / `TestCompositeForeignKeyColumnsHaveNoBackticks`；新增 `internal/mysqlop/flavor_test.go` 覆盖方言选列、默认值引号归一、版本判定。**未放宽任何既有断言**
- chore: 版本 `0.7.0 → 0.7.1`（真机 bug 修复 = patch），`info.json` / `manifest.json` 同步；`make dist` 连跑两次 sha256 一致，旧 0.7.0 包作废

## 0.7.0 (2026-12-01)

**新增表 / 行 / 索引 / EXPLAIN 方法面（10 个方法）**，`0.6.2 → 0.7.0`（feat = minor）。

- feat(只读 `system:read`): `db-mysql.tables` / `tableRows` / `describeTable` / `indexes` / `explain` 五个只读方法。`tableRows` 先读 `information_schema.COLUMNS` 取显式列清单（**禁 `SELECT *`**），`count` 由独立 `COUNT(*)` 得出、不受分页影响；`describeTable` 把 `information_schema` + `SHOW CREATE TABLE` 解析成显式结构（列 / 索引 / 主键 / 外键 / `create_sql`），对外 schema 不使用 `any`/`object`
- feat(写入 `system:admin`): `db-mysql.insertRow` / `updateRow` / `deleteRow` / `createIndex` / `dropIndex`。行写入用 `values:[{kind,value}]` 显式类型值（`null/string/number/bool`），`kind=null` 落 SQL `NULL` 字面量、不产生绑定项；`kind=number` 只接受十进制字面量（`1 OR 1=1` → `E_INVALID`）
- feat(两级确认): 行写要 `confirm=true` + `primary_key[]` 精确定位（≤8 列，**拒绝 `LIKE`/`null`**，杜绝「按模糊条件批量删」）；索引 DDL 与 `db-mysql.exec` 的 `writeguard` 对齐，`confirm=true` 之外还要 `confirm_text` 手打 `CREATE INDEX` / `DROP INDEX`
- feat(分页上限): `tableRows` 的 `page_size` 缺省 50、**上限 200**，`0` 取缺省、越界一律 `E_INVALID`；`page` 同理 `≥1`
- sec(标识符白名单): 库名 / 表名 / 列名 / 索引名只允许 `[a-zA-Z0-9_]`（长度按需 ≤64、索引列 ≤16），通过后再反引号包裹；引号、反引号、分号、空白一律 `E_INVALID`
- sec(全参数化): DML 模板只含 `?` 占位符，绑定值在单点 `renderBoundStatement` 按服务端 `sql_mode` 转义后经 **stdin** 下发；用户值不进 argv、不进模板
- sec(系统库禁写): `mysql` / `information_schema` / `performance_schema` / `sys` 的写操作在任何 confirm 下都是 `E_UNAUTHORIZED`；**只读不受限**（巡检与只读审计仍可用），该边界由 `TestSystemDatabaseReadAllowed` 双向守住
- fix(收口审计，吸收 task-193 遗留未提交实现后就地修复 4 处缺陷):
  - `tables` 复用 `validateTableRef(database, table)` 导致被**强制要求 `table` 参数**（正常调用直接 `E_INVALID: 表名不得为空`）→ 改为只校验库名
  - `insertRow`/`updateRow` 把 `[]TableRowValue` 先压成 `[]string` 再在执行面还原成全部 `string`，**丢掉 `kind=null`** → 列数与值数错位、NULL 语义丢失（`E_INVALID: columns 与 values 数量不一致`）→ `Executor.InsertRow/UpdateRow` 改为直接接收 `[]TableRowValue`
  - `Explain` 对任何语句**无条件拼 `EXPLAIN ` 前缀**，`explain("SHOW TABLES")` → `EXPLAIN SHOW TABLES`、`explain("EXPLAIN SELECT ...")` → `EXPLAIN EXPLAIN ...`，两条都是语法错 → 新增 `explainStatement`：只有 `SELECT` 加前缀，`SHOW`/`EXPLAIN`/`DESCRIBE` 原样透传
  - 索引 DDL 只校验 `confirm=true`，与 `db-mysql.exec` 的两级确认口径不一致 → 补 `confirm_text`
  - **`tableRows` 的 `LIMIT/OFFSET` 被当字符串绑定**：`LIMIT ? OFFSET ?` 经 `renderBoundStatement` 落成 `LIMIT '1' OFFSET '0'` → MySQL `ERROR 1064`，分页查询**全量失败** → `LIMIT/OFFSET` 改以整数字面量写入模板（值来自调用层已做范围的 `int`，不存在注入面；WHERE 数据值仍全走 `?` 绑定）
  - **`describeTable` 的 `create_sql` 被截断**：`SHOW CREATE TABLE` 用 `--raw` 执行，多行值的换行原样输出 → 被 TSV 按行拆开，`create_sql` 只剩首行（`CREATE TABLE \`demo\` (`）→ 改用默认转义模式（`raw=false`），换行落成 `\n` 由 `parseTSV` 还原，`create_sql` 恢复完整 DDL
  - **E2E 用例本身跑不通**（前一位 owner 从未真跑）：`db-mysql.exec` 缺 `instance` 参数、清理用 `dropDatabase` 却传 `database` 而非 `name`、`dropDatabase` 缺 `confirm=true` → 全部修正，真实 E2E 12 步现在端到端通过
- test(全方法面): `tests/fault` 的方法表由 13 个扩到 **23 个**（新增 10 个方法），四类故障注入 × 23 方法 = **92 个子测试**；`tests/boundary` 新增 `TestBoundaryTableOpsReject`（24 个子用例：非法库/表/列/索引名、`where.op` 注入、number 表达式值、`page_size=201` / `page=-1`、四个系统库禁写、缺 `confirm`/`confirm_text`、缺 `primary_key` / `LIKE` / `null` 主键、EXPLAIN 写语句与多语句）与 `TestSystemDatabaseReadAllowed`（5 个只读方法对系统库必须放行）；`TestPermissionCapabilityGate` 由 8 个扩到 **13 个**（补 5 个新写方法）
- test(回归固化): `internal/mysqlop/tableops_test.go` 新增 `TestTablesListNeedsNoTable` / `TestInsertRowNullValueIsPreserved` / `TestExplainStatementPrefixOnlyForSelect` / `TestIndexDDLRequiresTwoLevelConfirm` / `TestTableRowsLimitOffsetAsIntegerLiteral` 五条常驻用例，把上面 6 处实现缺陷逐一钉死（**未放宽任何既有断言**）
- test(真实 E2E): `docker mysql:8`（MySQL 8.4.13）上 `KORE_DBM_E2E=1 go test -run TestTableOpsE2E ./tests/e2e/` **exit 0**，12 步闭环：建库 → `exec(CREATE TABLE)` → `tables` → `insertRow`（含 `NULL`）→ `tableRows`（`count=2` / `page_size=1` / `truncated=true` / 排序正确）→ `updateRow` → `createIndex` → `indexes` → `describeTable`（3 列 / 主键 / 完整 `create_sql`）→ `explain`（命中 PRIMARY）→ `dropIndex` → `deleteRow`
- docs: README 补「表 / 行 / 索引 / EXPLAIN（0.7.0）」一节——只读/写入两张方法表 + 标识符白名单、全参数化、禁 `SELECT *`、系统库禁写、分页上限、`primary_key` 定位、EXPLAIN 前缀七条行为约定
- chore: 版本 `0.6.2 → 0.7.0`（新增能力 = feat = minor），`info.json` / `manifest.json` 同步；`make dist` 连跑两次 sha256 相同（位级可复现）

## 0.6.2 (2026-12-01)

- fix(错误契约): `Client.execError` 对 `*exec.ExitError` 且 `WaitStatus.Signaled()` 的失败给出**信号号**——旧实现只带 stderr（被杀进程 stderr 为空）→ 落成「mysql 客户端失败: mysql 客户端无错误输出」，运维看不出「被信号杀死」；现为 `E_UPSTREAM` +「进程被信号 N 终止（signal: xxx）」，N 取自真实 `WaitStatus`（不写死 9）。信号分支优先于 stderr 匹配：进程先写 ENOSPC 再被杀，归因仍落在真正终结它的事件上
- fix(错误契约): stderr 命中 ENOSPC（`No space left on device` / `ENOSPC`）或错误本身是 `syscall.ENOSPC` 时，错误码由 `E_UPSTREAM` 改为 **`E_INTERNAL`**，文案统一为「磁盘空间不足（ENOSPC）」+ 逐字保留内核/工具原文 + 可操作提示（`KORE_DB_EXPORT_DIR` 导出分区与 MySQL 数据目录所在分区）——写盘失败是宿主侧问题，不是上游 MySQL 故障
- fix(契约统一): `call.go` 的 `classify` 与 `client.go` 的 `execError` 共用文案函数 `signalTerminationMessage` / `diskFullMessage`。此前同一物理故障在合成/真实两条路径上给出不同文案与不同错误码：合成 `FaultDisk` → `E_INTERNAL`「磁盘满」，真实 ENOSPC → `E_UPSTREAM`「No space left on device」
- test(三向契约): 新增 `internal/mysqlop/exec_error_test.go`（真实子进程：SIGKILL / ENOSPC / 普通失败三向直接断言 `execError` 映射）与 `tests/fault/errcontract_test.go`（生产 Client 路径：`TestErrorContractSignaled` / `TestErrorContractENOSPC` / `TestErrorContractOrdinaryFailure`，最后一例为负向对照——新分支不得吞掉普通失败）
- test(断言统一): `tests/fault/helper_test.go` 新增 `faultContract` 契约常量（kill/disk/timeout/cgroup），合成注入与真实故障用例共用 `assertFaultContract`；真实 SIGKILL 用例断言由「mysql 客户端失败」升级为「进程被信号 9 终止（signal: killed）」，真实 ENOSPC 用例由 `E_UPSTREAM` 改为 `E_INTERNAL` 并校验可操作提示。**未放宽任何既有断言**：13 个方法面覆盖数量不变，只增不减
- test(真跑取证): `KORE_REAL_FAULT=1 go test -count=1 ./tests/fault/...` exit 0——真实子进程 `kill -9` 后方法返回「进程被信号 9 终止（signal: killed）」；64 KiB tmpfs 真实内核 ENOSPC 返回 `E_INTERNAL`「磁盘空间不足（ENOSPC）：dd: IO error: No space left on device；请清理磁盘空间后重试（检查导出目标分区 KORE_DB_EXPORT_DIR 与 MySQL 数据目录所在分区）」且无半写残留
- chore: 版本 0.5.3 → 0.6.2（错误码口径变更 = 行为变更，minor），`info.json` / `manifest.json` 同步；`make dist` 连跑两次 sha256 相同（位级可复现）

## 0.5.3 (2026-11-25)

- docs(l10n): 新增 zh/en/es/fr/de/ru/pt 七语 locale 与 docs/DETAIL 文档，README 顶部加语言切换行（无日语、无 ja 文件）
- docs(oss): 补齐 .github/dependabot.yml（npm + github-actions weekly）、.github/CODEOWNERS、SECURITY.en.md 忠实译文
- docs(wiki): 落盘六页 wiki 源文档；CONTRIBUTING 补 Git Flow 分支模型与 SSH 签名约定；README 增加中文 star 提示

## 0.5.2 (2026-11-24)

- fix: `Client.Instances` 不再把**本地进程创建失败**降级成「实例不可达」。旧实现把所有探测错误一律写成 per-instance `{reachable:false, error:"…"}`——运维看到 `reachable:false` 会去查网络 / 防火墙 / 端口，而真凶是宿主 `fork` 预算（ETXTBSY / EAGAIN / EMFILE / ENFILE / ENOMEM / EINTR）。现按归因分流：本地 `fork/exec` 失败（`*os.PathError{Op:"fork/exec"}`，复用 0.5.1 的 `isLocalForkFailure`）→ **整个 `db-mysql.instances` 返回错误**，错误码 `E_UPSTREAM`（可重试语义不变），且**不返回半张表**——半张表同样会被读成「实例不可达」
- feat(归因): 新增 `probeAttribution` 三分类 + `attributeProbeError`，判据结构化（`errors.As` 到 `*os.PathError` / `*exec.ExitError` / `context.DeadlineExceeded`），不匹配自己写的中文文案：
  - **真不可达**（客户端已运行、stderr 命中连接层片段：2002 / 2003 / 2005 / 2013、Connection refused、timed out、DNS 解析失败；或整体超时）→ 保留 `reachable:false`，语义不变
  - **宿主失败**（fork/exec）→ 整体返错，不进 per-instance 结果
  - **未知归因**（1045/1044 鉴权、SQL 错、空 stderr、输出解析失败）→ 保留 per-instance 结果（单个实例的凭据问题不该毒化整张表），但文案加前缀「探测失败（非网络不可达，请先排查凭据与客户端）」，把排查方向指回凭据与客户端；「探测返回空结果」同样归此类
- refactor: `OpError` 新增 `cause` 字段 + `Unwrap()`，只为结构化归因服务，不参与 `Error()`／JSON（`Code` / `Message` 语义与响应零变化）；`timeoutError` 的 cause 固定为 `context.DeadlineExceeded`
- test: 新增 `internal/mysqlop/probe_attribution_test.go`（归因判据表：EAGAIN/EMFILE/ENFILE/ENOMEM/ETXTBSY/EINTR → 宿主；超时与连接层 → 不可达；1045/1044/1064/空输出 → 未知。外加本地失败返错、真不可达仍 false、鉴权打标签）与 `tests/boundary/probe_attribution_test.go`（运维视角：方法返回 `E_UPSTREAM` 且不返回 per-instance 负载）。**未放宽任何既有断言**——`tests/boundary/concurrency_test.go` 与既有单测一行未改
- test(反例自证): 把 `probe` 还原成旧行为（所有错误落 per-instance）后，两个新用例均 FAIL，旧输出原文 `{"reachable":false,…,"error":"本地进程创建失败（…）: fork/exec …: exec format error"}`——证明用例真的在守这条缺陷
- test(压测): 8 路并发 × `-count=40`（合计 320 轮、约 4.6 万次真实 `fork/exec`）`TestConcurrentInstanceProbes` 全绿，0 命中
- 已知边界（诚实标注）: `reachable` 仍是 `bool`，表达不了三态；「未知归因」当前只能靠文案标签区分。若需要机器可读，应加 `error_kind` 字段——属协议变更，本轮不做，避免与「不改 E_UPSTREAM 语义」的约束撞车
- chore: 版本 0.5.1 → 0.5.2（fix = patch），`info.json` / `manifest.json` 同步

## 0.5.1 (2026-11-24)

- fix: `execError` 不再把**本地进程创建失败**误报成「上游 MySQL 失败且无错误输出」。`fork/exec` 返回 `ETXTBSY`（text file busy）/`EAGAIN`/`EMFILE`/`ENFILE`/`ENOMEM`/`EINTR` 时，旧实现只带 stderr（这类错误 stderr 必为空）→ 落成 `E_UPSTREAM: mysql 客户端失败: mysql 客户端无错误输出`，把宿主进程创建失败误导成数据库故障；现按 `*os.PathError{Op:"fork/exec"}` 识别，message 带出 `errno`（`本地进程创建失败（<bin>）: fork/exec ...`），错误码仍为 `E_UPSTREAM`（可重试语义不变，不破坏下游映射）
- test: 并发边界用例加**相对 fork 预算**——`runConcurrent` 每个调用受 `forkGate` 限流，预算按 `GOMAXPROCS` 相对推导并夹在 `[4,8]`（不写死绝对数字，同 `4aae07a` 的 fd 预算教训）；仅对「本地进程创建失败」做 5 次退避重试。**断言一条未放宽**：其他任何错误立即判 FAIL，最终仍要求全部成功
- fix(flaky): 消除 `TestConcurrentCreateDropDatabase` 偶发 FAIL。根因不是并发建库/删库有 Bug：多路 `go test` 并发时宿主 `fork` 预算紧张，`fork/exec` 假客户端脚本返回 `ETXTBSY`（text file busy）/`EAGAIN`，被上面的 `execError` 缺陷伪装成「上游无输出」。复现证据：8 路 `go test ./tests/boundary/` 并发压测，失败原文 `建库 kore_b_07_00 失败: E_UPSTREAM: mysql 客户端失败: mysql 客户端无错误输出`；加临时诊断后抓到真身 `*fs.PathError: fork/exec /tmp/.../mysql: text file busy`。单进程 `-count=30` 全绿 → 只在多进程压测下暴露
- test: `TestConcurrentChangePassword` 同样接入 `runOne` 的 fork 限流与退避重试（此前漏接，压测下仍会命中 ETXTBSY）
- 已知剩余（同一归因缺陷的插件侧）：压测下 `TestConcurrentInstanceProbes` 仍可能以 `Reachable:false` 暴露——`Client.Instances` 把本地进程创建失败降级成「实例不可达」，而不是返回错误；待按 `execError` 的区分口径在探测路径上单独修（不在本次 flaky 用例范围）
- chore: 版本 0.5.0 → 0.5.1（fix = patch），`info.json` / `manifest.json` 同步；仅测试与错误归因改动，不进 dist 产物行为

## 0.5.0 (2026-11-24)

- feat: 新增写语句方法 `db-mysql.exec`（`system:admin`）——把「数据库管理」从只读查询补齐到可改数据/结构：入参 `{instance, sql, confirm, confirm_text?}`，返回 `{instance, kind, executed, columns, rows, row_count}`
- security: **两级确认**取代「一刀切只读」——`INSERT/UPDATE/DELETE/REPLACE` 只要 `confirm=true`（数据行级、可重放）；`DROP/TRUNCATE/ALTER/CREATE/RENAME/GRANT/REVOKE/FLUSH/SET/CALL` 必须 `confirm_text` 手打语句首两个关键字（如 `DROP TABLE`），错误信息直接给出应填短语
- security: 写能力**不借道** `db-mysql.query`——query 仍 `system:read` 只读白名单，exec 单独 `system:admin`；只读操作员拿不到 DROP 权限（方法级 capability 是授权面，不能靠 UI 挡）
- security: 写入白名单共用只读侧的清洗纪律——单条语句（分号只在末尾）、拒 NUL / 反斜杠客户端命令 / 可执行注释 / `INTO OUTFILE|DUMPFILE` / `LOAD_FILE` / `SLEEP|BENCHMARK` / 命名锁 / 超 64 KiB；`LOAD DATA` 明确拒绝（读宿主文件）
- test: 新增 `writeguard_test.go`（放行 10 例 + 拒绝 14 例 + `callExec` 三级断言：未确认不触达执行面、合法写带回分级、ddl 缺短语带可执行提示）；方法表与 capability 一致性表同步
- chore: 版本 0.4.1 → 0.5.0（新增方法 = minor），`info.json` / `manifest.json` 同步
- 未做（留待后续）：表结构浏览 `describeTable`、分页数据浏览 `selectRows`、独立 `import` 文件上传通道——本轮只交付 P0「SQL 控制台能写」

## 0.4.1 (2026-11-23)

- feat: 优先采用内核注入凭据（ADR-0026 / §3.5 #8）——默认实例若存在 `MYSQL_PWD` 环境变量（内核按凭据授权注入），
  直接使用且**不再读取插件 config 口令**；缺失才回落既有 config（`password` / `password_env`），向后兼容、不破坏既有部署
- feat: `db-mysql.instances` 新增只读诊断 `credential_source ∈ kernel_env|plugin_config|none`，让 UI 与排障能看出凭据来自内核注入还是插件配置（只报来源，不含口令）
- security: 口令仍只进子进程环境（不进 argv / 日志 / 响应 / 落盘）；`config.get` 口令字段继续打码 `***`；多实例的非默认实例不被默认实例的内核凭据覆盖

## 0.4.0 (2026-11-23)

- feat: 改密方法 `db-mysql.changePassword`（`system:admin`）——入参 `{instance, user, password, host?}`，执行 `ALTER USER 'u'@'h' IDENTIFIED BY ?`；补上 §3.5 #2「改密需要单独方法」的最后缺口
- security: 改密语句的代码层参数绑定（模板 `ALTER USER ... IDENTIFIED BY ?` 不含密码，绑定值在 `stringLiteral` 单点按服务端 `sql_mode` 转义，仅经 stdin 传给 mysql 客户端）；密码不进 argv / 日志 / 结果体，错误消息统一脱敏为 `***`
- security: user/host 沿用 `[a-zA-Z0-9_]` / host 白名单（引号、分号、反引号直接 `E_INVALID`，不触达执行面）；新密码强度 ≥8 字节、不得与账号同名、≤1024 且无 NUL；root 受保护账号改密缺 `confirm=true` 回 `E_INVALID` 并给可操作 hint（`mysql.sys` 等含点账号本就被白名单拒绝）
- feat: MySQL 错误号映射人话——`ER_ACCESS_DENIED`(1045)/`ER_SPECIFIC_ACCESS_DENIED_ERROR`(1227/1142) → `E_UNAUTHORIZED`，`ER_CANNOT_USER`(1396) → `E_NOTFOUND`，`ER_NOT_VALID_PASSWORD`(1819) → `E_INVALID`；成功只返回 `{user,host,changed:true}`
- chore: `method_capabilities` 增加 `db-mysql.changePassword: system:admin` 与既有 `db-mysql.slowlog: system:read`（此前声明缺项，本次一致性门禁收口）；新增表驱动 capability 一致性测试
- test: 参数化断言（模板无密码、绑定后仅出现一次、引号/反斜杠按 sql_mode 转义、占位符数量严格匹配）、标识符注入拒绝、缺 confirm 拒绝、弱密码拒绝、错误码映射与密码脱敏、结果不含密码、非 admin 拒绝；`tests/fault` 故障矩阵同步
- build: 版本 0.3.2 → 0.4.0（新增方法 = minor），`info.json` / `manifest.json` 同步

## 0.3.2 (2026-11-23)

- feat: 慢查询分析 `db-mysql.slowlog`（只读，`system:read`）——从 `performance_schema.events_statements_summary_by_digest` 读取按 digest 聚合的慢查询，返回 SQL 摘要、库名、执行次数、总/平均/最大耗时（ms）、平均扫描/返回行数与首末出现时间；支持 `instance`（必填）、`schema`（可选）、`min_ms`（0–3600000）、`limit`（1–100，缺省 20，按总耗时倒序）
- security: 不读 `slow_query_log` 文件（需 FILE 权限与宿主日志路径，跨主机不可移植），不接受调用方 SQL；失败 hint 指明 `performance_schema=ON` 与 SELECT 授权要求
- chore: `method_capabilities` 增加 `db-mysql.slowlog: system:read`；`tests/fault` 故障矩阵同步

## 0.3.1 (2026-11-23)

- feat: 声明方法级能力 `method_capabilities`——`config.get` / `instances` / `databases` / `query` / `status` 为 `system:read`，`config.set` / `createDatabase` / `dropDatabase` / `createUser` / `dropUser` / `grant` / `export` / `import` 为 `system:admin`；内核按方法取用，只读方法不再被当成 admin 类
- refactor: 审计口径随方法级能力收口——`db-mysql.instances` 等只读方法 10 次调用审计增量 0 条（此前 10 条），写方法仍 1 条；单用户模式下授权仍全放行，方法级能力只在审计侧生效
- docs: 只读/写方法清单与内核审计口径见 `kore` 仓 `docs/PLUGIN-PROTOCOL.md` §3.1.2.1

## 0.3.0 (2026-11-23)

- feat: L2 日常管理能力——`db-mysql.createDatabase`（`CREATE DATABASE IF NOT EXISTS`，默认 `utf8mb4`/`utf8mb4_unicode_ci`）、`db-mysql.dropDatabase`、`db-mysql.createUser`、`db-mysql.dropUser`、`db-mysql.grant`（7 个有真实副作用的方法/方法对）
- feat: `db-mysql.export` 调用 `mysqldump` 导出到白名单目录，`db-mysql.import` 用 stdin 把 SQL 文件交给 `mysql` 客户端；单文件上限 256 MiB，失败不留半成品
- security: 写操作要求插件声明并被授予 `system:admin`；`dropDatabase`/`dropUser` 必须 `confirm=true`，否则 `E_INVALID` 且对象保持不动
- security: 系统库（`mysql`/`information_schema`/`performance_schema`/`sys`）与 `root` 账号受保护，任何 confirm 下都返回 `E_UNAUTHORIZED`
- security: 库名/用户名/表名/字符集/排序规则统一白名单正则（`[a-zA-Z0-9_]`）+ 反引号包裹；授权权限白名单拒绝 `ALL PRIVILEGES`/`ALL`/`GRANT OPTION`
- security: 密码只出现在经 stdin 传入的 SQL 里，不进 argv/ps；字面量按服务端 `sql_mode` 转义（`NO_BACKSLASH_ESCAPES` 兼容）；响应永不含密码，执行面错误再按请求密码脱敏
- security: import/export 路径白名单走 `ResolveExisting`/`ResolveTarget`（词法 + 符号链接二次归属），拒绝 `..`、根外绝对路径与软链逃逸
- feat: 新增 `KORE_MYSQLDUMP_BIN`（mysqldump 路径）与 `KORE_DB_EXPORT_DIR`（导入导出白名单根，缺省 `<state>/exports`）
- test: 单测覆盖标识符注入、系统库/root 保护、confirm 缺失、权限白名单、路径穿越/软链逃逸、密码不回显与错误脱敏；`tests/fault/` 四类故障扩展到全部 11 个方法
- test: 真实 MySQL E2E 全流程（建库→建用户→授权→导出→导入→不带 confirm 被拒→系统库保护→删除→清理）
- docs: README 补 L2 方法表、安全边界、导入导出规则与真实 MySQL E2E 命令

## 0.2.0 (2026-11-23)

- feat: 新增配置契约 `db-mysql.config.get` / `db-mysql.config.set`（`<KORE_STATE_DIR>/config.json`，0600 原子写）——默认实例 `host/port/user/password/password_env/databases_include_system`，优先级 config.json > 环境变量 > 默认值，保存后同一进程下一次调用即生效
- feat: 默认实例密码可由界面填写并保存在本机 0600 配置文件；`config.get` 只回 `***`，`config.set` 收到 `***` 保留原值；`password_env` 旧路径继续兼容且被直接密码覆盖
- feat: `db-mysql.databases` 未显式传 `include_system` 时使用配置项 `databases_include_system`
- test: 配置优先级、默认实例合并（config 覆盖旧路径的 default）、密码掩码、热生效与非法值不落盘单测
- docs: README 补配置契约与密码来源说明
- feat: 真实 MySQL 连接与只读查询（拒绝写操作）
- refactor: 方法名统一为 db-mysql.<action>，对齐协议域校验
- build: 位级可复现打包（stage chmod + tar --mode 归一、size_bytes 收敛），二进制改嵌 manifest.json，消除同版本 sha 漂移

## 0.1.0 (2026-11-22)

- feat: 新建 db-mysql 插件骨架，复用 kore.plugin.v1 握手与会话循环；声明生产级深度与 `system:admin` 能力，与 `db-postgres` 互斥
- feat: `db-mysql.instances` 真实连通性探测（`SELECT 1, VERSION()`），逐实例返回 `reachable/version/error`，单实例失败不影响其它实例
- feat: `db-mysql.databases`（`SHOW DATABASES`，默认过滤 `information_schema/mysql/performance_schema/sys`）、`db-mysql.query`（只读 SQL，默认 limit 100 / 上限 1000，NULL 与字段转义解析）、`db-mysql.status`（`SHOW STATUS` 关键指标 + `SHOW VARIABLES` 的 version/max_connections）
- feat: 实例配置支持 `KORE_MYSQL_INSTANCES` / `KORE_MYSQL_CONFIG` / `KORE_MYSQL_ROOT/instances.json`，密码只以 `password_env` 引用；严格拒绝未知字段与 argv 选项注入
- security: 密码只经 `MYSQL_PWD` 环境变量传给子进程（不进 argv）；子进程最小环境、`--no-defaults`、错误 stderr 脱敏与截断、默认 15s 超时
- security: SQL 只读白名单（SELECT/SHOW/DESCRIBE/EXPLAIN），拒绝多语句、写语句、`INTO OUTFILE`、加锁读、阻塞函数、可执行注释与客户端反斜杠命令；写操作在触达数据库前返回 `E_INVALID`
- refactor: 移除占位方法 `db-mysql.slowQueries`；`tests/fault/` 四类故障注入改为覆盖四个真实方法
- refactor: 方法名按协议统一为 `<plugin-id>.<action>`（原 `mysql.*` → `db-mysql.*`），移除裸动词与旧域前缀兼容；`POST /api/v1/invoke/db-mysql/db-mysql.instances` 不再被内核以域不一致拒绝（E_INVALID）
- test: 新增 `tests/e2e/` 真实 MySQL docker 端到端验证（实例探测、库列表、只读查询、NULL/制表符、截断、status、写操作拒绝、密码不外泄），默认跳过
- build: 确定性打包（--sort=name --mtime=@0 --owner=0 --group=0 --numeric-owner + gzip -9n + chmod 归一）
