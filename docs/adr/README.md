# 架构决策记录（ADR）

> 每项决策的状态写在各篇正文开头。2026-11-21，仓库所有者把 ADR-0001 至 ADR-0008 定为 Accepted。ADR-0009 是 Accepted，它只决定仓库结构。同日，仓库所有者把 ADR-0010 至 ADR-0017 定为 Accepted。截至 2026-11-20，这八篇还是 Proposed，是设计建议，不是已经执行的技术审批、生产基线或运行验收。
>
> 2026-11-19 仓库所有者定：项目不用角色分离和具名批准，ADR 的状态由仓库所有者决定（[governance/README.md](../governance/README.md)）；各篇里"由仓库所有者决定""留给仓库所有者"就是这个意思。

| 编号 | 决策 |
|---|---|
| [ADR-0001](ADR-0001.md) | agentgateway 作为首选数据面实现 |
| [ADR-0002](ADR-0002.md) | Ingress / Egress / AI 分离部署 |
| [ADR-0003](ADR-0003.md) | Gatekeeper 为 IAM 与外部凭证权威 |
| [ADR-0004](ADR-0004.md) | 外部 API 默认经过统一 L7 Egress |
| [ADR-0005](ADR-0005.md) | 取消独立 BIP 产品 |
| [ADR-0006](ADR-0006.md) | Fabric 发布批准与 Gateway 运行配置解耦 |
| [ADR-0007](ADR-0007.md) | 零信任策略与失败默认拒绝 |
| [ADR-0008](ADR-0008.md) | 出站凭证经 HTTP ExtAuthZ 响应头按请求注入 |
| [ADR-0009](ADR-0009.md) | 进入开发阶段的仓库结构与 Go 技术基线 |
| [ADR-0010](ADR-0010.md) | 数据面用 standalone 模式，配置以不可变快照发布 |
| [ADR-0011](ADR-0011.md) | 出站凭证由 gateway-authz 持有，按账户现取 |
| [ADR-0012](ADR-0012.md) | 撤销状态由 gateway-authz 落盘，写入口只认一个工作负载身份 |
| [ADR-0013](ADR-0013.md) | 发布历史：先定端口和数据，第一个实现落在池旁边的文件里 |
| [ADR-0014](ADR-0014.md) | 要改写正文的承运商协议由受限的签名适配器承担（第一家：顺丰国际） |
| [ADR-0015](ADR-0015.md) | 用受控的文件同步保持 JWKS 更新与有界陈旧期（gateway-control sync-jwks） |
| [ADR-0016](ADR-0016.md) | RouteIntent 预检与出站配置编译器（gateway-control compile） |
| [ADR-0017](ADR-0017.md) | 出站流量治理：按账户限流、入口并发上限与承运商被动熔断 |
| [ADR-0018](ADR-0018.md) | 可选的 Trace、JSONL 审计与 Prometheus 指标；数字错误预算未批准 |
| [ADR-0019](ADR-0019.md) | 回环上的管理 BFF：读审计，撤销和封禁仍走原来的客户端；回滚和发布不做 |
| [ADR-0020](ADR-0020.md) | API Fabric 发布意图适配器与认证模板编译闭环（gateway-fabric） |
| [ADR-0021](ADR-0021.md) | 工作负载 mTLS 证书与 CA 文件热重载（workloadtls）；状态 Proposed |
| [ADR-0022](ADR-0022.md) | 顺丰国际跨实例访问令牌租约协调器（sf-token-coordinator）；状态 Proposed |
| [ADR-0023](ADR-0023.md) | 撤销、封禁与配额的跨副本协调器（authz-state）；状态 Proposed |
| [ADR-0024](ADR-0024.md) | 看守另外照看叠加文件里的服务，钉住的名字换了地址时让网关跟上（gateway-control keep --tend、--tend-pinned）；状态 Proposed |
| [ADR-0025](ADR-0025.md) | Kubernetes 出站池：kustomize 清单、NetworkPolicy、多副本协调器；状态 Proposed |
| [ADR-0027](ADR-0027.md) | 入口池一期：路径模板、调用方身份、多后端与同机后端的接法；状态 Proposed |
| [ADR-0028](ADR-0028.md) | 入口池二期：限流、访问日志里的调用方、外部客户的接入；状态 Proposed |
| [ADR-0029](ADR-0029.md) | 入口池三期里不用 Fabric、不动服务器的部分：真机上的检查、请求体上限、日志里的查询串；状态 Proposed |
| [ADR-0030](ADR-0030.md) | 装着的出站池接上 gateway-fabric：装机、证书、切换与退回；状态 Proposed |
| [ADR-0031](ADR-0031.md) | 网关运维控制台：管运行，不管定义；总览、请求查询、立即封禁、调限额；状态 Proposed |
| [ADR-0032](ADR-0032.md) | 运维控制台第二版：按要办的事重排页面，补上流量数字、调用方、发布与路由，池回滚进控制台；状态 Proposed |
| [ADR-0033](ADR-0033.md) | 请求与应答的正文和请求头进控制台：全记，带密钥的头在网关里缩短，个人信息默认局部遮住；状态 Proposed |
| [ADR-0034](ADR-0034.md) | 第一个真应用接上入口之后定下的：超时只写一处（`route_timeout`，front 与桥等得更久），`Location` 按后端选，`Set-Cookie` 永远去掉，两处限制保持原样；状态 Proposed |
| [ADR-0035](ADR-0035.md) | 入口池压测之后定下的：桥保持到应用的连接（闲置 1 秒，为什么是 1 秒），front 与桥的连接表 4096，限流桶表一次回收到上限的 7/8；状态 Proposed |
| [ADR-0036](ADR-0036.md) | 控制台的总览改成分层图：横着是请求经过的层、竖着是池，只画数据里真有的线；拖放、菜单、快捷键、`Ctrl K`，放下只打开确认框，写口没有变；各页的表能翻页、排序、按时间段查（V1.3） |
| [ADR-0037](ADR-0037.md) | 告警发到企业微信的群：控制台只写一个状态文件，由另一个没有任何网关凭证的小进程发；有事说一次，好了再说一次，每天一条小结；`ops.env` 不写 `ALERT_WEBHOOK_FILE` 就与以前一字不差 |
| [ADR-0038](ADR-0038.md) | 调用方看到的报错：同一个 JSON 形状，说得出原因，带请求编号（`pool.caller_errors`，不写与以前一字不差） |
| [ADR-0039](ADR-0039.md) | 入口池的路由也由 API Fabric 发布，一个应用的全部路由作为一套一次换完（V1.1）：开放哪些后端、路径、方法写在池的规格里（`backends[].fabric`），接手时要关掉的手写路由逐个认下；页面归 Fabric 的门户，Fabric 一侧还没做 |
| [ADR-0040](ADR-0040.md) | 一台机器停了怎么办：先做主备，备机每分钟把封禁和限额拉过来，对不上就不收；切换交给负载均衡；应用和 Gatekeeper 没有第二份时双机没有用处；状态 Proposed |
| [ADR-0041](ADR-0041.md) | 控制台里的「接入客户」：受众和路径从生效的配置里读，备好建客户端的命令和给客户的说明，当场看接上没有；控制台不写 Gatekeeper |
| [ADR-0042](ADR-0042.md) | 控制台按接口看：哪个慢、哪个错、哪个没人用（日志收集程序按路由数，旧的小时自己补）；给客户的说明有网页版，能写上应用接口文档里的参数；表格导出 CSV；封禁和限额按名字选人；入口池也能有 Fabric 的状态口；状态 Proposed |
| [ADR-0043](ADR-0043.md) | 接一个应用一条命令（`install.sh <site.env> app …`），摘录由 Fabric 自己来取，控制台自带帮助；状态 Proposed |
| [ADR-0044](ADR-0044.md) | 控制台按要办的事分：首页四个入口，「客户说调不通」给原因和回对方的话；客户文档页随发布自己更新；在页面上建客户账号（缺省没有，开不开由所有者定，改 ADR-0041 决定 1、4）；状态 Proposed |
| [ADR-0045](ADR-0045.md) | 接口权限：按客户、按公司或对没有单独设的，定能调一个应用的哪些接口；在限流服务里判，没开通答 403 `ROUTE_NOT_ALLOWED`；没有设过就和以前一样；状态 Proposed |
| [ADR-0046](ADR-0046.md) | 有的接口不保存正文：规格里按路径写（`backends[].unrecorded_body_paths`），网关只记大小；收窄 ADR-0033 的「全记」；状态 Proposed |

