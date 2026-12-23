# NTPS —— chrony 可观测性增强方案

给局域网 NTP 服务端（chrony）加上**可观测性**和**Web 管理后台**：
Prometheus 指标 + 客户端台账 + 事件审计 + 一个不依赖外网的监控页面。

面向场景：一台 Anolis OS 8.10 服务器，chrony 从公网取时，为约 500 台跨网段设备提供 NTP 服务。

---

## 1. 这套东西解决什么问题

原生的 chrony 有三个让人头疼的地方：

| 痛点 | 现状 | 本方案的做法 |
| --- | --- | --- |
| 上游状态没有历史 | `chronyc tracking` 只能看"此刻"，出问题后无法回溯 | 15s 采集一次 → Prometheus 长期保存 + 本地 72h 环形缓冲 |
| 下游设备看不到 | 不知道谁在同步、谁掉了、谁偷偷跑偏 | 从 chronyd 客户端表建台账 + **旁路抓包**（不依赖 chronyc 特权）双通道，记录首次/最近出现、请求数、轮询间隔、在线状态 |
| 客户端"钟准不准"无从得知 | NTP 服务端只能看到"来请求过"，看不到"对没对上" | 旁路抓包直接估出偏差（误差≈单程时延）；需要精确值时用可选客户端 agent |
| 每台客户端的同步历史没有留存 | 台账只记"最近一次"，chrony 也没有客户端日志文件 | 每台客户端按天写本地 JSONL（**自动分片**），保留 30 天，点开客户端即可看"同步历史" |

另外补齐了：状态跳变事件（失步、源切换、客户端上下线）、Basic Auth 管理后台、告警规则、Grafana 面板，
以及概览页的**毫秒级实时时钟**（服务端时间、时区、UTC）和**服务端运行状态栏**（主机/系统/内核/负载/内存/chronyd 状态）。

## 2. 组成

```
        ┌──────────────┐   chronyc（本地 socket 或 127.0.0.1:323）
        │   chronyd    │◄──────────────────────────────┐
        │  (授时本体)   │                               │
        └──────┬───────┘                        ┌──────┴───────┐
               │ NTP :123                       │    ntpsd     │  ← 本项目，单个二进制
   500 台客户端 │                                │ 采集/存储/展示 │
               │                                └──┬────┬────┬─┘
               │                                   │    │    │
        ┌──────┴───────┐                  /metrics│    │    │:8080 Web + API
        │  内网设备     │                           ▼    │    ▼
        │ chrony/w32time│                   ┌──────────┐ │ ┌──────────┐
        └──────┬───────┘                   │Prometheus│ │ │ 浏览器    │
               │ 可选：每 5 分钟上报 offset   │ + 告警   │ │ │ 管理后台  │
               └──────────────────────────►└────┬─────┘ │ └──────────┘
                                                 ▼       │
                                            ┌────────┐   │
                                            │Grafana │   │
                                            └────────┘   │
                                   客户端上报 /api/v1/report
```

- **ntpsd**：Go 单二进制，零外部依赖（不依赖 libc、不需要 Python/Node），
  内置 Web 界面（HTML/CSS/JS 全部编译进二进制，无 CDN 依赖，适合离线内网）。
  界面**只读**：没有编辑/删除/执行类操作，唯一的写入口是客户端时间上报（可一键关掉）。
- **数据分层**：指标时序 → Prometheus；客户端台账与事件 → ntpsd 本地 JSON/JSONL；
  **每台客户端的同步历史 → 本地按天分片的 JSONL（`history/`）**；
  客户端原始记录 → chronyd 内存表（`chronyc clients`，需 root/chrony）+ 旁路抓包（`AF_PACKET`，需 CAP_NET_RAW）。

## 3. 目录结构

