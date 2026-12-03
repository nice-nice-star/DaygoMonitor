# Monitor

独立、按需启动的本地性能诊断工具。Linux 实现在 `Linux/`；不修改 Daygo、不提供常驻服务、不自动向外发送数据。

## 构建与运行

Linux、Go 1.22 或更新版本、`getconf`（通常随 libc 工具提供），无第三方 Go 依赖。

```bash
cd Linux
go test ./...
go vet ./...
go build -o monitor ./cmd/monitor
./monitor collect -pid 12345 -duration 10m -out runs/baseline
# 或按 /proc comm 精确匹配，出现多个匹配时要求明确 PID
./monitor collect -name Daygo -duration 10m
./monitor report -dir runs/baseline
```

默认每秒采样，Ctrl+C / SIGTERM 停止并生成报告。输出目录必须不存在，避免覆盖证据。采样固定 PID 和启动时间；退出或 PID 复用会记录事件并结束，不自动附加到另一个进程。只监测一个进程，不把主进程数据冒充 WebView/GPU 等进程组数据；需要时对各 PID 分别运行。

## 指标与证据边界

- CPU：由进程 utime/stime 差分，100% 表示一个逻辑核，可超过 100%。第一条没有速率。
- RSS、线程数：每次采集；PSS 每 15 秒读取，权限不足标为 unavailable。
- 磁盘读写：`/proc/PID/io` 的 read_bytes/write_bytes 差分，不等于用户层请求量、fsync 延迟或持久化完成量。
- 系统上下文：每 15 秒保存 PSI 和 diskstats 原始计数，不能将设备压力归因于 Daygo。
- 监测器开销：记录自身 RSS；当前没有自身 CPU 对照或准确观测扰动预算。
- 不读取目标命令行、环境变量、窗口内容、屏幕像素或凭据。

## 自动异常记录

```bash
./monitor collect -pid 12345 -cpu 100 -rss-mib 512 -write-mib-s 10 \
  -hold 10s -cooldown 1m -max-mib 64 -duration 30m -out runs/load
```

默认规则：CPU >100%、RSS >512 MiB、物理写入速率 >10 MiB/s；连续超限至少 10 秒开事件，持续异常每分钟补记一次，首次观测到恢复时关闭。阈值是可调整的排查起点，不是 Daygo 的已验证性能预算。缺失数据打断持续计时，不伪造恢复；采样为离散观测，不证明两次观测之间始终超限。

事件记录包括类型、状态、时间、首次持续超限时间、观测值、阈值和单位。进程退出、不可读取和 PID 复用另记事件。输出预算耗尽会明确报错退出，保留已有完整 JSON 行并生成报告；不会静默覆盖旧记录。

输出：

- `metadata.json`：版本、配置、进程身份。
- `samples.jsonl`：进程和监测器数据；缺失速率不填零。
- `events.jsonl`：异常、持续异常、恢复和生命周期事件。
- `system.jsonl`：系统压力和设备原始计数。
- `report.html`：可离线打开，CPU 曲线、峰值及最近 200 条事件；完整事件保留在 JSONL。

JSONL 合计默认上限 64 MiB；HTML、metadata 是额外的小型输出。目录权限 0700，文件 0600。`runs/` 不提交。

## 业务阶段耗时（需要 Daygo 可选埋点）

外部程序不能准确分解某次 PNG 解码或 Sync 耗时。本仓库提供输入契约和分析命令，**当前未向 Daygo 注入埋点**。

由应用以单调时钟测量阶段时长，输出匿名 JSONL：

```json
{"version":1,"time":"2026-12-03T06:00:00Z","phase":"file_sync","duration_ms":125.4}
```

允许阶段：`bridge`、`png_decode`、`resize`、`jpeg_encode`、`file_sync`、`publish`、`db_commit`。bridge 是完整桥接往返，不能解释成纯 D-Bus 时间。数据不含实际路径或业务内容。

```bash
./monitor phases -input phases.jsonl -threshold-ms 100 -out phase-summary.json
```

输出每阶段样本数、P50、P95、最大值，以及超过阈值的具体阶段记录。此命令处理已完成文件，输入最多 64 MiB / 100000 条；慢调用逐条记录，不套用进程持续告警规则。

## CPU 与 Go 分配 profile（需要目标主动开放诊断）

工具支持访问目标明确开启的本地 Unix socket pprof HTTP 服务。**现有 Daygo 没有因此自动获得诊断服务**；不要把 agent.sock 当作 pprof socket。建议目标使用独立、权限 0600 的诊断 socket，手动启动并及时关闭。

```bash
./monitor profile -socket /run/user/1000/daygo-diagnostics.sock -kind profile -seconds 30 -out cpu.pprof
./monitor profile -socket /run/user/1000/daygo-diagnostics.sock -kind allocs -seconds 30 -out allocs.pprof
./monitor profile -socket /run/user/1000/daygo-diagnostics.sock -kind heap -out heap.pprof
go tool pprof -top cpu.pprof
go tool pprof -sample_index=alloc_space -top allocs.pprof
```

profile 为 CPU 窗口；allocs 请求窗口增量 profile；heap 为存活堆快照。目标必须支持标准 pprof HTTP 协议和增量参数。只允许这三个端点，拒绝重定向，输出独占创建且限制 64 MiB。profile 可能包含函数名和构建路径，请本地保管。Go profile 不完整覆盖 GNOME 或其他原生进程；需要原生调用栈时可另用 perf，当前没有自动执行特权工具。

## 对照实验

固定分辨率、采样间隔、相同匿名画面和运行时长，分别采集仅录制、录制加 AI、录制加回放。不要向真实 LLM 发送诊断截图。每组多次重复，对比同类指标；RSS 上升不等于分配上升或泄漏，CPU 与磁盘压力同时升高不证明因果。

## 验证与限制

测试覆盖 stat 特殊进程名、CPU/IO 差分、计数器回退、PID 复用、持续超限、冷却、恢复、缺失样本、输出容量、阶段 P95 和证据不可覆盖。使用匿名短时 CPU 负载进行端到端检查。

尚未验证：实际 Daygo 工作负载、长期运行扰动、pprof 真实 Daygo 接入、真实分配和文件同步热点。当前 HTML 只绘制 CPU 曲线，内存和 I/O 提供峰值与完整原始数据；没有自动基线回归判定、线程调用栈或跨进程汇总。

回退：停止 monitor，删除不需要的本地运行输出即可；Daygo 源码与运行配置不变。