2026-11-24，仓库所有者把 ADR-0018 和 ADR-0019 定为 Accepted。目前 ADR-0020 是 Proposed，不是仓库所有者的决定。2026-11-24，仓库所有者在 V1.0 实现、9/9 集成套件两遍通过与提交 `e726ec5` 的干净黑盒 97/97（证据 `02115f0`）通过后，把 ADR-0020 定为 Accepted。这不改变任何 `NOT_RUN` 门禁，`scope_freeze.ui_ux_expansion.state` 仍为 `FROZEN`。ADR-0021 是 Proposed。ADR-0022 是 Proposed。ADR-0023 是 Proposed。ADR-0024 是 Proposed，执笔的是 AI 编码助手，不是仓库所有者的决定。ADR-0025 是 Proposed：把出站池搬到 Kubernetes（kustomize、NetworkPolicy、协调器 PVC），执笔的是 AI 编码助手，不是仓库所有者的决定。ADR-0027 是 Proposed：入口池一期（路径模板、调用方身份、多后端、同机明文后端经桥），执笔的是 AI 编码助手，不是仓库所有者的决定；还没有改代码。ADR-0028 是 Proposed：入口池二期（限流分两层放进池里的限流服务、访问日志里的调用方、外部客户接入的脚本和流程），2026-12-02 仓库所有者说「继续」并选了四个问题的推荐项，那是开工的许可，不是决定；执笔的是 AI 编码助手；还没有改代码。编号 0026 有意空着：搁置的分支 `wip/publish-kubernetes` 的代码注释已经用「ADR-0026」指另一件事。2026-12-22，仓库所有者看过预览后把 ADR-0036 定为 Accepted；同日另外同意部署，控制台 `17dd308` 装到了宿主机上（只换了控制台）。同一天按所有者的要求补了 V1.1（详情栏的滚动条、操作者的名字、证书续期的步骤），控制台 `1c00a92` 当晚装到了宿主机上；证书续期没有在宿主机上做过。2026-12-23，仓库所有者同意合并 V1.2（重排总览的版面），又同意部署，页面 `2ec8d51` 当天装到了宿主机上（程序没有变，没有重启）。同一天同意合并 V1.3（各页的表能翻页、排序、按时间段查），又同意部署，控制台 `95e7b85` 当天装到了宿主机上（程序和页面都换了，重启了一次控制台）。同一天，仓库所有者把 ADR-0037、ADR-0038、ADR-0039 和 ADR-0041 定为 Accepted，并同意把它们和 ADR-0040 的代码一起合并；ADR-0040 仍是 Proposed，用哪台机器、怎么切换还没有定。同一天又同意换控制台，`ca8b78f` 当天装到了宿主机上（重启了一次控制台；`gateway-alert` 放上了，没有起）；三个池没有换，所以 ADR-0038、ADR-0039、ADR-0040 还没有在宿主机上，ADR-0041 的页面要等入口池换包才有表单。