```
NTPS/
├── cmd/ntpsd/               程序入口
├── internal/
│   ├── chrony/              chronyc 调用与输出解析（含单元测试）
│   ├── collector/           采集循环、状态跳变检测、历史环形缓冲、同步历史落盘
│   ├── histlog/             客户端同步历史：按天分片的 JSONL 写入 / 查询 / 清理
│   ├── store/               客户端台账、事件、持久化
│   ├── httpapi/             HTTP API、Prometheus 指标、Basic Auth
│   ├── sniff/               旁路抓包：UDP/123 报文解析、客户端偏差与轮询周期估计
│   └── config/              配置加载与校验
├── web/                     内置管理界面（index.html / app.js / style.css）
├── deploy/
│   ├── install.sh           Anolis 8.10 一键安装（含随机密码生成、SELinux、防火墙）
│   ├── upgrade-1.3.1.sh     原地升级：换二进制 + 按用户补齐能力 + 补 sniff/history 段 + 自检
│   ├── web-mode.sh          切换访问模式：免登录只读 / 密码只读 / 可上报
│   ├── upgrade-1.2.1.sh     原地升级到 1.2.1（历史版本，保留备查）
│   ├── chrony.conf.example  服务端 chrony 基线配置（含日志与访问控制）
│   ├── config.example.json  服务端配置样例
│   ├── prometheus/          抓取配置 + 告警规则
│   ├── grafana/             仪表盘 JSON
│   └── client/              客户端上报 agent（脚本 + systemd timer）
├── docs/                    方案设计 / 部署手册 / 运维手册
└── dist/                    预编译二进制（linux-amd64 / windows-amd64）
```

## 4. 快速开始

### 4.1 在服务器上安装（Anolis 8.10）

```bash
sudo ./deploy/install.sh ./dist/ntpsd-linux-amd64
# 脚本会输出 Web 地址、admin 初始密码、客户端上报令牌 —— 请立即保存
```

### 4.1.1 从旧版本原地升级（推荐）

```bash
# 从 1.0.x ~ 1.3.0 升到 1.3.1（修 capability 导致 501 的真实问题）
sudo bash deploy/upgrade-1.3.1.sh ./dist/ntpsd-linux-amd64
# 会备份二进制/unit/配置到 /root/*.bak，替换二进制、按运行用户补齐 CAP_NET_RAW + CAP_DAC_OVERRIDE、
# 补 sniff 与 history 配置段、重启并自检（含进程能力与 chronyc 可用性）；末尾打印回滚命令
```

> 旧包里的 `upgrade-1.2.1.sh` 只升到 1.2.1（不含 history 段），`upgrade-1.3.0.sh` 已删除。

**从 1.3.1 / 1.3.2 升到 1.3.3**（只换二进制，unit 与配置都不用动）：

```bash
sudo cp /usr/local/bin/ntpsd /usr/local/bin/ntpsd.bak.$(date +%F)
sudo install -m 0755 ./dist/ntpsd-linux-amd64 /usr/local/bin/ntpsd
sudo systemctl restart ntpsd
curl -s http://127.0.0.1:8080/healthz   # 期望 "version":"1.3.3"
```

1.3.3 修的是"同步历史里偏差显示成 -2×10⁹ 秒"：部分固件客户端的 NTP 报文
时间戳是垃圾值，现在会被判定为"时间戳无效"，页面显示"—　时间戳无效"，
新增指标 `ntps_sniff_invalid_ts_total`。详见 `docs/03-运维手册.md` §6.2。

**从 1.3.3 升到 1.3.4**（同样只换二进制，配置 / unit / 历史数据都不动）：

```bash
sudo cp /usr/local/bin/ntpsd /usr/local/bin/ntpsd.bak.$(date +%F)
sudo install -m 0755 ./dist/ntpsd-linux-amd64 /usr/local/bin/ntpsd
sudo systemctl restart ntpsd
curl -s http://127.0.0.1:8080/healthz   # 期望 "version":"1.3.4"
```

1.3.4 是纯界面增强，**接口只增不改**：概览页顶栏换成"毫秒级实时时钟 + 系统运行状态"两栏。
新增字段 `now_ms`（毫秒时间戳，供前端校时）、`system`（主机名 / 系统版本 / 内核 / 运行时长 /
负载 / 内存 / chronyd 版本与服务状态），旧字段一个都没动，Prometheus 指标集不变。
`system` 全部来自只读的 `/etc/os-release`、`/proc/*` 与 `chronyc -v`、`systemctl is-active`，
无需 root、不写任何文件；读不到的项前端自动隐藏。

