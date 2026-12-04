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

默认每秒采样，Ctrl+C / SIGTERM 停止并生成报告。输出目录必须不存在，避免覆盖证据。采样固定 PID 和启动时间；退出或 PID 复用会记录事件并结束，不自动附加到另一个进程。`collect` 仅监测指定 PID；新增 `experiment` 支持进程树和场景对照，见下文。

## 指标与证据边界

- CPU：由进程 utime/stime 差分，100% 表示一个逻辑核，可超过 100%。第一条没有速率。
- RSS、线程数：每次采集；PSS 每 15 秒读取，权限不足标为 unavailable。
- 磁盘读写：`/proc/PID/io` 的 read_bytes/write_bytes 差分，不等于用户层请求量、fsync 延迟或持久化完成量。
- 系统上下文：每 15 秒保存 PSI 和 diskstats 原始计数，不能将设备压力归因于 Daygo。
- 监测器开销：记录自身 RSS；当前没有自身 CPU 对照或准确观测扰动预算。
- 不读取目标命令行、环境变量、窗口内容、屏幕像素或凭据。

## 自动异常记录

```bash
./monitor collect -pid 12345 -cpu 50 -rss-mib 256 -write-mib-s 0.25 \
  -hold 1s -cooldown 30s -max-mib 64 -duration 30m -out runs/load
```

默认规则：CPU >50%、RSS >256 MiB、物理写入速率 >0.25 MiB/s；连续超限至少 1 秒开事件，持续异常每 30 秒补记一次，首次观测到恢复时关闭。默认每秒采样时，1 秒持续条件需要至少两个连续超限样本（采样抖动可能需要更多）；单个峰值不一定触发，需捕捉单样本峰值可设置 `-hold 0s`。阈值是可调整的排查起点，不是 Daygo 的已验证性能预算。缺失数据打断持续计时，不伪造恢复；采样为离散观测，不证明两次观测之间始终超限。

事件记录包括类型、状态、时间、首次持续超限时间、观测值、阈值和单位。进程退出、不可读取和 PID 复用另记事件。输出预算耗尽会明确报错退出，保留已有完整 JSON 行并生成报告；不会静默覆盖旧记录。

输出：

- `metadata.json`：版本、配置、进程身份。
- `samples.jsonl`：进程和监测器数据；缺失速率不填零。
- `events.jsonl`：异常、持续异常、恢复和生命周期事件。
- `system.jsonl`：系统压力和设备原始计数。
- `report.html`：可离线打开，CPU 曲线、峰值及最近 200 条事件；完整事件保留在 JSONL。

JSONL 合计默认上限 64 MiB；HTML、metadata 是额外的小型输出。目录权限 0700，文件 0600。`runs/` 不提交。

## 业务阶段耗时（需要 Daygo 可选埋点）

外部程序不能准确分解某次 PNG 解码或 Sync 耗时。本仓库提供输入契约和分析命令，**新版 Daygo 已提供默认关闭的阶段计时，见下文**。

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

尚未验证：实际 Daygo 工作负载、长期运行扰动、pprof 真实 Daygo 接入、真实分配和文件同步热点。当前 HTML 只绘制 CPU 曲线，内存和 I/O 提供峰值与完整原始数据；`collect` 没有自动基线回归判定或线程调用栈；`experiment` 提供进程树汇总与场景对比，不自动判断因果。

回退：停止 monitor，删除不需要的本地运行输出即可；Daygo 源码与运行配置不变。

## 对照实验：测量 Daygo 增加的资源开销

新版入口：

```bash
cd Linux
./experiment.sh
```

选择场景、输入同组实验的配置标记（例如 `1080p-10s-v1`），按提示手动设置 Daygo 后开始。每段默认 10 分钟，可用 `MONITOR_DURATION=2m` 修改；`MONITOR_SETTINGS` 可提供配置标记；`./experiment.sh recording 12345` 可直接指定场景与 PID。旧的 `monitor.sh` / `collect` 仍是单 PID 模式。

| 场景 | 开始前手动设置 |
|---|---|
| baseline | Daygo 未启动 |
| idle | Daygo 启动，录制关闭 |
| recording | 录制开启，AI 分析关闭 |
| analysis | 录制和 AI 分析开启 |
| playback | 固定其它设置，执行回放 |

Monitor 不会切换录制、连接 Provider 或终止 Daygo。场景只是用户确认的标签，不能自动核验配置；如果当前版本不能独立停用 AI，不要把混合场景标成“仅录制”。固定机器、画面、后台任务、截图尺寸/间隔、窗口可见性与 AI 配置，重复实验；配置标记不一致会拒绝比较。

