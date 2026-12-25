# tests/integration/bodies

ADR-0033（记头与正文）的套件（`run.py`、`proofs.py` 等），以及对着真的安装脚本和两个包演练宿主机升级的脚本。后者都是开发机上的演练，**不是验收**；用 docker 的都要在仓库的锁里跑：`flock <锁文件> python3 <脚本> …`。

| 脚本 | 演练什么 |
|---|---|
| `upgrade_rehearsal.py` | 从 `8d9bd01` 的包升级到记头与正文这一版（`--mode otlp`：再到 OTLP 通道）：入口池和顺丰池，`layout`、`config`、`start` |
| `fabric_upgrade_rehearsal.py` | 同一次升级里由 gateway-fabric 发布的万邦池（Fabric 的本机套件，不是 `install.sh` 装出来的池） |
| `fabric_otlp_rehearsal.py` | 由替身 Fabric 发布的万邦池（`fabric_pool.py` 用 `install.sh` 装出来的）切到 OTLP 通道、关记录 |
| `fabric_sfintl_rehearsal.py` | 手工发布的顺丰池接上 `gateway-fabric`，由**真的** Fabric（`fabric-api`、`fabric-worker`，从 `--fabric-src` 的检出编）发布，旁边是同一个 Fabric 发布的万邦池：登记、`layout`、`fabric`、`start`、第一次发布、重新下发、下一版、填错一行、`gateway-fabric` 或 worker 中途停掉、整池重启、阻断、`fabric-rollback`、重接，全程每 0.25 秒打八条路由。顺丰的契约不在仓库里，用 `--contract` 给；要 Fabric 的测试库在跑（`make db-up`）。`--pause-at register,publish` 停下来等人在门户里点 |
| `fabric_ingress_rehearsal.py` | 在跑的入口池接上 `gateway-fabric`（ADR-0039）：`layout`、`config`、`fabric`，整套发布（接手要认下、少一条、换回、空的一套）、`start`、`fabric-rollback`，全程每 0.25 秒打两个后端手写的路由（`--bundle <包> --work <临时目录>`） |
| `fabric_ingress_real_rehearsal.py` | 自有 API 经**真的** Fabric 发到入口池。`--fabric` 给一个 API Fabric 的检出（管理 API 0.49.0 起；从它编 `fabric-api`、`worker`、`portal`、`fabric-import`，不往里写），自己起一个 PostgreSQL 容器。三个后端（`alpha` 130 条路径 160 个操作、`beta` 三条手写、`gamma` 不开放）：登记、绑定、发布、改、`RESTORE`、`REDELIVER`、手写路由要认下、范围外的拒绝、两个后端同时发、撤下、`gateway-fabric`/worker 中途停、丢掉一次提交的应答、发布失败、整池重启、`fabric-rollback` 和重接；三个后端全程每 0.25 秒各打一次，每次发布后把全部操作打一遍，末了核对网关进程的描述符软上限是 65536、没有用完过。`flock <锁文件> python3 …_real_rehearsal.py --work <临时目录> --fabric <检出>`（不带 `--bundle` 就从本工作区的 HEAD 打包；`--pause-at bind,publish,withdraw` 停下来等人在门户里点）。名字都是 `idp-gateway-up-real*` |
| `standby_rehearsal.py` | 主备（ADR-0040）：两个入口池当两台机器，前面一个带健康检查的替身负载均衡；同步封禁与限额、杀掉主机、接管、换回来（`--bundle <包> --work <临时目录>`） |
| `otlp_switch_rehearsal.py`、`record_bodies_rehearsal.py` | 顺丰池在 OTLP 第二阶段与 `RECORD_BODIES=0` 之间来回；`RECORD_BODIES` 的开关 |
| `capacity_upgrade_rehearsal.py` | 从 `9086a58` 的包升级到 ADR-0035 这一版：包里变的是 front 与桥的 nginx 文件、`gateway-limiter`、`gateway-authz` 的二进制，而 `install.sh start` 不比较二进制。对三种池（`--kind ingress｜sfintl｜fabric`）各用几种办法（`--method`，说明在脚本开头）把在跑的容器换到新文件上，每 0.25 秒一个探测，量出：重建或重启了哪些容器、地址变没变、探测看到什么、发布历史、在跑的进程是不是新二进制（容器里 `/proc/1/exe` 的摘要）、nginx 的 `worker_connections`、封禁表和撤销表留没留下；`--back` 再退回旧包。步骤和量到的数字在 [deploy/install/README.md](../../../deploy/install/README.md)「从 `9086a58` 的包升级到这一版（ADR-0035）」 |
| `caller_errors_upgrade_rehearsal.py` | 入口池从 `ca06ce4` 的包升级到 ADR-0038、ADR-0041 这一版：先只换看守，再打开 `caller_errors`，再退回旧包；`--rounds N` 再来回 N 次。每 0.25 秒一个探测，量出动了哪些容器、断了多久、错误的样子、编号查不查得到（`--old <旧包> --new <新包> --work <临时目录>`） |
| `grants_upgrade_rehearsal.py` | 入口池升级到带接口权限的一版（ADR-0045）：重建限流服务、重启 front，每 0.25 秒一个探测；设一项、去掉、退回旧包、再换上来；没有 `layout` 就 `start` 要拒绝 |
| `pool_package_swap_rehearsal.py` | 三个池（万邦、顺丰由替身 Fabric 经 `gateway-fabric` 发布，入口池手工发布）照宿主机的样子装好，用**在宿主机上跑的那个脚本**（`deploy/install/swap-pool.sh`）换包、退回、再换：`--check-only` 什么也不改、各种拒绝、起不来的新包自己退回、`SWAP_CALLER_CHECK` 通过与 `SH-15` 状态；每 0.1 秒一个请求打所有池。停带 `GATEWAY_DRAIN` 的网关时在途的 7 秒请求要有应答。`--old <在跑的包> --new <新包> --work <临时目录>`（`--old-ingress`、`--kind`、`--compose-plugin`） |
| `caller_errors_load.py` | 同一个入口池上开、关 `caller_errors` 交替着压，比延迟和 front 的 CPU（`--bundle <包> --work <临时目录>`；发生器和应用用 `tests/integration/ingress` 的 `loadgen`、`loadapp`，要有 `go`） |

`capacity_upgrade_rehearsal.py` 用法：

```
CONSOLE_DIST=<有 index.html 的目录> deploy/install/make-bundle.sh <目录> 9086a58     # 旧包
CONSOLE_DIST=<有 index.html 的目录> deploy/install/make-bundle.sh <目录> 376ffe2     # 新包
flock <锁文件> python3 tests/integration/bodies/capacity_upgrade_rehearsal.py --kind ingress --method restart-all \
    --old <旧包> --new <新包> --work <临时目录> --back
```

docker 项目和网络都叫 `idp-gateway-up-*`，跑完自己清掉；`--keep` 留着。两个会话同时各跑一个会互相删掉替身应用（`caller_errors_*` 因此另用 `idp-gateway-ce-*`）。报告写在 `<临时目录>/report.json`。`--method patched-start` 用的是新包的一份拷贝，里面的 `install.sh` 的 `start` 多比较二进制（`install.sh.patch` 写在工作目录里）；仓库里的 `install.sh` 没有动。