> 只换二进制是不够的：旧 unit 若写成 `CapabilityBoundingSet=`（空），即使 root 也无法开 AF_PACKET 抓包（已实测）。

### 4.1.2 从 GitHub 更新（团队协作 / 同事本地部署）

仓库里**不提交二进制**（`dist/` 在 `.gitignore` 里），所以有两条路：

```bash
# A. 有 Go 环境（>= 1.21）：拉源码自己编
git clone https://github.com/<你的账号>/NTPS.git /opt/ntps
cd /opt/ntps && git pull          # 以后更新
make linux                        # 产出 dist/ntpsd-linux-amd64，版本号取自 Makefile
sudo install -m 0755 dist/ntpsd-linux-amd64 /usr/local/bin/ntpsd
sudo systemctl restart ntpsd && curl -s http://127.0.0.1:8080/healthz

# B. 没有 Go 环境（推荐给运维同事）：从 Releases 下 zip，里面已带双平台二进制
#    GitHub → Releases → 下载 NTPS-<版本>.zip → 解压
unzip NTPS-1.3.4.zip -d /opt/ntps-1.3.4
cd /opt/ntps-1.3.4
sudo cp /usr/local/bin/ntpsd /usr/local/bin/ntpsd.bak.$(date +%F)
sudo install -m 0755 ./dist/ntpsd-linux-amd64 /usr/local/bin/ntpsd
sudo systemctl restart ntpsd && curl -s http://127.0.0.1:8080/healthz
```

升级只换 `/usr/local/bin/ntpsd` 一个文件，配置 `/etc/ntpsd/config.json`、
数据目录 `/var/lib/ntpsd`（含 `history/`）、systemd unit 全部沿用，不需要重装。
**回滚**：`sudo install -m 0755 /usr/local/bin/ntpsd.bak.<日期> /usr/local/bin/ntpsd && sudo systemctl restart ntpsd`。

### 4.2 按基线调整 chrony

```bash
sudo cp /etc/chrony.conf /etc/chrony.conf.bak.$(date +%F)
sudo cp deploy/chrony.conf.example /etc/chrony.conf     # 按实际网段改 allow
sudo systemctl restart chronyd && sudo systemctl restart ntpsd
```

`chrony.conf` 里与监控相关的只有两件事：`logdir` 要在，**不要 `noclientlog`**。

```
logdir /var/log/chrony
```

注意：**chrony 3.x/4.x 不写客户端日志文件**，`logdir` 下只有上游的
`measurements/statistics/tracking.log`。客户端访问只存在 chronyd 内存表里
（`chronyc clients` 读的就是它），所以 `logdir` 对客户端台账没有帮助——
真正决定能不能看到客户端的是运行权限，见下一段。
另外 **没有 `clientlog` 这个指令**，写了会让 chronyd 启动失败（`Invalid directive`）；
`clientloglimit` 只调那块内存的上限，仅在客户端超过约 4000 台时才需要动
（默认 512KB ≈ 4096 个地址）。

ntpsd 默认以 **root** 运行，直接读 chronyd 的本地 socket（systemd 单元保留
`CAP_NET_RAW` 供旁路抓包 + `CAP_DAC_OVERRIDE` 供写 `0755 chrony:chrony` 的
`/run/chrony/chronyd.sock`）。`clients` / `serverstats` 是 chrony 的特权命令，
只有 root 或 chrony 用户经本地 socket 才能执行；用普通账号走 TCP 323 会稳定
返回 `501 Not authorised`，客户端列表就是空的。

> 只留 `CAP_NET_RAW` 而漏掉 `CAP_DAC_OVERRIDE` 时，**root 也会 501**
> （1.2.1/1.3.0 的实际坑），症状：客户端 0 台、请求数只有个位数、
> 同步历史几乎没数据。1.3.1 已修，升级脚本会按运行用户自动补齐能力。

想要低权限方案：`sudo NTPS_RUN_MODE=chrony ./deploy/install.sh ./dist/ntpsd-linux-amd64`。

### 4.3 打开后台

浏览器访问 `http://<服务器IP>:8080/`，用安装时生成的 admin 密码登录。