也可直接使用命令（目录必须是新目录）：

```bash
./monitor experiment -scene baseline -settings 1080p-10s-v1 -duration 10m -out runs/base-a
./monitor experiment -scene idle -settings 1080p-10s-v1 -pid 12345 -duration 10m -out runs/idle-a
./monitor experiment -scene recording -settings 1080p-10s-v1 -pid 12345 -duration 10m -out runs/recording-a
./monitor compare -out runs/comparison-a runs/base-a runs/idle-a runs/recording-a
xdg-open runs/comparison-a.html
```

比较报告提供每次运行的进程树 CPU、RSS/PSS、写入速率，以及相对 idle 的差值；系统 CPU 提供相对 baseline 的差值。CPU 100% 表示一个逻辑核心，差值为百分点。速率按有效区间时长加权，RSS/PSS 按可用瞬时样本平均；参考场景允许多次运行并按有效时长/样本数汇总。不提供统计显著性或自动因果判断。

每个实验目录包含 `experiment.json`（配置/身份）、`experiment-samples.jsonl`、`events.jsonl`，以及自动生成的 `comparison.json` / `comparison.html`。JSONL 合计上限 64 MiB；满额退出而非覆盖。配置标记请勿包含私人信息。

进程树每次根据 PPID 发现；PID+启动时间防止复用。只对连续出现且身份一致的成员计算差分，新增/退出/缺失成员的区间不用于完整树 CPU 均值。短命进程、退出前最后一段 CPU、脱离进程树的进程可能漏计；报告给出有效覆盖时间。RSS 求和会重复计算共享页，PSS 每 15 秒采样。缺失值不是零开销。

GNOME 等共享进程必须独立观察，不计入 Daygo 总量：

```bash
./monitor experiment -scene recording -settings 1080p-10s-v1 -pid 12345 -watch-pid 23456 -out runs/shared-a
# 或 MONITOR_SHARED_PID=23456 ./experiment.sh recording 12345
```

共享 PID 与 Daygo 树重叠时拒绝采集；共享 PID 身份改变后标为不可用。共享进程还服务其它应用，其资源变化不能全部归因于 Daygo。系统 PSI、meminfo、diskstats 低频记录用于辅助判断；Monitor 自身 CPU/RSS 单独记录。

实验模式沿用高灵敏度异常规则：树 CPU >50%、RSS >256 MiB、写入 >0.25 MiB/s，持续 1 秒，冷却 30 秒。缺失或不完整的区间不触发高值告警。目标退出/复用/不可读会记录事件并结束，不混入新进程。

## 新版 Daygo 阶段计时

重新构建 Daygo 后，在启动前显式设置 `DAYGO_PERF_OUTPUT`，指向不存在的文件，父目录须存在。例如在 Daygo 仓库运行：

```bash
mkdir -p .tmp
DAYGO_PERF_OUTPUT="$PWD/.tmp/perf-$(date +%Y%m%d-%H%M%S).jsonl" ./scripts/dev-linux.sh
```

也可以把变量传给新版 Daygo 可执行程序。默认关闭；文件独占创建、0600、最多 16 MiB。初始化失败会拒绝启动，避免误以为已开启采样；之后的写入失败/容量耗尽不会阻断录制，退出时提示诊断不完整，且不写正常结束标记。

Linux 阶段包括桥接、PNG 解码、缩放、JPEG 编码、文件 Sync、发布、数据库 Begin/Commit、成功落库帧和完整捕获尝试。只记录固定阶段名、时间、PID、捕获编号、耗时、成功状态及进程级累计分配/堆/GC 计数，不含图像、窗口标题、媒体路径、错误原文。桥接耗时包括 GNOME 截图、PNG 编码与 IPC，不等于纯 D-Bus 延迟。诊断同步写入本身有开销，各组对照应保持开关一致。

正常退出 Daygo 后，把同一会话的诊断文件与实验窗口关联：

```bash
./monitor compare -phases /absolute/path/to/perf-session.jsonl -out runs/with-phases \
  runs/idle-a runs/recording-a
```

报告按 PID 和时间窗口匹配，显示成功落库数、失败尝试、成功阶段 P50/P95/最大值，以及观察到的树 CPU 秒/成功帧、进程分配字节/捕获间隔。没有正常结束标记时提示数据可能不完整，不输出单位帧 CPU/分配指标。未提供计时文件时不会把无数据当作零次捕获。

单位帧 CPU 包含同窗口其它应用内工作；分配计数属于整个 Go 进程，不能精确归因于单阶段。本轮没有新增 Daygo pprof 服务，函数级分配调用栈仍需另外显式提供 pprof socket，再使用原有 `profile` 命令。