ADR-0001 至 0007 随原始设计基线交付。ADR-0008 是其后依据 [P1 PoC 报告](../../tests/acceptance/blackbox/README.md) 的实测结果提出的。ADR-0010 回答 ADR-0009 留下的部署形态问题，依据同一份报告里的配置回读用例和 [kind 集群上的发布验证](../../tests/integration/kubernetes/README.md)；它在 2026-11-11 做过一次技术复核并据此修订为 V1.1，那次复核不是决定。同日的 V1.2 记入了仓库所有者对运行平台的决定（先单机 docker compose，以后再上 Kubernetes）和[单机上的发布验证](../../tests/integration/compose/README.md)；这也不是决定。V1.3 记入写单机发布器（`cmd/gateway-control`）时看清的一条规则：快照里不能有对环境变量的引用；同样不是决定。2026-11-12 的 V1.4 记入发布器新增的对账和带重启的发布；同日的 V1.5 记入[单机的部署文件](../../deploy/compose/README.md)和它规定的启动先后（网关启动之前先把确认过的那一份配置放到位，回读对上了才收请求）；同日的 V1.6 记入看守（`gateway-control keep`）：池里的容器死了由它跑启动命令起回来，平时由它定时对账；2026-11-17 的 V1.7 记入告警：看守每看完一眼给出指标，由一份 Prometheus 规则决定什么时候该叫人。这四次同样不是决定。同日的 ADR-0011 提议出站凭证正文由 gateway-authz 持有、按账户现取；这也是提案，ADR-0003 与 ADR-0008 的正文没有改。仓库所有者在 2026-11-18 同意照它动手，那是开工的许可，不是决定。同日的 V1.1 记入它的第一步（固定令牌加每个请求一个随机数）的实现和对着替身的验证；承运商的沙箱没有被调用。同日的 ADR-0012 提议撤销状态存在哪里、谁能改，回答 ADR-0009 留下的另一半；仓库所有者当天同意照它动手，同样是开工的许可，不是决定。它的 V1.1 记入实现和在黑盒套件里的验证。2026-11-18 的 ADR-0011 V1.2 记入它的第二步（OAuth2 客户端凭证，向令牌端点取令牌、按账户缓存）的实现和对着替身令牌端点的验证；那是 2026-11-18 在 V1.1 那一步之后做的第二步，没有对着任何真实的令牌端点，同样不是决定。2026-11-18 的 ADR-0010 V1.8 记入出口的规则（网关所在的网络命名空间里，新的外出连接只许去配置里写着的地址，池因此多了两个服务）；它补记的是开发计划 3.1 已经做了的事，同样不是决定。2026-11-19 的 ADR-0012 V1.2 记入操作员撤销账户用的三条命令（`gateway-control revoke`、`restore`、`revocations`）：各对着 `gateway-authz` 的撤销接口发一次请求，“不知道”和“撤销已经生效但没有写下去”各是单独的结局；V1.1 写的“操作员的命令没有做”由它取代；状态仍是 Proposed。2026-11-19 的 ADR-0013 提议发布历史怎么存（应用层一个端口，第一个实现是池旁边的文件，Bento-Go 和 PostgreSQL 等第二台机器或接 Fabric 时再进来）；仓库所有者当天看过，把它列出的六项都定成照推荐的做，那是开工的许可，不是决定；写这一句时还没有动手。2026-11-19 的 ADR-0013 V1.1 记入它的两个阶段：Go 代码（`releases`、`release`、`rollback` 三条新命令，`publish`、`restart`、`reconcile`、`keep` 多了 `--history-dir`）和部署（只有看守和操作员的命令碰历史，开机的路上不碰），以及在真的池上的验证；状态仍是 Proposed，没有具名批准。2026-11-20 的 ADR-0014 提议：第二家承运商顺丰国际要求加密请求正文、对密文签名，这两件事放进一个新的、只用标准库的受限签名适配器进程（`provider-signer`），凭证仍只由 `gateway-authz` 持有，网关的既有防线不动；这在请求路径上多一个二进制。仓库所有者当天看过，把它列出的五项都定成照推荐的做，那是开工的许可，不是决定。V1.1 记入第零步到第二步：路由后端的 `backendTLS` 在锁定的 1.7.0 上会出示客户端证书；Go 代码、替身和联调架子上的套件；经网关对着真实沙箱的两遍（当时写入 [rig-sandbox.json](../../tests/integration/sfintl/evidence/rig-sandbox.json)，后来被提交 `e1b01ed` 覆盖，见 [套件 README](../../tests/integration/sfintl/README.md)）。同日的 V1.2 记入第三步：签名器在单机池里单独一个网络命名空间，出口规则用未改的 `pin-egress.sh` 只跑 `once`（没有常驻的再钉），配置经 `gateway-control publish` 发布，池上的套件对着替身跑过（当时写入 [pool-standin.json](../../tests/integration/sfintl/evidence/pool-standin.json)，后来被提交 `e1b01ed` 覆盖）。池上对着真实沙箱在 `7ec6f20` 上跑过，15 个用例、没有失败（当时写入 [pool-sandbox.json](../../tests/integration/sfintl/evidence/pool-sandbox.json)，后来被提交 `e1b01ed` 覆盖）。状态仍是 Proposed。ADR-0009 第 3 条的决定那一句没有改，同日在它下面记了一笔。同日的 ADR-0014 V1.3 记入面单 `IECS_PRINT_ORDER`（`labels.print`，提交 `95e2b90`）：写代码之前在仓库之外量过沙箱，网关只交回含 `data.url` 的 JSON，不代理 OSS；对着替身的联调架子是 14/14（327 项检查），池上是 15/15（307 项通过、2 项跳过）。四条路由的证据在提交 `e1b01ed`（跑在干净的 `4416f89`）：替身联调 14 个用例、327 项都过；替身池 15 个用例、309 项里 307 过、2 跳过；沙箱联调 14 个用例、275 项里 200 过、75 跳过；沙箱池 15 个用例、259 项里 189 过、70 跳过；没有剩下未取消的订单。逐项在 [tests/integration/sfintl/README.md](../../tests/integration/sfintl/README.md) 的「四条路由」和 [ADR-0014](ADR-0014.md) V1.3。同日的 ADR-0015 提议用 `gateway-control sync-jwks` 把 JWKS 写到文件，并给出有界的陈旧期（提交 `e94602e`）；Gatekeeper 联调 `GK-12` 连跑两遍通过，13/13，新密钥分别在 2.015 秒和 1.012 秒被接受，网关没有重启。同日的 ADR-0016 提议 RouteIntent 预检和出站配置编译器 `gateway-control compile`（提交 `e78d62e`）；万邦和顺丰各四条路由，编出来与手写的黄金文件结构相同，`native_validated` 为 true。同日的 ADR-0017 提议出站流量治理（提交 `6c5659d`）：`gateway-authz --rate-limits` 按账户限流，入口的并发上限和 `localRateLimit` 在锁定的 1.7.0 上生效，`provider-signer` 有被动熔断；静态 `host:` 的熔断没有生效。这四篇当时的状态仍是 Proposed。仓库所有者当天说「我没有第三家了，其他的全都做」，是开工的许可，不是决定。2026-11-21，仓库所有者把 ADR-0010 至 ADR-0017 定为 Accepted。当时 ADR-0001 至 ADR-0008 还是 Proposed。上文各处「状态仍是 Proposed」是记入当天的记录。同日，仓库所有者把 ADR-0001 至 ADR-0008 定为 Accepted。2026-11-24，仓库所有者把 ADR-0018 和 ADR-0019 定为 Accepted。同日阶段 0 定了：生产一期保持 18 页 Console 冻结，正文采集 `GW-GAP-07` 不纳入一期；轨道 B 的 API Fabric 适配器先复用文件历史和单机池，提案是 ADR-0020（Proposed）；顺丰跨实例令牌协调、Kubernetes 多副本和 PostgreSQL / Outbox 留到阶段 2。ADR-0020 还不是决定。2026-11-24，仓库所有者把 ADR-0020 定为 Accepted（依据 `e726ec5` 与干净黑盒 `02115f0` 的 97/97）。这不改变任何 `NOT_RUN` 门禁，`scope_freeze.ui_ux_expansion.state` 仍为 `FROZEN`。工作负载 mTLS 证书与 CA 文件热重载的提案是 ADR-0021（Proposed）。同日阶段 0 决策 0-3 把顺丰跨实例访问令牌租约协调提前做了，提案是 ADR-0022（Proposed）。阶段 2 短板 2（撤销和封禁不能跨机器、限流桶只在本进程）的提案是 ADR-0023（Proposed）。