#### 4.3.1 免登录只读（"只给看"的机器）

```bash
sudo bash deploy/web-mode.sh            # 看当前模式
sudo bash deploy/web-mode.sh ro         # 免登录 + 只读（推荐）
sudo bash deploy/web-mode.sh ro-auth    # 保留密码 + 只读
sudo bash deploy/web-mode.sh rw-auth    # 恢复：密码 + 允许客户端上报
```

只读不是"前端藏按钮"，是服务端硬拦：`"readonly": true` 时
**除 GET/HEAD 外一切请求返回 403**（包括唯一的写接口 `POST /api/v1/report`），
脚本还会顺手把 `clients.report_enabled` 关掉。整个程序只有两类接口：
14 个 `GET`（页面数据、`/metrics`、`/healthz`）和 1 个 `POST /api/v1/report`
（客户端时间上报，只写内存与事件流，不改任何配置）。因此
**Web 端没有任何能修改配置、修改数据、执行命令的能力**。

> 免登录意味着"能访问 8080 的人都能看"，请配合防火墙只放运维网段；
> 需要对外暴露就别用 `ro`，用 `ro-auth`。

### 4.4 旁路抓包（不想要特权时的第二条路）

`sniff.enabled=true` 时 ntpsd 直接用 `AF_PACKET` 抓 UDP/123 报文，
不需要 chronyc 特权、也不需要客户端 agent：

- 每条请求都能算出客户端偏差估计（客户端 `t1` − 本机收到时刻，误差≈单程时延）；
- 拿到谁在同步、多久同步一次、请求量；
- 拿不到 chrony 的 `Drop`（限速丢弃）列，也拿不到客户端最终的 offset。

前提是 root 或 `CAP_NET_RAW`（`install.sh` 已按运行模式自动写 `AmbientCapabilities`）。
没特权时它会自动退出并给出 `ntps_sniff_up=0`，页面提示条会说明原因。
如果 chronyc 恰好被拒（501），客户端页会**自动改用抓包数据渲染**，标注"旁路"。

## 5. 指标一览（节选）

| 指标 | 含义 |
| --- | --- |
| `ntps_upstream_sync_state` | 上游是否已同步，1/0 |
| `ntps_upstream_offset_seconds` | 本机时钟偏差（正=本机偏快） |
| `ntps_upstream_frequency_ppm` | 频率校正量（正=本机偏慢、正在加速） |
| `ntps_upstream_stratum` | 当前层级 |
| `ntps_source_reachable{source}` | 单个时间源是否可达 |
| `ntps_source_offset_seconds{source}` | 与各时间源的偏差 |
| `ntps_clients_total / online / offline` | 客户端台账聚合 |
| `ntps_client_last_seen_timestamp_seconds{ip}` | 单个客户端最近请求时间 |
| `ntps_client_report_offset_seconds{ip}` | 客户端自报偏差（需部署 agent） |
| `ntps_sniff_client_offset_seconds{ip}` | **旁路估计**的客户端偏差（正=客户端偏快） |
| `ntps_sniff_client_poll_interval_seconds{ip}` | 旁路估计的客户端轮询间隔 |
| `ntps_sniff_up` | 旁路抓包是否正常工作 |
| `ntps_server_ntp_packets_received_total` | chronyd 累计收包 |
| `ntps_collector_up` | 采集器自身是否健康 |
| `ntps_chrony_clients_available` | `chronyc clients` 是否可用（0=被拒 501，此时客户端台账为空，且无文件级兜底） |

完整清单：`curl -s http://127.0.0.1:8080/metrics | grep '^# HELP'`。

## 5.1 客户端同步历史（本地 JSON，自动分片）

Prometheus 里虽然有 `ntps_client_*{ip}`，但查"某台机器上周三下午的偏差"要写 PromQL，
运维现场往往只想点开一台机器看列表。所以 ntpsd 自己再存一份：

```
<data_dir>/history/2026-12-21/10.20.1.2.jsonl        每行一条记录，一天一个文件
<data_dir>/history/2026-12-21/10.20.1.2~2.jsonl      单文件超过 max_shard_bytes 时切片
```

- 一行一条，字段短名（`t/st/of/os/fq/rm/pl/nq/tq/dr/rs`），288 点/天 ≈ 30 KB；
  查"某台某天"只读一个 30 KB 文件，500 台 × 30 天也不会变慢。
- 分片序号用 `~N` 而不是 `.N`：`192.0.2.4` 与 `192.0.2.46` 用点号会互相误匹配。
- 默认 `interval_s=300`（5 分钟一点）。500 台全量 15 秒写 ≈ 288 万行/天，必须降采样。
- 默认保留 30 天，每天凌晨顺带删过期日期目录；磁盘量级 ≈ 500 台 × 288 × 30 × 120B ≈ 500 MB。
- 偏差来源 `os`：`r` = 客户端 agent 自报（精确），`s` = 旁路抓包估计（误差≈单程时延）。

对应接口：

```bash
curl -s -u admin:密码 'http://127.0.0.1:8080/api/v1/clients/10.20.1.2/history?days=1&limit=5'
curl -s -u admin:密码 'http://127.0.0.1:8080/api/v1/history'      # 文件数/客户端数/占用/最早最新日期
```

界面：客户端页 → 点某台 → 抽屉底部"**同步历史**"，可切近 1/7/30 天、分页展开、
直接下载 JSON，并附一条偏差曲线。

配置（`/etc/ntpsd/config.json`）：

```json
"history": {
  "enabled": true,
  "interval_s": 300,
  "retention_days": 30,
  "max_shard_bytes": 2097152
}
```

## 6. 界面预览

所有截图来自内置模拟数据（`demo: true`，500 台虚拟设备），不含任何真实环境信息。

**概览：毫秒级实时时钟（服务端时间 / 时区 / UTC）+ 服务端运行状态 + 同步状态、偏差、频率、客户端在线**

![概览](docs/screenshots/08-overview-clock.png)

**上游时间源：chrony tracking 全字段 + 各源的 reach / offset / 不确定度**

![上游](docs/screenshots/02-upstream.png)

**客户端列表：台账 + 旁路估计双通道，支持搜索/筛选/排序/分页**

![客户端](docs/screenshots/03-clients.png)

**客户端详情 → 同步历史：每客户端每次同步一条记录，按天切换、可下载 JSON**

![同步历史](docs/screenshots/04-client-history.png)

**时间戳无效的固件客户端：偏差显示"—"而不是假数值（1.3.3）**

![时间戳无效](docs/screenshots/05-history-invalid-ts.png)

**事件记录：同步中断、时间源切换、客户端上下线**

![事件](docs/screenshots/06-events.png)

**配置与接口：运行时参数只读展示 + Prometheus 抓取片段**

![配置](docs/screenshots/07-settings.png)

本地预览：`./dist/ntpsd-windows-amd64.exe -config deploy/config.demo.json`，然后访问 http://127.0.0.1:8080/ —— 内置模拟数据，不需要装 chrony。

## 7. 边界与已知限制

- **chrony 的客户端表在内存里，重启即清零**：ntpsd 会把 15s 采到的快照落到本地 `clients.json`/历史环，所以重启 chronyd 不会丢台账；但 chronyd 重启到下一次采集之间的请求窗口看不到。
- **客户端原始记录无法从磁盘补齐**：chrony 3.x/4.x 不写客户端日志文件，chronyc 拿不到就只剩抓包这一条路（抓包也要 `CAP_NET_RAW`）。
- **客户端精确偏差必须靠 agent**：不部署 agent 时，旁路抓包给出的偏差带"单程时延"误差（局域网内 <1ms），足以发现跑偏，但不如客户端自报精确。
- **旁路抓包只解析 IPv4 + 以太网/单双层 VLAN**：IPv6 客户端、GRE/IPsec 隧道封装、巨型帧不处理；这些场景请以 `chronyc clients` 为主通道。
- **Windows 客户端**只能靠服务端被动记录（w32time 不便上报），状态判定精度低于 Linux。
- 本方案不改动 chrony 授时逻辑，**只做观测**。要提升授时精度属于另一条技术路线（硬件时间戳、GPS/北斗驯服、PTP）。

详细设计与取舍见 `docs/01-方案设计.md`。
