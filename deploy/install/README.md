# 单机安装脚本

这个目录是把 [`deploy/compose/`](../compose/README.md) 的单机池装到一台机器上的脚本，机器上已经有一个 Gatekeeper。2026-12-02 头一次用：装在 gw.idp.xyz，调用方令牌由同一台机器上的 gk.idp.xyz（Gatekeeper）签发，承运商接了两家沙箱，万邦速达和顺丰国际。

出站池一个只带一家承运商，这是 ADR-0020 决定 4 给 `gateway-fabric` 定的形状：一个进程、一个池、一家承运商。一台机器上装几家就装几个池，并排放，各用各的 `site.env`。另有一种入口池（`KIND=ingress`，见下面「入口池」一节）：不带承运商，装的是对外开放的后端，输入是一份入口编译规格。

它不是通用的安装器。脚本是那一次装机里跑过的，按那台机器的样子写；换一台机器要先读、再改。池本身是什么、各组件做什么，仍以 [`deploy/compose/README.md`](../compose/README.md) 为准。

## 文件

| 路径 | 是什么 |
|---|---|
| `swap-pool.sh` | 换掉宿主机上一个在跑的网关池的包（不进装机包，单独拷上去）：先查、查不过什么也不动，换一次，换不成自己退回。见下面「从 `ca06ce4` / `40b2e5f` 的包升级到 `82c239a`（三个池）」 |
| `make-bundle.sh` | 从一个提交的干净导出里编出五个池用的二进制，另有运维控制台用的 `gateway-console`、`gateway-logd`、`gateway-alert`（放 `ops/bin/`）和页面（`ops/ui/`，在导出里 `npm ci` 加 `npm run build`，两遍构建逐字节相同）。五个池用的二进制是（`gateway-control`、`gateway-authz`、`provider-signer`、`gateway-limiter`、`gateway-fabric`），连同下面的文件和 `deploy/compose`、`deploy/providers` 里的文件装成一个目录（装机包） |
| `mkunits.py` | 由 `deploy/compose` 的两个 systemd 单元，给一个命名的池（`--pool-name`）和它的根目录（`--root`）生成带项目名、叠加文件和 `--tend` 的版本，单元名取自池名；`site.env` 写了 `KEEPER_OPS_PORT` 时另给看守加操作员口的五项 `--ops-*`（`KEEPER_OPS_ROLLBACK=1` 再加回滚的开关和离线加载的七项），不写就一字不加 |
| `install/ops.sh`、`install/mkops.py`、`ops.env.example` | 运维控制台（ADR-0031）的整机安装：`install.sh <ops.env> ops`（和 `ops-status`）。账号、目录、二进制与页面、池清单、客户端证书、名单、登录代理的 compose 与密钥、四个单元；`ops.env` 的每项一行说明。见下面「运维控制台」 |
| `compose/oauth2-proxy.yml`、`oauth2-proxy.yaml`、`nginx-ops-location.example.conf`、`nginx-ops-zone.example.conf` | 控制台前面的登录代理（oauth2-proxy 容器，按摘要锁定）和宿主机 nginx 在 gw 站点上的 `/ops/` 入口。不进池的 `compose/`：在包里放 `ops/` 下 |
| `compose/gateway-authz-ops.yml`、`gateway-limiter-ops.yml` | 让运维控制台管这个池的叠加文件，由 `site.env` 的 `OPS_CA_FILE`（出站池另有 `OPS_AUTHZ_PORT`）开关加进文件列表（下面「运维控制台」的「让池给控制台管」） |
| `compose/logging.yml`、`logging-limiter.yml`、`logging-authz.yml` | 池的日志去 `gateway-logd` 的叠加文件，由 `site.env` 的 `LOGD_ADDR` 开关加进文件列表（下面「运维控制台」的「池里加日志」） |
| `install/udpcheck.py` | 升级到 ADR-0033 的版本之前在宿主机上跑的预检：回环能不能带 16 KB 的 UDP 数据报（一行带头和正文的日志就有这么大）。只在一个空闲端口上自发自收，什么也不改。见下面「从 `8d9bd01` 的包升级到这一版」 |
| `site.env.example` | `install.sh` 的输入，每项一行说明；例子是万邦速达的池，顺丰国际的池要改哪几项、入口池要加哪几项写在它的注释里 |
| `nginx-site.example.http`、`nginx-site.example.https` | 宿主机 nginx 的站点：先只有 80 口（certbot 的 webroot 验证和跳转），证书有了之后再接上 443 的那一段；443 这一段一个公网名字，按路径前缀 `/providers/wanbexpress/`、`/providers/sfintl/` 分给两个池的 front |
| `install/install.sh` | `layout`、`config`、`start`、`status` 四步，另有 `units <输出目录>`（由 `site.env` 生成这个池的两个 systemd 单元，叠加文件与 `--tend` 都对得上 `FILES`），接 gateway-fabric 的池另有 `fabric`、`fabric-rollback`（见「接上 gateway-fabric 的池」，入口池见「入口池接上 gateway-fabric」）；每步可单独、重复地跑；一次装一个池，由 `site.env` 的 `POOL_NAME`、`KIND` 和（出站池的）`CARRIER` 定是哪一个 |
| `install/ingresscheck.py` | 入口池装之前核对入口编译规格和桥的 `bridge.json`：端口、目录、发布器身份、桥的名字、SNI 和端口都对得上才往下走；入口池必须带限流服务（ADR-0031 决策 5），规格必须有 `pool.limiter` 且三项对得上；每个后端要有 `max_request_body`，核对通过时打印其中最大的；另给桥的证书取 `server_name` 的列表 |
| `install/app.py`、`app.example.json` | `install.sh <site.env> app …`：接一个应用、改开放范围，见「接一个应用」 |
| `install/mkroutes.py` | 从应用的 OpenAPI 3.x 文档生成入口规格里**一个后端**的 `routes`（只写这一项，别的后端和规格的其余字节不动）：按前缀、段名、正则选路径，编译器表达不了的点名拒绝或逐条列出；说明在它自己的开头，用法和量过的东西见下面「接上第一个真的应用」 |
| `install/mkfront.py`、`mkbridge.py` | 入口池的 front 和同机明文后端前面的桥：从规格和 `bridge.json` 生成 nginx 配置和 compose 叠加文件（两个脚本的说明在各自开头）；front 的请求体上限按后端取自规格的 `max_request_body`；等待时间取自规格的 `route_timeout`（桥也从规格取，`install.sh` 把规格给它）；`response_location: PREFIX_PATH` 的后端由 front 校验并加前缀后才把 `Location` 交给调用方（ADR-0034） |
| `nginx-site.ingress.example.https`、`bridge.example.json` | 入口池的宿主机 nginx 站点（一个公网名字，整个转给 front）和 `bridge.json` 的样子；入口编译规格的样子见 `contracts/gateway/ingress-compile-spec.example.json` |
| `install/mkpki.sh` | 这个池自己的 CA 和各跳的证书（openssl）；入口池 `--ingress --limiter` 另做限流服务的服务端证书；`--ops-ca`（整机一份，`ops.sh` 用）做运维控制台客户端 CA 和控制台的客户端证书（`ops-console`） |
| `compose/gateway-limiter.yml`、`limits.example.json` | 入口池的限流服务的叠加文件，和写着起始数字的限额文件示例（下面「入口池」的「限流服务」） |
| `install/mkpolicy.py`、`mktokens.py`、`mkapps.py` | 登记表（一家的样例、一个账户、一个或几个客户端，逗号分开）、万邦的开发者令牌表、顺丰的应用文件 |
| `install/mksnapshot.py` | 把一家承运商的 `agentgateway.yaml` 换上本机的签发者和调用方域名，写成这个池的快照 |
| `install/smoke.py`、`smoke_sf.py` | 只读的冒烟：万邦 whoami；顺丰查一个不存在的单号 |
| `install/smoke_ingress.py` | 入口池的冒烟：对着替身应用的三条路由，带令牌、不带令牌、别的受众的令牌、点段、编码的斜杠、没登记的前缀 |
| `install/check_ingress.py` | 入口池真机检查：在宿主机上对已部署的入口池发有限的几十个请求（路由与路径形式的拒绝、伪造的令牌、错误的形状与 429、请求体大小、HTTP/2 与 TLS），宿主机模式下再只读替身的记录、池容器的日志和 `docker inspect`；证据写进一个 JSON。用法与覆盖了哪些验收行见 `tests/acceptance/ingress-host/README.md` |
| `install/walk.py` | 在沙箱里把两家的业务流程各走一遍：万邦建单、查询、删除；顺丰建单、查询、面单、取消。请求体是两个套件里沙箱接受过的那两份；单号一拿到就写进日记文件，全部清掉才删 |
| `gk/` | 改 Gatekeeper 用的脚本：`migrate_model.sh`、`fga_add_type.py`、`pdp_ask.py`、`gk_data.py`。`provider-account.types.json` 由 `make-bundle.sh` 从 `tests/integration/gatekeeper/` 取 |
| `gk/onboard_client.py` | 外部客户的接入（ADR-0028 决定 8）：在 Gatekeeper 已有的租户下给一个客户建 M2M 客户端、只登记指定的受众、凭证写进 0600 的文件；另有 `list`、`show`、`rotate`、`revoke`。用法见下面「外部客户的接入」 |
| `install/docs_site.py` | 客户文档页的自动更新（ADR-0044）：照控制台写的接口清单和应用自己的接口说明写网页，由 `idp-gateway-ops-docs.timer` 每两分钟起一次；没有凭证，只连本机回环。`ops.env` 写了 `DOCS_POOL` 才装。见下面「客户文档站」 |
| `install/onboard_helper.py` | 替控制台在 Gatekeeper 里建客户账号（ADR-0044），缺省没有；`ops.env` 写了 `ONBOARD_AUDIENCES` 才装。见下面「在页面上建客户账号」 |
| `compose/pdp-mtls.yml`、`pdp-mtls.nginx.conf.in` | 池和 Gatekeeper 授权口之间的 mTLS 代理（一个 nginx 容器）。`install.sh` 的 `layout` 把 `@PDP_UPSTREAM@` 换成 `PDP_UPSTREAM` |
| `install/mkfabric.py`、`compose/gateway-authz-fabric.yml`、`gateway-authz-fabric-sfintl.yml` | 接 gateway-fabric 的出站池用：由承运商的编译规格和池里在用的登记表做 `pool-base.json`、绑定、核对编出来的与手写的相同、生成 gateway-fabric 的 systemd 单元；gateway-authz 的两个叠加文件（策略挂目录、回环口、发布器身份），顺丰那份另带签名器的两个参数。`mkpki.sh --fabric-client` 做 Fabric 的客户端 CA 与客户端证书 |
| `compose/pdp-mtls.local.yml` | 只供本机演练：把 `pdp-mtls` 另接进本机 Gatekeeper 的网络。装包时要加 `--with-local-overlay` 才放进去 |

`install.sh` 不让两个池共用任何东西：每个池有自己的二进制副本、compose 目录、池的数据、`authz/` 文件、CA 和证书、`pdp-mtls`、JWKS，自己的 docker compose 项目和自己的一对 systemd 单元，本机口也各不相同。

装机包的布局是 `bin/`、`compose/`、`install/`、`gk/`、`providers/`、`ops/`（运维控制台：`bin/`、`ui/`、`compose/`、`nginx/`、`ops.env.example`），外加一行的 `SOURCE` 和 `SHA256SUMS`。`install.sh` 按自己所在的位置找其余的文件。

`gk/migrate_model.sh` 里写着那台机器的路径和名字（`GK=/root/idp/idp-gatekeeper`、授权库 `gatekeeper-p22`、login-consent 的容器名、备份目录）。它是那一次跑过什么的记录，要改了再用，不是带参数的工具。

## 步骤

下面是那次实际做的顺序。

### 一、包、镜像、账号

1. `deploy/install/make-bundle.sh <目录> [<提交>]` 编出装机包（里面带着两个单元的原件，`mkunits.py` 在机器上对着包里的 `compose/` 就能跑），整个目录拷到机器上，在包的根目录里 `sha256sum -c SHA256SUMS`。
2. 三个镜像：网关镜像和另一个按摘要拉取；出口规则用的 `docker@sha256:…` 那一个在那台机器和它的镜像源上都拉不到，是在别处 `docker save` 再在机器上 `docker load`，打上本地的仓库名，仍用同一个摘要引用，写进 `site.env` 的 `EGRESS_IMAGE`。
3. 一个系统账号（`RUN_USER`），加进 docker 组。

### 二、Gatekeeper 一侧

1. `gk/migrate_model.sh pre`，再 `apply`。`pre` 备份并记下基线，不改东西。`apply` 在在用的授权库里基于在用的模型追加一版模型（多一个 `provider_account` 类型），原地改 `model.json`，重启 login-consent，再与基线对照。`rollback` 能退回。
2. `gk/gk_data.py`：建一个租户、一个 M2M 客户端、每个承运商账户两条授权关系。网关的受众通过 `PATCH /admin/api/applications/oauth/{client_id}` 登记在这一个客户端上，别的客户端不带这个受众。

### 三、池

每个池各做一遍，用它自己的 `site.env`：

1. `install/install.sh <site.env> layout`：目录、二进制、compose 文件、证书、会话密钥、`.env`。`CARRIER=sfintl` 时另有 `signer/hosts.yaml`。
2. 在 `authz/` 下放这一家要的文件：都要 `mkpolicy.py` 生成的 `policy.json` 和 PDP 令牌 `pdp-token`；万邦的池另要 `mktokens.py` 生成的 `credentials/developer-tokens.json`；顺丰的池另要 `mkapps.py` 生成的 `credentials/sfintl.apps.json`。
3. `install.sh <site.env> config`：用这一家的 `agentgateway.yaml` 做快照，再写启动用的第一份 `config.yaml`。顺丰的池没有 `developer-tokens.json` 时，这一步写一份内容为 `{}` 的（权限 0600，属主 `RUN_USER`），因为 gateway-authz 的命令总带这个文件。
4. `install.sh <site.env> start`。顺丰的池多起一个 `signer`，`.env` 里多 `SIGNER_*` 几行，compose 文件多 `provider-signer.yml`。

### 四、systemd 单元

每个池一对，单元名取自 `POOL_NAME`：

1. 万邦的池：`install/mkunits.py <deploy/compose 目录> <输出目录> --pool-name idp-gateway-pool-wanbexpress --root /opt/idp-gateway/pools/wanbexpress gateway-authz.yml pdp-mtls.yml jwks.yml --tend-pinned gateway-authz --tend pdp-mtls --tend jwks`
2. 顺丰的池：`install/mkunits.py <deploy/compose 目录> <输出目录> --pool-name idp-gateway-pool-sfintl --root /opt/idp-gateway/pools/sfintl gateway-authz.yml pdp-mtls.yml jwks.yml provider-signer.yml --tend-pinned gateway-authz --tend-pinned provider-signer --tend signer --tend pdp-mtls --tend jwks`
3. 把生成的两个文件（`<POOL_NAME>.service`、`<POOL_NAME>-keep.service`）放进 `/etc/systemd/system/`，两个都 `systemctl enable --now`。
4. 改 compose 文件、`.env` 或重建容器之前先停这个池的看守（`<POOL_NAME>-keep.service`），改完再起：它带着自己那组文件跑 `docker compose up -d`。

### 五、入口

宿主机 nginx 先放 `nginx-site.example.http` 的样子，用 certbot（webroot）取证书，再接上 `nginx-site.example.https` 那一段：一个公网名字，`/providers/wanbexpress/` 转到万邦池的 front，`/providers/sfintl/` 转到顺丰池的 front，其余 404，Host 原样传。然后跑 `install/smoke.py`，顺丰的池再跑 `install/smoke_sf.py`。参数的次序见两个脚本开头的说明。

## 入口池

入口池装的是对外开放的后端：调用方带 JWT 经一个公网名字进来，网关验令牌、按路由转给后端。设计在 [ADR-0027](../../docs/adr/ADR-0027.md)；起来的样子与 `tests/integration/ingress/pool.py` 做的一样，那是它的参照。与出站池不同的地方：

- 没有 `gateway-authz`、`pdp-mtls`，没有 Gatekeeper 授权口、PDP 令牌、签名器：`layout` 不建 `authz/`、`pdp-tls/`，`.env` 里没有 `GATEWAY_AUTHZ_*`。认证在网关里（令牌的签发者、受众、主体都写在规格里），`ISSUER`、`CALLER_HOST`、`PDP_UPSTREAM` 不用。
- 输入是一份入口编译规格（`INGRESS_SPEC`）。`layout` 把它拷到 `$ROOT/control/ingress-spec.json`，`config` 用池里的 `gateway-control compile` 编成 `$ROOT/control/snapshots/pool.yaml`，`start` 发布它。规格和 `bridge.json` 是部署自己的输入，不在装机包里。
- front 不再是 `front.nginx.conf`，是 `mkfront.py` 从规格生成的 `ingress-front.nginx.conf` 和 `ingress-front.yml`。后端要经桥（同机、自己的 docker 网络里听明文 HTTP 的应用）时，再由 `mkbridge.py` 生成 `backend-bridge.nginx.conf` 和 `backend-bridge.yml`，桥的服务端证书由池自己的 CA 签（`mkpki.sh --server-leaf`，每个后端一个名字），放在 `$ROOT/bridge-tls/`。
- 池里一定有一个限流服务 `gateway-limiter`（入口池必装，`site.env` 的 `LIMITS_FILE` 必填；见下面「限流服务」）：每条业务路由在令牌验过之后问它一次，超额的请求得 429，被封禁的调用方得 403。它也是封禁表和限额的管理接口的所在，所以没有「不带限流服务」的入口池。
- 对外一个公网名字，调用方请求 `/<后端 key>/<后端自己的路径>`。front 按第一段路径选后端，原样去掉前缀交给网关，Host 换成规格里那个后端的 `hostname`；没有登记的前缀、没有末尾斜杠的 `/<key>`、`/` 都是 404，不到网关。宿主机 nginx 只有一个站点，整个转给 front，不拆路径（`nginx-site.ingress.example.https`）。

规格里有几处要对得上这套文件，`layout` 和 `config` 都会核对，不对就退出码 2 并写明哪一条（`install/ingresscheck.py`）：`pool.listen_port` 是 8081、`pool.readback_port` 是 8443（`compose.yml` 的出口规则和端口映射、front 的转发写死了它们）、`pool.admin_addr` 是 `127.0.0.1:15000`（compose 文件里没有谁读它，这是规格示例和入口套件用的值）、`pool.tls_dir` 是 `tls`、`pool.jwks_file` 是 `tls/jwks.json`、`pool.publisher_identity` 是 `spiffe://idp.test/gateway-control/publisher`（`mkpki.sh` 给发布器证书的身份）。`pool.name` 要写成 `ingress-<环境>`（环境写 `TEST` 就是 `ingress-test`），否则 `compile` 拒绝。后端的 `upstream_host` 是桥的 `gateway_name`（缺省 `backend-bridge.idp.test`，编译器不收没有点的名字）时，`upstream_sni` 要是桥的某个 `server_name`，`upstream_port` 要是桥的 `listen_port`；规格点名了桥而 `site.env` 没有 `BRIDGE_SPEC`，也拒绝。

**请求体上限（`max_request_body`）。** 规格里每个后端必填 `max_request_body`：nginx 的大小写法，`1k` 到 `999k` 或 `1m` 到 `64m`；不写、写 `0`、写 `g` 或超过 `64m` 都拒绝，没有默认值（不同应用要的上限不同，上传类的要大得多）。`mkfront.py` 把它写成这个后端自己的 `client_max_body_size`：front 按请求行原文的第一段路径选后端，上限用的就是那一个后端的；超了 front 答 413，请求没有到网关。网关自己没有请求体上限（2026-12-03 在锁定的 1.7.0 上量过：1、5、20、64 MiB 和 256 MiB 都原样转到后端，内存不涨），所以编译器不为它写任何东西，64m 这个上界也不来自网关：front 把请求体先收进 `/tmp`（tmpfs，占内存）再转，几个并发的大请求就是几倍的内存。两处要部署的人自己保证，脚本看不到：

- **宿主机 nginx 站点的 `client_max_body_size` 要不小于所有后端里最大的 `max_request_body`**，否则大请求先在站点那一层被拒。`ingresscheck.py` 看不到站点文件，只能在 `layout` 和 `config` 通过时把最大的那个值和它的后端打印出来，由你对着站点文件改（`nginx-site.ingress.example.https` 里的 2m 只是例子）。
- **桥不压低它。** 上限只在规格里定一处，由 front 按后端执行，到桥的请求已经过了那一关；`mkbridge.py` 在桥的每个 server 里写 `client_max_body_size 64m;`（就是这个字段的上界，不是另一个选择），不让桥按 nginx 的默认 1m 再拦一次。`bridge.json` 没有这一项。字段的上界改了，`mkfront.py` 的 `BODY_PATTERN` 和 `mkbridge.py` 那一行要一起改。

**超时（`route_timeout`）。** 超时只在规格里写一处，就是后端的 `route_timeout`（1 秒到 300 秒，编译器、schema、`mkfront.py` 取同一批值），由网关执行。池里网关之外的每一跳都等得比它久，调用方看到的才是网关自己答的 `504`（正文 `request timeout`，是文字）和网关完整的记录：`mkfront.py` 给每个后端写 `proxy_read_timeout`、`proxy_send_timeout` 为 `max(10 秒, route_timeout + 1 秒)`，`mkbridge.py` 给桥的每个后端写 `max(15 秒, route_timeout + 6 秒)`（桥从规格取，规格里指向它的后端——`upstream_host` 是桥的名字、`upstream_sni` 是它的 `server_name`——有几个就取最大的；`bridge.json` 没有这一项，同一个数字不写两处；`install.sh` 把 `control/ingress-spec.json` 作为第三个参数给 `mkbridge.py`）。10 秒和 15 秒是以前写死的值：`route_timeout` 不超过 9 秒的规格，生成的 front 和桥的文件与以前一个字节不差（测试守着，`tests/contracts/test_ingress_front_bridge.py`），在跑的容器不会因此被重建；超过的才在那个后端自己的 `location`（front）或 `server`（桥）里是另一个值。停桥时（`docker stop`、`compose restart`）桥把在途的请求做完才退出，`mkbridge.py` 给叠加文件写的 `stop_grace_period` 是各后端里最长的那个等待时间，封顶 60 秒（front 和网关的停止时限）：`route_timeout` 都不超过 9 秒时是 15 秒。停止时限写在容器上，`restart` 不换它；叠加文件里它变了（原来固定 5 秒），下一次 `compose up -d`（`start`）会重建桥的容器，重建可能换地址，要照看守的做法核对（见「为什么桥写 `--tend-pinned`」）。

- **宿主机 nginx 站点的 `proxy_read_timeout` 和 `proxy_send_timeout` 要大于 front 等得最久的那个值。** `ingresscheck.py` 看不到站点文件，只在 `layout` 和 `config` 通过时把这个值（所有后端里最大的 `max(10, route_timeout + 1)` 秒）和它的后端打印出来；站点短于它，调用方得到的是站点自己的 `504`，不是网关的。`nginx-site.ingress.example.https` 里的 15s 只是例子，够 `route_timeout` 不超过 14 秒的规格。
- **网关停下时等在途请求的时限跟着它走**：`layout` 按最长的 `route_timeout` 加 6 秒算，超过默认的 15 秒才在 `.env` 里写 `GATEWAY_DRAIN`，封顶 50 秒。这一项变了，`start` 会重建网关容器。
- `route_timeout` 超过 300 秒、不写、写成别的单位，`ingresscheck.py`、`mkfront.py`、`mkbridge.py` 和编译器都拒绝。

**应答里的 `Location` 和 `Set-Cookie`（ADR-0034 决定 2、3）。** `Set-Cookie` 永远去掉，不能配置：公网只有一个域名，各应用都在 `/<key>/…` 下，一个应用设的 cookie 会被送给别的应用。`Location` 按后端选，规格里 `response_location`：不写或 `STRIP`（默认）是网关去掉它，编译结果与以前一个字节不差；`PREFIX_PATH` 是网关放行、front 校验：只收以单个 `/` 开头、其后全是可打印 ASCII（没有空格和反斜杠）、不超过 4096 字节的值，加上 `/<key>` 交给调用方（应用答 `/orders/7`，调用方得到 `/<key>/orders/7`）；绝对地址（含应用自己的名字）、`//主机`、`/\主机`、相对写法、非 ASCII、控制字符、空值和过长的值都丢掉，调用方得到没有 `Location` 的同一个应答。应用送几个 `Location` 头，只看第一个，别的到不了调用方。选了 `PREFIX_PATH` 的后端，front 的那个 `location` 里多出 `proxy_hide_header Location`、`add_header Location $ig_location always` 和更大的应答头缓冲（16k）；没选的后端，front 的文件一行都不多。应用的应答头总共超过 16k 时 front 答 502（nginx 的限制，量到的）。

**调用方看到的报错（`pool.caller_errors`，ADR-0038）。** 规格的 `pool` 里写 `"caller_errors": "JSON"`，池自己答的错（网关、限流服务、front）就是同一个形状 `{"error":{"code","message"},"request_id"}`，`code` 说得出是没带令牌、令牌过期、没有这个接口还是超过限额；每个应答都带 `X-Request-Id`，网关的访问日志记同一个编号，在控制台「请求」页的搜索框粘贴它就找到那一次请求。front 自己挡下的（前缀没登记 `api_not_found`、正文太大 `body_too_large`）没有到网关，编号查不到。应用自己答的错一个字节不动；应用自己设的 `X-Request-Id` 头换成 front 给的这一个。不写这一项，生成的文件与以前一字不差。写了以后 `mkfront.py` 多生成一个 `ingress-errors.js`，front 用镜像自带的 njs 模块装它；`layout`、`config`、`start` 的步骤不变，`start` 会重建 front，有桥时也重建桥（各断一下，每下不超过半秒；步骤和量到的数字见「从 `ca06ce4` 的包升级到这一版」）。宿主机站点自己答的 413、502 不经过 front，同一形状的写法在 `nginx-site.ingress.example.https`。

访问日志（`http.path`）里入口只记路径，不记查询串：调用方把令牌、签名、手机号放在查询串里。这只管网关的日志；宿主机 nginx 的 `access.log` 仍记完整的请求行（含查询串），front 在答 413 时 nginx 的错误日志也写请求行；网关若被调到 debug 或 trace 级别，它自己会把完整的 URI 写进日志，别调。

`site.env` 写 `KIND=ingress`，不写 `CARRIER`（写了拒绝），再写 `INGRESS_SPEC=<规格的绝对路径>`，有桥再写 `BRIDGE_SPEC=<bridge.json 的绝对路径>`，再写 `LIMITS_FILE=<限额文件的绝对路径>` 和 `LIMITER_ADMIN_PORT=<限流服务管理接口在宿主机回环上的端口>`（两项都必填，缺了 `layout` 退出码 2 并说明为什么；每个池一个端口）；其余项与出站池一样（`ROOT`、`RUN_USER`、`POOL_NAME`、四个本机端口、`JWKS_URL`、镜像、`EXTRA_COMPOSE`）。样子见 `site.env.example` 末尾。compose 文件的顺序是 `compose.yml`、`jwks.yml`（有 `JWKS_URL` 时）、`ingress-front.yml`、`backend-bridge.yml`（有桥时）、`gateway-limiter.yml`（总是有）、`EXTRA_COMPOSE`。

步骤：

1. 包、镜像、账号：与出站池的「一」相同（出口规则用的工具镜像也要）。
2. `install/install.sh <site.env> layout`：目录、二进制、compose 文件、池的 CA 和各跳证书、会话密钥、`.env`；入口池另生成 front，有桥时另生成桥的配置和证书，另把限额文件（先过 `gateway-limiter check`）放进 `$ROOT/limiter/`、建空的封禁文件 `blocks.json`（已有的不动）、做限流服务的证书和控制台的客户端证书、在 `.env` 里加 `GATEWAY_LIMITER*` 十行。`layout` 在改动任何东西之前先看 `$ROOT/limiter/limits.json`：控制台改过它就拒绝（见下面「限流服务」的「控制台改过限额之后」）。
3. 要么 `JWKS_URL` 给了（起 `jwks` 同步），要么自己把签发者的 JWKS 放到 `$ROOT/pool/tls/jwks.json`。
4. `install.sh <site.env> config`：编译规格（没有说 `COMPILED` 就失败），写启动用的第一份 `config.yaml`（只有回读监听和它的路由）。
5. `install.sh <site.env> start`：起网关（和 `jwks`、桥、限流服务；限流服务三秒后不在跑就退出码 1 并打印它的日志），`egress forget`，带历史发布快照（`--pool` 是 `POOL_NAME`），再起全，最后打印各服务的状态。在跑的桥和 front 的配置在这一步换到 `layout` 写下的那一份，见下面「加后端、改请求体上限」。
6. 两个单元，单元名取自 `POOL_NAME`（方括号里的是有 `JWKS_URL` 时才要的）。没有桥（限流服务总是有）：

   ```bash
   install/mkunits.py <deploy/compose 目录> <输出目录> --pool-name <POOL_NAME> --root <ROOT> \
       [jwks.yml] ingress-front.yml gateway-limiter.yml --tend-pinned gateway-limiter [--tend jwks]
   ```

   有桥：

   ```bash
   install/mkunits.py <deploy/compose 目录> <输出目录> --pool-name <POOL_NAME> --root <ROOT> \
       [jwks.yml] ingress-front.yml backend-bridge.yml gateway-limiter.yml \
       --tend-pinned gateway-limiter --tend-pinned backend-bridge [--tend jwks]
   ```

   叠加文件的先后与 `install.sh` 里 `FILES` 的一致。两个单元放进 `/etc/systemd/system/`、`systemctl enable --now`，改文件之前先停看守，都与出站池一样。

**加后端、改请求体上限。** 接了 gateway-fabric 的池用一条命令：[接一个应用](#接一个应用app-命令)。没接的池手工做：改规格（和 `bridge.json`），停看守，`layout`、`config`、`start`，起看守。两种做法里，`start` 都是这样把在跑的桥和 front 换到新配置的。因为两份 nginx 配置都是单文件挂载，`layout` 换入新文件之后在跑的容器仍看着旧的，`docker compose up -d` 又只在 compose 模型变了才重建：不处理，新前缀会得到 front 的 404、新后端到不了桥、改过的 `max_request_body` 不生效（2026-12-02 在开发机上量过）。做法是逐个比较容器里的文件与磁盘上的（桥另比服务端证书，nginx 只在启动时读它），**有不同才**用 `up -d --force-recreate --no-deps` 重建这一个服务；没变就什么都不动，重复跑 `layout`、`config`、`start` 不重建任何容器。次序：桥在 `egress forget` 之前、也在网关拿到引它的路由之前换（重建可能换了桥的地址，`forget` 就是为此跑的）；front 在发布之后换，这样新前缀一放进来网关就有它的路由；front 在网关的网络命名空间里，重建不换地址。重建一个服务有约 0.25 秒的中断（演练里每 0.25 秒打一次的调用方见到一个连接被重置，加上桥因新增的 docker 网络而重建时的一个 503）；front 停下时在途的请求靠 SIGQUIT 做完。看守在容器不在时跑 `docker compose up -d`，那时建出来的 front 或桥直接用磁盘上的新文件，所以看守自己重建的容器不会落后。出站池的 `front.nginx.conf` 同理：`layout` 里的 `install` 先删后建，换了包而这份文件变了，`start` 一样重建 front。

**桥与 front 的连接（ADR-0035）。** 桥对每个后端保持到应用的连接（`keepalive_timeout 1s`：不重放请求，所以保持的连接要比应用的闲置超时先关；应用的闲置超时若小于 1 秒，这个保证不成立）；应用的名字在运行中重新解析（`resolve`，有效期 5 秒），启动时某个应用名解析不了不拦着桥起来。桥与 front 的 `worker_connections` 都是 4096，`worker_rlimit_nofile 8192`：宿主机上容器的描述符硬限制要不低于 8192，否则 nginx 启动时写 `setrlimit(RLIMIT_NOFILE) failed`（开发机的 docker 是软 1024 / 硬 1048576；宿主机入口池的 front 与桥容器里是软 1024 / 硬 524288，2026-12-21 只读看的）。数字与依据见 [`tests/integration/ingress/LOAD.md`](../../tests/integration/ingress/LOAD.md)。

7. 宿主机 nginx：`nginx-site.example.http` 的 80 口取证书，再接 `nginx-site.ingress.example.https`，把名字和 `CALLERS_LISTEN` 的端口改成自己的。

**为什么桥写 `--tend-pinned`，不写 `--tend`。** 网关按别名 `backend-bridge.idp.test` 连桥，不是按服务名；看守看的却是 compose 的服务名 `backend-bridge`：它列这个服务容器在项目网络上的地址，别名指向的就是同一个容器，所以地址对得上。出口规则按名字钉的是地址，桥的容器换了地址（容器被重建，原来的地址被别人占了）网关还连着旧地址；`--tend-pinned` 让看守发现新地址后先 `egress forget`，再停下 `front` 和网关、跑启动命令。只写 `--tend` 看守只管桥的容器在不在跑，不管地址换没换。本机演练里量过这条（见下）。`jwks` 不是网关连的服务，写 `--tend`。

### 限流服务（`LIMITS_FILE`，入口池必装）

设计与量过的东西在 [ADR-0028](../../docs/adr/ADR-0028.md)。`gateway-limiter` 是池默认网络上自己的一个服务（叠加文件 `compose/gateway-limiter.yml`，加固与 `gateway-authz` 一样：只读根、没有 capability、`no-new-privileges`、镜像只当 shell、宿主机上的静态二进制挂进去），不在 netns 里，判定的那个端口没有发布。每条业务路由在令牌验过之后问它一次（`extAuthz`）：网关把验过的主体、租户、后端 key 和路由 id 作为请求头交给它，令牌不交给它；它按限额文件扣额度，放行答 200，超额答 429（带 `Retry-After`、头 `X-Idp-Reason: RATE_LIMITED` 和正文里的原因码），没有（合格的）主体答 403 `UNAUTHENTICATED` 且不扣额度。网关按别名 `gateway-limiter.idp.test:9445` 连它，双向 TLS：它只认网关的证书，自己的证书由池的 CA 签（`mkpki.sh --ingress --limiter`）。它还拥有一张封禁表：被封禁的调用方在限额之前就得 403 `CALLER_BLOCKED`，不扣额度（见下面「封禁与管理接口」）；还有一张接口权限表，管谁能调哪几个接口（见下面「接口权限」）。

**装它。** 入口池一定带它（封禁表在它里面，没有它就没有封禁）：`site.env` 写 `LIMITS_FILE=<绝对路径>` 和 `LIMITER_ADMIN_PORT=<端口>`，规格里写：

```json
"limiter": { "host": "gateway-limiter.idp.test", "port": 9445, "tls_hostname": "gateway-limiter.idp.test", "timeout": "1s" }
```

`layout` 和 `config` 用 `ingresscheck.py` 核对：规格必须有 `pool.limiter` 而且三项对得上，没有就拒绝并说明为什么；`site.env` 缺 `LIMITS_FILE` 或 `LIMITER_ADMIN_PORT` 同样拒绝（退出码 2，什么也没改）。以前不写 `LIMITS_FILE` 就是不带限流服务的池，现在没有这个选项：已经这样装着的池，升级时要补这两项、给规格加 `pool.limiter`，再 `layout`、`config`、`start`（给在跑的池加限流服务有一秒多的中断，ADR-0028）。`layout` 把文件拷到 `$ROOT/limiter/limits.json`（目录属主是 `RUN_USER`），`start` 在发布之前先把限流服务起起来。

**限额文件。** 样子见 `limits.example.json`，里面是仓库所有者选的起始值：

| 规则 | 写成 | 意思 |
|---|---|---|
| `per-caller` | `key_dimensions: [backend, subject]`，`max_requests: 20`，`window_seconds: 2`，`burst: 20` | 每个调用方客户端在每个后端上每秒 10 个，突发 20 |
| `per-backend` | `key_dimensions: [backend]`，`max_requests: 100`，`window_seconds: 1` | 每个后端合计每秒 100 个 |

三个数的含义：补充的速率是 `max_requests / window_seconds`；`burst` 是桶的容量，不写就等于 `max_requests`，写了不能大于 `max_requests`。`key_dimensions` 从 `backend`、`subject`、`tenant`、`route` 里选，决定一个桶管谁（每个不同的键值一个桶）。文件有 `version` 和 `rules`，不认识的字段拒绝。这些数字没有压测依据，接真的应用时再调；代码里没有默认数字。

规则可以带 `match`（对 `backend`、`subject`、`tenant` 的相等过滤），只管那样的请求。例：一个客户（按它在 Gatekeeper 里的租户号）在这个后端上每分钟合计 600 个、突发 50；租户号是可见 ASCII，至多 128 字节：

```json
{ "id": "customer-acme", "key_dimensions": ["backend", "tenant"], "max_requests": 600, "window_seconds": 60, "burst": 50,
  "match": { "tenant": "<该客户的租户号>" } }
```

**命中的规则一起查、一起扣，任何一条拒绝就一个桶都不动。** 所以只带 `match` 的规则只能让某个客户更严，不能比共用的规则更松。要让一个客户比别人多，用 `replaces`。

**`replaces`（ADR-0031 决策 6）。** 带 `match` 的规则可以写 `"replaces": ["<共用规则的 id>"]`：请求被这条规则管到（`match` 对得上）时，被取代的规则对这个请求不再查、不再扣；别的请求照旧。例：共用的 `per-caller` 是每个调用方每秒 10 个，大客户 acme 在 `shipment` 上要每秒 50 个：

```json
{ "id": "acme-shipment", "key_dimensions": ["backend", "subject"], "max_requests": 100, "window_seconds": 2, "burst": 100,
  "match": { "tenant": "<acme 的租户号>", "backend": "shipment" }, "replaces": ["per-caller"] }
```

约束，读文件和管理接口改限额时用同一个校验，过不了就拒绝：取代别人的规则必须有 `match`（没有 `match` 的取代等于对所有人删掉那条，该直接删它）；被取代的必须在表里、不是它自己、是共用规则（没有 `match`），所以不会有链；两条的 `key_dimensions` 必须是同一组（顺序不论），否则「每个调用方」会被悄悄换成「合用的一池」；同一条里不重复。删一条正被取代的共用规则，要先删取代它的那条。被取代规则的桶不会被大客户的请求动，所以其他请求不受影响。

**运行中换限额。** 改 `LIMITS_FILE` 指的那份文件再跑 `install.sh <site.env> layout`：它写临时文件再改名换入 `$ROOT/limiter/limits.json`，内容没变就什么也不做。限流服务每次判定前看一眼文件，inode 变了就整份重读，下一次判定就用新的，不重启任何容器；整张表换了，各桶都是满的。新文件读不成（JSON 坏了、数字越界、不认识的字段）就沿用上一份，在它的日志里记 `limits file did not load; still using the last one that loaded`，所以换了文件要看一眼 `docker compose logs gateway-limiter`。也可以自己在 `$ROOT/limiter/` 里写临时文件再 `mv` 到 `limits.json`。容器挂的是这个目录，不是文件：单独挂一个文件，换文件之后容器里看到的还是旧的。

**限额文件的严格核对只有限流服务自己有一份。** 解析在 `gateway-limiter` 里，这里不另写一份 Python 的解析；`gateway-limiter check --limits <文件>` 只检查不运行（退出码 0 是这份文件能被启动，1 是不能，原因写到标准错误），`layout` 在把 `LIMITS_FILE` 换进去之前用装机包里的那个二进制跑它，坏文件在装的时候就被拒绝，什么也没换。运行中换上坏文件则像上面说的，沿用上一份。

### 封禁与管理接口（ADR-0031 决策 5、6）

限流服务拥有一张封禁表，表项是 `{id, kind: subject 或 tenant, value, backend（可空）, reason, by, at, expires_at（可空）}`：`subject` 封一个调用方（令牌里的 `sub`），`tenant` 封一个租户名下所有调用方，带 `backend` 就只封那个后端。每个判定先过形状检查，再查封禁表，再过限额：命中答 403、`X-Idp-Reason: CALLER_BLOCKED`（正文与别的拒绝同形，带判定编号），**不扣任何额度**；网关把它原样转给调用方。写应答返回之后的下一个请求就是 403，不是「很快」；已经转给后端、还在进行的请求不会被切断；令牌本身没有撤，要彻底的仍是在 Gatekeeper 里撤客户端。到期的表项（`expires_at`）不再生效，留在表里直到有人删。封禁表是 `$ROOT/limiter/blocks.json`（0600），`layout` 建空的；它缺了、不是 0600、读不成，限流服务拒绝启动（文件丢了不能等于所有封禁都解除）；运行中文件读不成沿用上一份。

管理接口在限流服务的**第二个监听**上（容器里 `9446`，发布到宿主机 `127.0.0.1:<LIMITER_ADMIN_PORT>`），双向 TLS，只认一个身份：控制台的证书 `spiffe://idp.xyz/ops-console`，而且只认**运维控制台客户端 CA** 签的那一张（`--admin-client-ca`，site.env 写了 `OPS_CA_FILE` 的池；没写的池还认池的 CA，控制台管不了它）：池的 CA 签的任何证书（网关的、发布器的、写着控制台身份的）在管理口握手就被拒；操作员 CA 签的别的身份答 401；操作员 CA 签的证书上不了判定那一路。判定那一路（9445）一个字没改，网关的出口规则也不钉管理端口。接口：

| 路径 | 作用 |
|---|---|
| `GET /v1/ops/blocks` | 列封禁表，含已到期的（`expired: true`） |
| `POST /v1/ops/blocks` | 封：`{kind, value, backend?, expires_at?, reason, by}`；同一个对象已被封答 409 |
| `POST /v1/ops/blocks/remove` | 解封：`{id, reason, by}` |
| `GET /v1/ops/limits` | 此刻生效的整张表、`version`、什么时候读成的（`read_at`）、上一次读不成的原因（`last_load_error`）、桶数 |
| `GET /v1/ops/limits/usage?per_rule=N` | 只读（写方法 405）：每条规则此刻最接近上限的至多 N 个桶（缺省 10，最多 50）：键按维度拆开、`remaining`、`capacity`、`seconds_to_full`，另有每条规则的桶数。读它不改任何桶 |
| `POST /v1/ops/limits/upsert_rule` | `{rule, expected_version, reason, by}`：同 id 原地换，没有就加；`expected_version` 对不上答 409 与现在的 `current_version`；合并后的整份过读文件同一个校验，不过答 422，文件不动 |
| `POST /v1/ops/limits/remove_rule` | `{id, expected_version, reason, by}` |
| `GET /v1/ops/grants` | 整张接口权限表、`version`、`read_at`、`last_load_error` |
| `POST /v1/ops/grants/set` | `{kind, value, backend, routes, expected_version, reason, by}`：设一项，已经有就整项换掉；版本对不上答 409，编号或方法不成立答 422 |
| `POST /v1/ops/grants/remove` | `{kind, value, backend, expected_version, reason, by}`：去掉一项 |
| `GET /v1/ops/changes?limit= | 改动记录的最后 `limit` 行（缺省 50，1 到 200），新的在前，每行是 `changes.jsonl` 里的那一行原样；文件仍是 0600，控制台经这个口读，不读文件 |

每个写都要 `reason`（1 到 512 字节，无控制字符）和 `by`（控制台传来的操作者 `sub`），缺了答 400；限流服务只记录它们，不凭它们判断任何事。每次成功的写在 `$ROOT/limiter/changes.jsonl`（0600，只追加）里加一行：`time`、`operation`、`before`、`after`、`by`、`reason`、改限额时的新 `version`、`persisted`。封禁是收紧：先在内存里生效再落盘，落盘失败时应答 500 `block_in_effect_not_persisted`（已生效，重启会丢）；解封和改限额先落盘，写不成什么也不改。每次改限额，`version` 变成 `console-<n>`，整张表的各桶重置为满。

限流服务因此多了一个可写的目录：`$ROOT/limiter/`（限额文件、封禁文件、接口权限文件、改动记录和各自的 `.lock`），根文件系统和别的挂载仍只读；它是 ADR-0028 加固里唯一放宽的一处。

**控制台改过限额之后。** `$ROOT/limiter/limits.json` 的 `version` 是 `console-<n>` 时，它与 `LIMITS_FILE` 已经不是同一份：`layout` 此时**拒绝**覆盖它（退出码 3，什么也没改），否则下一次 `layout` 会悄悄盖掉控制台改过的限额。两条路：`install.sh <site.env> limits-export` 把生效的整份写回 `LIMITS_FILE`（先过 `gateway-limiter check`，写临时文件再改名），再跑 `layout`；或者明说以 `LIMITS_FILE` 为准、丢掉控制台的改动：`LAYOUT_FORCE_LIMITS=1 install.sh <site.env> layout`。没改过（`version` 不是 `console-` 开头）时 `layout` 照常换。回退这套之前先 `limits-export`。

### 接口权限（ADR-0045）

一个应用给了客户，不等于它的每个接口都给。限流服务的第三张表写着谁能调哪几个：表项是 `{kind, value, backend, routes, reason, by, at}`，`kind` 是 `subject`（一个客户）、`tenant`（一家公司）或 `default`（没有单独设的，`value` 不写），`routes` 是接口编号到方法，例如 `{"myshop-api-v1-products-1a2b3c4d": ["GET"]}`；编号是发布里的 `route_id`。

- **只看最近的一项**：客户自己的，没有就看公司的，再没有看 `default`。都没有就没有限制，和没有这张表时一样。升级之后表是空的，谁也不受影响。
- `routes` 是空的，等于一个也不能调。受限制的客户，新发布的接口和新加的方法都要另外开。
- 次序是形状检查、封禁、接口权限、限额。没开通的答 403、`X-Idp-Reason: ROUTE_NOT_ALLOWED`，不扣额度，不转给应用；统一报错打开时给客户的 `error.code` 是 `route_not_allowed`。
- 在控制台的「接口权限」页上改，写应答返回之后的下一个请求就按新的。每次改动记进 `changes.jsonl`，写着多了哪些、少了哪些。

文件是 `$ROOT/limiter/grants.json`（0600），`layout` 在没有它的时候建一份空的，有了就不动。它缺了、读不成，限流服务拒绝启动；运行中读不成沿用上一份，读口的 `last_load_error` 写着原因。限流服务的启动参数是 `--grants`；不给这个参数就没有这张表，三个口答 404 `grants_not_configured`，控制台的那一页说这个池还不能按接口设。

**旧的池升级到带接口权限的这一版。** 先 `layout`（它建出 `grants.json`），再 `config`，再重建限流服务，步骤见「换上按接口开权限的这一版」。跳过 `layout` 直接 `start`，它会说缺哪个文件，在动容器之前停下。不经 `start` 自己换程序的，限流服务找不到文件就不启动，入口也就停了。控制台、限流服务、看守三个都要是这一版：看守给出接口编号，控制台才有得勾。

**退回旧版本之前先看这张表。** 旧的限流服务不认识它，退回去之后受限制的客户又能调全部接口。有备机的，两台要用同一版的包：旧的一边不收带接口权限的那一份（见「备机」）。

**失败即拒绝。** 路由的 `extAuthz` 写着 `failureMode.denyWithStatus: 503`：问不到限流服务，带有效令牌的请求就得 503，后端什么也收不到（没有令牌的请求仍是 401，令牌先验）。它在每个入口请求的路径上，它停了入口就停了。所以看守要照看它：`--tend-pinned gateway-limiter`（上面的命令行），网关按别名经出口规则连它，容器换了地址之后规则里还是旧地址。入口套件里量到的（2026-12-02，未提交的工作树，不是验收）：`docker stop` 之后带有效令牌的请求 503（约 1 秒，是这一跳的超时），`docker start` 之后约 1 秒又是 200，地址没变；另一个容器占了它的旧地址、它换了新地址之后，请求一直 503，只做 `egress forget` 还不够，再停下 `front` 和网关、`up -d`（看守的做法）之后约 23 秒恢复（`tests/integration/ingress/README.md` IN-46、IN-47）。

### 入口池在本机的演练

2026-12-02 在开发机上按上面的步骤从空的 `ROOT` 装了一遍：包用 `BUNDLE_FROM_WORKTREE_PATHS=deploy/install make-bundle.sh` 编（脚本还没有提交）；一个临时的签发者（一把 RSA 密钥、一份 JWKS 放在 `pool/tls/jwks.json`，`JWKS_URL` 空）；应用是入口套件的替身（`tests/integration/ingress/standin.py` 的明文模式，在自己的 docker 网络里，只经桥够得着）；一个后端 `app`，`caller_token: PRESERVE`，四条路由（精确路径、模板路径、带末尾斜杠的路径、集合上的 POST）。这一遍不是验收，是脚本能不能装出一个能用的池。

- 经 front，Host 随便写：没带令牌 401，令牌乱写 401，受众不对 401，没登记的前缀 404，`/app` 404，`/app/v1/items/..` 不是 200 且应用没有收到；带有效令牌，四条路由各 200，应用看到的是去掉前缀的路径（含查询串原样），Host 是桥设的那个，令牌与调用方送来的字节相同，两个身份头在，POST 的请求体一个字节不差。
- 看守（用生成的单元里的命令行直接跑，没有装进 systemd）：`docker kill` 了 `front` 和桥，5.5 到 5.9 秒后两个都在跑，6 秒左右请求又得 200（跑了两次）；桥的地址被别的容器占了、桥换了地址的那一次，看守的一行是 `forget+stop+start`，请求在 13 秒左右恢复，网关没有死留在旧地址上。
- `layout` 和 `config` 在装好的池上再跑一遍：CA、各叶子证书、桥的证书、`.env`、`config.yaml`、生成的 front 和桥的配置一字节不变；`status` 回读 200。

### 入口池在真机上（2026-12-02）

同一天装到了出站池所在的那台机器上，池的根是 `pools/ingress`，项目名 `idp-gateway-pool-ingress`，后面是一个替身应用（套件的 `standin.py`，明文，自己一个 docker 网络，只有桥够得着），签发者是那台机器上的 Gatekeeper，JWKS 由 `jwks` 服务同步（两把密钥），公网名字 `api.idp.xyz`。部署之后可重复做的检查见 [tests/acceptance/ingress-host/README.md](../../tests/acceptance/ingress-host/README.md)。

- 第一次发布的结局是 `RESTORED`：发布器的摘要没有给路由级 `jwtAuth` 的密钥列表排序，签发者有两把密钥才显出来。池留在只有回读路由的配置上，`front` 没有起来。修在 `7607fb6`（[ADR-0027](../../docs/adr/ADR-0027.md)「头一次上真机时撞到的」）；换上修过的 `gateway-control` 之后再发布是 `ACTIVE`。
- `install.sh` 这一次是以 root 跑、池的账号另是一个，`JWKS_URL` 给了：这两样本机的演练没有覆盖，在这里头一次走通。
- 经 `https://api.idp.xyz`（宿主机 nginx 的一个站点，原样转给池的 `front`），用 Gatekeeper 签给一个只登记了这一个受众的客户端的令牌，`install/smoke_ingress.py`：没带令牌 401；带令牌，精确路径、模板路径、末尾带斜杠的 POST 各 200；点段、编码的斜杠、没登记的方法 404（网关的 `route not found`）；没登记的前缀、不带斜杠的前缀 404（`front` 的）；出站受众的令牌 401。替身应用看到的是去掉前缀的路径、桥设的 Host、两个身份头，没有 `Authorization`（这个后端是 `STRIP`）。从机器之外不带令牌是 401，证书校验通过；`/standin/../nosuch/…` 原样发是 404。
- 两个单元由包里的 `mkunits.py` 在机器上生成并启用。真的 systemd 下看守在 5 秒内把被杀掉的 `front` 和桥起了回来，随后请求又是 200。
- 没有做：重启那台机器；桥后面的应用重启；更多的后端；任何产品应用。请求体在那台机器上到没到齐没有核对（替身的记录里我没有读到正文长度）。都不是验收通过。

**带上限流服务（2026-12-02）。** 同一天（UTC；那台机器的本地时间已是 12 月 3 日凌晨）把出站池所在那台机器上的入口池从不带限流服务的包（`a4da2c6`）升到了带的（`1cc0ec5`），后面仍然只有那个替身应用。**这不是验收通过**，也不是压测。

- 先在开发机上把这条升级的路演练了一遍（仓库外的程序）：旧包装的池在跑着，换新包，`site.env` 加 `LIMITS_FILE`，规格加 `pool.limiter`，`layout`、`config`、`start`。池里原有的容器都没有重启，原有的证书、私钥和会话密钥没有变（`pki/` 里只多了限流服务的一张，`ca.srl` 变了）。升级当中每 0.25 秒打一次的调用方看到约 1.3 秒的 503（两遍：4 个和 6 个），然后恢复。也就是：给一个在跑的池加上限流服务，有一秒多的中断。
- 真机上：停看守，换包，`layout`、`config`、`start`（11 秒），用 `mkunits.py` 重做两个单元（加 `gateway-limiter.yml` 和 `--tend-pinned gateway-limiter`），起看守。原有的容器都没有重启，多了 `gateway-limiter` 一个。另外两个出站池没有动，回读口都是 200，单元都是 active。
- 限额文件是 `limits.example.json` 原样（起步值）。在那台机器上对着池的 `front`：没有令牌 401；有效令牌 200；同一个调用方一下子发 60 个请求，20 个 200、40 个 429，429 带 `Retry-After: 1` 和 `X-Idp-Reason: RATE_LIMITED`；3 秒之后又是 200。限流服务的日志是 22 条放行、40 条被 `per-caller` 拒绝，记的主体是那个客户端的 id，后端是 `standin`。网关的访问日志行里有 `subject_ref`，`limit_decision_id` 对得上限流服务的一条决定，没有令牌。
- 真的 systemd 下的看守：杀掉限流服务的容器，1.0 秒时请求是 503，4.1 秒时又是 200（一次）。
- 经公网 `https://api.idp.xyz` 的 `smoke_ingress.py` 九项与启用之前一样。
- 没有做：每个后端的总量在真机上没有打到（要一百个以上的并发调用方）；`match` 规则、运行中换限额文件在真机上没有做（开发机上做了）；限流服务换了地址之后的恢复在真机上没有做；重启那台机器；任何产品应用。退回不带限流服务的做法写在那台机器的 `README.md` 里，没有试过。

### 接上第一个真的应用（OpenAPI 生成路由、加到在跑的池、退回）

接了 gateway-fabric 的池现在先看[接一个应用](#接一个应用app-命令)；这一节是手写路由的做法和量过的数。

2026-12-21 在开发机上演练过，**这不是验收通过**，也没有碰真机。要回答的是：一张真应用大小的路由表（377 条路径、472 个操作的 OpenAPI 文档，选出其中 129 条路径、158 个操作）以前只被编译过，从来没有发布到真的二进制上、也没有经 front 服务过；现在发布了、服务了。演练是 `tests/integration/ingress/add_backend_rehearsal.py --openapi <文档> --work <目录> [--route-timeout 30s]`：用本工作树编的包，按上面的步骤装一个像真机那样的池（一个 `standin` 后端 STRIP、限流服务带 `limits.example.json`、签发者的 JWKS 三把密钥、请求头与正文走 OTLP 第二阶段且 `gateway-logd` 在跑、看守用 `mkunits.py` 生成的命令行直接跑），每 0.25 秒打一次 `standin` 的路由，再加后端 `myshop`（`PRESERVE`，受众 `myshop-api`），量，回退，去掉。应用的替身是 `tests/integration/ingress/myshop_standin.py`：明文 HTTP、自己的 docker 网络、只有桥够得着；它自己验令牌（RS256、签发者、受众 `myshop-api`，不对答 401 JSON），按 FastAPI 的规矩答 404、405，和「注册时带斜杠、请求时不带」的 307（`Location` 取自 `Host`）；另有一条路径答几 MiB 的 JSON、一条答 `Set-Cookie` 与 `Location`、一条按请求睡几秒。OpenAPI 文档是别的项目的文件，只读，不在仓库里。跑了三遍：第一遍脚本自己的三项检查没过（看守的计数方式、回滚输出的解析，都是脚本的错，已改）；后两遍（`--route-timeout` 缺省的 9s 和 30s）31 项检查全过。下面的数字取这三遍的范围。

**1. 生成路由：`install/mkroutes.py`。**

```bash
python3 install/mkroutes.py --openapi <openapi.json> --backend myshop \
    --spec $INGRESS_SPEC --out $INGRESS_SPEC.new \
    --include /api/v1 --exclude-prefix /api/v1/admin --exclude-prefix /api/v1/users --exclude-segment admin \
    --report /tmp/myshop-routes-report.json
```

- 后端 `myshop` 要先写在规格的 `backends` 里（脚本只写它的 `routes`，不发明后端的任何字段，没有就退出码 2）。它的 `routes` 整批换成新生成的，别的后端的路由和规格的其余部分一个字节不动（演练里用测试核对过）；规格的写法（缩进 1/2/4、结尾换行）要能被原样复现，否则拒绝、不替人重排整份文件（`--reformat` 明说同意）。结果写到 `--out`，要原地改就指向同一个文件（先备份）。
- 选择：`--include`、`--exclude-prefix` 按段匹配（`/api/v1/ord` 不是 `/api/v1/orders` 的前缀），`--exclude-segment admin` 去掉任何一段是 `admin` 的路径（`/api/v1/membership/admin/tiers` 也在内），`--exclude-regex` 兜底。myshop 的文档按上面这条命令选出 129 条路径、158 个操作（225 条在 `/api/v1/admin` 下、3 条在 `/api/v1/users` 下、7 条中间有 `/admin/`、13 条不在 `/api/v1` 下：`/`、`/ping`、`/health`、`/media/files/{key}`、9 条 `/auth/…`）。
- 路由字段：`intent_id`、`route_id` 由后端 key、路径名字和路径原文 SHA-256 的前 8 位确定地得出，只取决于这一条路径：文档里增删别的路径不改它（测试核对），两条路径撞了前 8 位就拒绝；`allowed_methods` 是这条路径上 OpenAPI 写了的、编译器收的方法，固定顺序；`--api-asset-ref`（缺省 `apiasset:idp-gateway/<key>/v1`）、`--authz-profile`（`public-oidc-jwt-v1`）、`--approval-ref`（缺省 `APPROVAL-PENDING-<KEY>`，和规格里已有的占位同一个写法，真的审批号要所有者给）、`--policy-bundle-ref`（`policy:ingress-standard-v1`）、`--transport` 可改。同样的输入得到同样的字节，路由按 `logical_path` 排序。
- 表达不了的路径：根路径 `/`、空段、模板不是整段（`{a}.json`）、字面段里有 `[A-Za-z0-9._~-]` 之外的字符、同一后端同一方法下形状相同的两条（只留排序在前的）。默认被选中的路径里只要有一条这样的，**一条都不写**，退出码 3，每条写明路径和原因；`--skip-inexpressible` 把它们跳过、逐条列出，写其余的。被选择规则排除的按规则分组数出来，`--report` 里逐条有。编译器不收的方法（`TRACE`）跳过并列出。模板名按编译器的 `[a-z][a-z0-9_]{0,31}` 规整（`{itemId}` 写成 `{itemid}`），只发生在规格里，不改调用方发的路径。退出码：0 写了，2 输入有问题，3 没写。
- 全部 377 条路径都选（不排除任何东西，`--skip-inexpressible`）：只有 `/` 被拒，其余 376 条路径、471 个操作写出来，`compile` 与 `ingresscheck.py` 都过。
- 这张表里**不要期待**的东西：调用方的路径参数值只能是 `[A-Za-z0-9_~-][A-Za-z0-9._~-]{0,127}` 一段（编译器的模板段）：含 `@`、空格、百分号编码、斜杠的值得到网关的 404（`route not found`），**这一条对真的 myshop 没有试**（演练的参数值是 `42`、`rehearsal-<n>`）；`/media/files/{key}` 这样的路径如果 `key` 可以带斜杠就走不通。OpenAPI 里没有写的方法没有登记：浏览器的 CORS 预检（`OPTIONS`）如果由应用的中间件应答，OpenAPI 里不会有它，经网关得 404，**没有试**。

**编译、原生校验。** 同一份规格（从池里 `control/ingress-spec.json` 那份出发，带 OTLP 段）：业务 API 一选（158 个操作）`gateway-control compile` 用时 0.02 秒，写 162 条路由（每个方法一条，加 `standin` 的 4 条）、快照 319 KB；全选（471 个操作）0.04 秒、475 条、927 KB。`install.sh config` 不带 `--agentgateway`，所以没有原生校验（本来如此），发布时由真的网关去读。**`gateway-control compile --agentgateway <二进制>`（原生校验）对这张表不能用：锁定的 1.7.0 的 `--validate-only` 在配置有 43 条以上带 `extAuthz` 的路由时不返回（进程睡着、不占 CPU），compile 的 30 秒超时把它杀掉，得到 `REFUSED / NATIVE_VALIDATION_FAILED / signal: killed`；42 条以内 0.04 秒就过。** 同一份配置交给真的网关启动（不是 `--validate-only`）是好的，就绪口立刻 200，发布也成功（下面）。把 `extAuthz` 从路由上拿掉，`--validate-only` 就不挂。所以大路由表只有「编译（无原生校验）加真的发布」这一条路；`tests/contracts/test_mkroutes.py` 的原生校验用例用 42 条以内的小表。`gateway-fabric` 对出站池的 `fabric` 步骤带原生校验，出站池的路由远不到这个数，没有量。

**2. 规格里写的后端和 `bridge.json`。** 演练用的（myshop 真机上是 `myshop-api-1`，网络 `myshop_default`，别名 `api`，容器端口 8000；这里的值是要所有者核对的，不是我对真机的了解）：

```json
{ "key": "myshop", "backend_service_ref": "service:idp-gateway/myshop", "hostname": "myshop.ingress.idp.test",
  "audiences": ["myshop-api"], "caller_token": "PRESERVE", "upstream_host": "backend-bridge.idp.test", "upstream_port": 9443,
  "upstream_tls": "VERIFY_REQUIRED", "upstream_sni": "myshop.bridge.idp.test", "route_timeout": "9s", "max_request_body": "16m" }
```

```json
{ "key": "myshop", "server_name": "myshop.bridge.idp.test", "upstream": "api:8000", "host_header": "myshop.example", "network": "myshop_default" }
```

**真机上要与演练不同的三处**（2026-12-21 只读地看过真机和 myshop 镜像里的代码之后定的）：

- `bridge.json` 的 `upstream` 写容器名 `myshop-api-1:8000`，不写别名 `api:8000`：桥会接进每个应用的网络，Docker 的解析器在桥所在的所有网络里找名字，`api` 这样的 compose 服务别名在第二个应用接上时多半重名；容器名在整台机器上唯一。
- 后端加 `"forward_request_headers": ["x-idempotency-key", "x-request-id"]`：myshop 的幂等中间件读的是 `X-Idempotency-Key`（不是默认名单里的 `idempotency-key`），请求号读 `X-Request-ID`；不加，带幂等键的写请求到了应用就没有键。`X-Tenant-ID` 不放：myshop 的租户取自令牌，头与令牌不一致它答 403。
- `host_header` 写公网名字 `api.idp.xyz`：myshop 只在匿名请求上按 `Host` 映射租户，经网关的请求都带令牌；写一个不在它映射表里的真名字即可。

`max_request_body` 的 `16m` 是演练里的取值，不是 myshop 的需要（只开业务接口时没有上传，真机上写 `2m`，与站点的 `client_max_body_size 2m` 一致）；宿主机 nginx 站点的 `client_max_body_size` 要不小于所有后端里最大的（`ingresscheck.py` 会打印）。**演练时 `route_timeout` 超过 10 秒没有用，2026-12-21 已改（ADR-0034 决定 1，见上面「超时」）：** 当时 front 对每个后端写死 `proxy_read_timeout 10s`，桥 15 秒，所以演练里 `route_timeout: 30s` 的后端，睡 12 秒的请求在 10.0 秒得到 front 的 HTML `504 Gateway Time-out`、网关的记录没有 `status`；`route_timeout: 9s` 时同一个请求在 9.0 秒得到网关的 `504`、正文 `request timeout`；睡 5 秒的两种都是 5.0 到 5.1 秒的 200。现在 front 和桥按各后端的 `route_timeout` 往上取，`route_timeout: 30s` 的后端睡 12 秒是 200，睡得比 30 秒久是网关在 30 秒答的 `504`（入口套件 IN-61，`route_timeout: 16s` 的后端）；规格没有变的后端，生成的文件与以前相同。

**3. 在宿主机上加。** 接了 gateway-fabric 的池用[接一个应用](#接一个应用app-命令)那条命令，应用的路由由 Fabric 发布，第 1、2 节的手写路由用不着。下面是没接 Fabric、路由手写的池的做法。

1. 备份 `$INGRESS_SPEC`、`bridge.json`、`site.env`；`docker network ls` 里要有应用的网络，应用容器要在上面、带上 `bridge.json` 写的别名；记下 `gateway-control releases --history-dir $ROOT/pool/history --pool <POOL_NAME> --config-dir $ROOT/pool/config` 的最后一个编号（回退要用）。
2. 在规格里加 `myshop` 的后端项，`bridge.json` 加它的一项；跑第 1 节的 `mkroutes.py`，把 `.new` 换成 `$INGRESS_SPEC`；`install/ingresscheck.py $INGRESS_SPEC bridge.json` 要过。
3. 按「加后端、改请求体上限」做。单元不用重做（叠加文件的文件名没变）。
4. 之后核对：发布结局 `ACTIVE` 且历史多一条；`docker compose ps` 里原有的容器都在，重建的只有桥和 front；看守几个看都是 `whole`、最近一次对账 `IN_SYNC`（`curl http://127.0.0.1:<KEEPER_METRICS_LISTEN>/metrics`）；经 front 用有效令牌打 `/myshop/…` 的几条路由，用 `standin` 的令牌打 `/myshop/…` 得 401；`standin` 的路由照常 200；限流服务的日志里 `backend` 是 `myshop`。

**4. 退回。** 两种，不是一回事。

1. 退回到加之前的那一条发布（要快、网关马上不再服务 myshop 的路由；看守先停）：

   ```bash
   $ROOT/bin/gateway-control rollback --history-dir $ROOT/pool/history --pool <POOL_NAME> --to <加之前的编号> \
       --config-dir $ROOT/pool/config --read-back 127.0.0.1:<READBACK_PORT> --read-back-name egress-gateway.idp.test \
       --tls-cert $ROOT/pki/publisher.crt --tls-key $ROOT/pki/publisher.key --tls-ca $ROOT/pki/ca.crt --note 'back before myshop' \
       --image <GATEWAY_IMAGE> --staging-name <POOL_NAME>-scratch --staging-publish 127.0.0.1:<STAGING_PORT> --staging-container-port 8443 \
       --staging-tls-dir $ROOT/control/tls --staging-work-dir $ROOT/control/work --compose-project <POOL_NAME>
   ```

   它只换网关里的配置，不动盘上的规格、快照、`bridge.json`，也不动 front 和桥：`/myshop/…` 得到网关的 404。**所以它是应急的，不是做完的**：盘上还是带 `myshop` 的，下一次 `layout`、`config`、`start` 会把它发布回去；接着要做第 2 条。
2. 去掉后端（做完）：规格和 `bridge.json` 换回加之前的备份（或删掉 `myshop` 的后端项、路由和桥的那一项），看守停着，`layout`、`config`、`start`，起看守。桥不再接应用的网络、证书里没有 `myshop` 的名字，`/myshop/…` 得到 front 的 404。应用的容器、网络和历史发布不动，不在这里删。

**在开发机上量到的**（三遍的范围；`start` 是 `install.sh start` 全部用时，含重建桥和 front）：

- 加：`layout` 0.23–0.26 秒、`config` 0.05 秒、`start` 10.5–11.2 秒（没有 myshop 时池第一次 `start` 是 10.3–10.6 秒）；发布 `ACTIVE`，历史多一条（第 2 号）；重建了桥（多接了应用的网络）和 front，`confirm`、`egress`、`place` 是一次性容器，重新跑了一遍，别的没动。**每 0.25 秒打 `standin` 路由的调用方：一个 503（桥重建，开始后 0.7–0.9 秒）、一个连接被重置（front 重建，开始后约 8.7–9.4 秒），其余都是 200**（每遍 64–67 个探测）。和「加后端」那一段的说法一致。
- 发布后：`/config_dump` 1.31 MB，经回读口读一次 0.012–0.015 秒；发布器的摘要（`PublishedDigest`）连读 10 次一样，三把密钥的 JWKS 也一样（有三把密钥是过去出过错的条件）。网关容器内存：加之前 19–20 MiB，发布完 39–72 MiB，一轮请求之后稳定在 57–88 MiB（每遍不同，没有查为什么）；杀掉容器、看守起回来之后 45–48 MiB。看守从加完到杀容器之前的 80 秒里，每 5 秒读一次它的 `/metrics`（17 个样本）：池 `whole`、最近一次对账 `IN_SYNC`、没有一次「看」失败，没有例外。看守每 5 秒看一次、每 60 秒对一次账（`idp_gateway_keeper_reconcile_interval_seconds`），没有对账次数的计数，所以这里只能说「每个样本上最近一次对账都是 `IN_SYNC`」，说不出对了几次账；看守的日志只在状态变化时写一行，不是每个周期。
- 杀掉网关容器：看守把它起回来，经 front 打 `/myshop/…` 从杀到再得到 200 用了 3.0、4.5、6.2 秒（其间 502）；起回来的配置是同一份（摘要相同，1.31 MB）；容器没有重建，是重启。
- 经 front 打 `/myshop/…`，用有效令牌（受众 `myshop-api`，三把密钥都签过，请求用不同的 `sub` 和三个租户）：158 个操作每个一次，**全部 200**，应用收到的：路径是去掉 `/myshop` 的原样（查询串 `?rehearsal=<n>&tag=a%20b` 一字不差）、`Authorization` 的 SHA-256 与调用方送的字节一致（应用自己验了签名，所以没被改）、Host 是桥设的 `myshop.example`、`x-idp-verified-subject` 与 `x-idp-verified-tenant` 是令牌里的、请求体长度和 SHA-256 一致（JSON 请求体带中文；没有别的内容类型的操作）。没带令牌、`standin` 受众的令牌、别的密钥签的令牌：都是 401（`authentication failed`），应用什么也没收到；`rk1`（三把里的第一把）签的令牌 200。管理路径（`/api/v1/admin/history/recent`）、`POST /auth/login`、`GET /health`、`GET /myshop/`、没登记的方法（对只登记了 GET 的路径发 DELETE）、带斜杠的路径去掉斜杠（`/myshop/api/v1/addresses`）：都是 404，正文 `route not found`，应用什么也没收到。
- 应用答的 `Set-Cookie` 和 `Location`：演练时**调用方都收不到**（网关的 `responseHeaderModifier` 去掉它们）。之后定下（ADR-0034 决定 2、3，见上面）：`Set-Cookie` 永远去掉；`Location` 按后端选，`response_location: PREFIX_PATH` 的后端由 front 校验并加 `/<key>` 前缀；默认仍是去掉。myshop 的接口自己不设 `Location`（查过它的代码），所以真机上没有变化。依赖 `Set-Cookie` 的登录经这个入口不通，这是定下的，不是缺陷。
- 4 MiB（3.76 MiB）的 JSON 应答：0.03 秒，到调用方时一字节不差（SHA-256 对）。
- 限流：限流服务的判定日志里这批请求的 `backend` 全是 `myshop`（161 条 `ALLOW`；`standin` 探测的另算）。同一个调用方不停顿连发 60 个：21–22 个 200、38–39 个 429（`Retry-After: 1`，正文 `RATE_LIMITED`），用时 0.2 秒，应用只收到那 21–22 个；另一个调用方紧接着 200。与限额文件写的（突发 20，每秒补 10）一致。
- 记录：这段时间里经 front 发的 `/myshop/…` 请求（474 个，含被拒的、429 的、被 front 或网关掐掉超时的）每个在天文件里一行、在 `bodies` 文件里恰好一行（`req_id` 各不相同）；front 在 10 秒掐掉的两个请求，天文件里那一行没有 `status`（网关写它时调用方已经走了；这是改动之前的情形，现在 front 等得比网关久，见上面「超时」）。Authorization 在记录里是头和载荷原样、签名换成 `****`（ADR-0033 的设计）：473 行如此，没带令牌的一行没有；明文头里没有 Authorization。约 1130 个演练里签的令牌的签名段，在池目录、`gateway-logd` 的目录、看守日志、所有容器日志里一次都没出现（79 个文件、11 个容器日志）。
- 加的开销：200 个顺序 GET（持久连接，间隔 12 毫秒，避开每个后端每秒 100 个的总量限额；令牌每个请求不同，避开每个调用方的限额），直连替身对经 front：`standin` p50 3.2–3.6 毫秒对 5.6 毫秒、p99 5.4–6.3 对 8.2–9.0；`myshop` p50 3.5–3.7 对 5.8–6.3、p99 5.0–6.2 对 8.3–10.0；多出 p50 2.0–2.9 毫秒、p99 2.0–5.0 毫秒。这一段含限流服务那一跳。第一遍的这一项作废：替身写头和正文是两次写、持久连接上等 40 毫秒的延迟确认，已经给两个替身设了 `TCP_NODELAY`。
- 慢的后端：演练时 10 秒（front）或 `route_timeout`（网关）截断，5 秒的 200；现在按 `route_timeout` 由网关截断（见上面「超时」）。
- 回退到加之前的那一条（下面第 4 节第 1 条的命令，看守停着）：1.8–1.9 秒，历史多一条 `rollback`（第 3 号）为 `ACTIVE`，容器一个没动；之后 `/myshop/…` 得 404（`route not found`，是网关答的；front 里的前缀和桥里的 `myshop` 还在），`standin` 200。再起看守：15 秒后 `/myshop/…` 仍是 404，看守的对账是 `IN_SYNC`：看守跟的是 `$ROOT/pool/config` 里在用的配置，不是 `control/snapshots/pool.yaml`，所以回滚不会被看守撤销；但盘上的规格、快照、`bridge.json` 还是带 `myshop` 的，下一次 `layout`、`config`、`start` 会把它再发布出去。
- 去掉后端（规格和 `bridge.json` 换回加之前的字节，`layout`、`config`、`start`）：`start` 9.1–9.2 秒，发布 `ACTIVE`（第 4 号）；重建桥和 front，别的没动；桥现在只接 `standin` 的网络；桥的服务端证书的名字里 `myshop.bridge.idp.test` 没了；`/myshop/…` 得 404，是 front 的 nginx 页面（前缀没登记）；`standin` 的调用方又是一个到两个 503 加一个连接重置。历史、`bridge-tls/` 里的文件、应用自己的容器和网络都还在，没有删除 myshop 的东西；盘上没有 myshop 的证书文件（`bridge-tls/` 只有 `ca.crt`、`server.crt`、`server.key`）。

**没有验证的。** 真的 myshop（它的令牌的样子、角色与租户的取法、真实的接口行为）；真机上的任何一步（包括 `myshop_default` 网络和别名是否像上面说的、桥接入第二个应用网络时宿主机的情况）；路径参数的特殊值和 CORS 预检（上面）；真机上的 nginx 站点对大请求体和长请求的限制；加和去掉时的 503 与连接重置在真机上的数；`mkroutes.py` 对别的应用的文档（只用了 myshop 的文档和一份合成的小文档）；回滚时 `--compose-project` 之外的 `--with-restart`；网关内存的几个数字为什么每遍不同；把 `myshop` 以外的第二个应用接上。

**真机上（2026-12-21，仓库所有者同意后做的；不是验收通过）。** 入口池接上了 myshop 的业务接口：129 条路径、158 个操作（不开管理接口、`/api/v1/users`、本地登录 `/auth/*`、健康检查），公网地址 `https://api.idp.xyz/myshop/<myshop 自己的路径>`。myshop 的容器、它的站点 `myshop.bonciel.cn` 和它的配置一处没动。

- 做法：规格用开发机上的 `mkroutes.py` 从真机取来的 OpenAPI 文档生成（与上面第 1 节同一条命令），后端项和 `bridge.json` 按上面「真机上要与演练不同的三处」写；装机包没有换（仍是 `a0024aa`，`install.sh` 没有变）。备份 `/root/backup-before-myshop-20261221-165344.tgz`，两份输入另留了 `*.before-myshop`。停看守，`layout` 0.7 秒、`config` 0.1 秒（`COMPILED`，162 条路由）、`start` 13.4 秒，起看守。发布第 16 号 `ACTIVE`；重建的只有桥（多接了 `myshop_default`）和 front，网关容器没有重启；看守 `whole`、`IN_SYNC`；网关容器内存 17 MiB 变成 36 MiB。
- 调用方：生产 Gatekeeper 的沙箱租户下建了 `myshop-check-caller`（只登记受众 `myshop-api`，所有者对这一次写点了头；凭证在机器上 `secrets/gk-client-myshop-check.json`）。它的令牌带的是沙箱租户，在 myshop 里是一个空租户。
- 只用读请求核对：41 个不带路径参数的 GET，先直连 myshop（`127.0.0.1:8099`）再经 `https://api.idp.xyz/myshop`，**状态码 41 个逐个相同**（200 三十个、400 四个、403 两个、404 两个、500 三个），其中 30 个正文逐字节相同，另 11 个是长度相同的错误正文（带各自的请求号）。myshop 认这枚 M2M 令牌：`/api/v1/auth/me` 答的 id 就是客户端 id。那三个 500（`/api/v1/workspace/recents`、`saved-views`、`watchlist`）直连也是 500，是 myshop 对这种调用方的行为，不是网关的。经网关的中位用时 34 毫秒（含公网 TLS），直连 10 毫秒。
- 拒绝：没有令牌 401；替身受众的令牌打 `/myshop/…` 401；myshop 受众的令牌打 `/standin/…` 401；管理路径、`/health`、带斜杠的路径去掉斜杠都是 404 `route not found`。替身的九项冒烟（`smoke_ingress.py`）与以前一样。
- 记录：这 46 个请求在天文件里各一行，`bodies` 文件里各恰好一条；记下的 `Authorization` 都以 `.****` 结尾，明文头里没有它；当天的记录文件和入口池七个容器最近三小时的日志里，完整的三段令牌 0 个。限流服务的判定里 `backend` 是 `myshop`（42 条）。
- 装完空闲 230 秒：logd 的 `otlp_records`、`otlp_requests`、`kept`、`bodies_kept` 都没有涨，只有 `dropped.read_back` 涨了 8（万邦池旧配置每分钟两条）；也就是配置变成 1.31 MB 之后，看守每分钟的回读仍然没有被记。看守 `whole`、`IN_SYNC`，网关容器 34 MiB。
- **没有量到的**：加的过程中替身路由的调用方看到了什么。我放的探测因为替身凭证文件的形状（`client` 下一层）没有取到令牌，一行也没有写；演练里是一个 503 加一个连接重置。入口池那时没有真实流量。
- 没有做的：任何写请求（建单、加购物车）；带路径参数的 28 个 GET；真的外部调用方；限额仍是起步值；压测。退回照上面第 4 节：应急回滚到第 15 号，做完的去掉是把两份 `*.before-myshop` 换回去再 `layout`、`config`、`start`。

**真机换成包 `f1d3ad9`（2026-12-21 晚，仓库所有者说「修完后宿主机也换成新包」；不是验收通过）。** 接 myshop 时查出的三处修了之后（大路由表的原生校验分轮，[ADR-0016](../../docs/adr/ADR-0016.md) V1.5；超时只写一处、`Location` 按后端选，[ADR-0034](../../docs/adr/ADR-0034.md)），真机的包从 `a0024aa` 换成 `f1d3ad9`。

- 与上一个包相比变了的只有 `gateway-control`、`gateway-fabric` 两个二进制和四个装机脚本（`install.sh`、`mkfront.py`、`mkbridge.py`、`ingresscheck.py`），多一个 `mkroutes.py`；logd、控制台和页面逐字节相同，没有跑 `ops`。
- 做法：入口池和顺丰池各自停看守、`layout`、`config`、起看守；万邦池（由 Fabric 发布）停看守、`layout`、`config`、重启 `gateway-fabric`、起看守。没有跑 `start`。
- 换之前和换之后比过：三个池 `deploy/`、`control/`、`pool/config`、`fabric/`、证书目录下的文件摘要逐个相同（新的 `mkfront.py`、`mkbridge.py` 对真机现在的规格写出的 front 和桥的配置与旧脚本写的一个字节不差，新编译器编出的快照摘要也相同）；23 个容器的编号和启动时间没变；没有新的发布；万邦的代次和在跑的配置没变；三个看守 `whole`、`IN_SYNC`。
- 换完：入口九项冒烟、myshop 的读接口与三种拒绝、万邦和顺丰的冒烟都与以前一样。用新的 `gateway-control` 和机器上锁定的二进制对入口池现在的规格做原生校验：`COMPILED`、`native_validated: true`、`native_rounds: 7`、3.7 秒，摘要与在跑的快照相同。
- 换完空闲 230 秒：logd 的 `otlp_records`、`kept`、`bodies_kept` 没有涨，没有 `otlp_rejected`，只有 `dropped.read_back` 涨了 8（万邦池旧配置每分钟两条）；三个看守仍是 `IN_SYNC`，池的状态与换之前仍然逐项相同。
- 现在的两个入口后端都没有用到新字段（`route_timeout` 都是 9 秒，没有 `response_location`）。**把某个后端的 `route_timeout` 改到 10 秒以上时，宿主机站点 `api.idp.xyz` 的 `proxy_read_timeout`（现在 15 秒）要一起改到大于 `ingresscheck.py` 打印的值。**

**真机再换成包 `9086a58`（同日夜里，仓库所有者说「三处小尾巴也改掉，不要遗留」「改完后宿主机也换成新包」）。** 与 `f1d3ad9` 相比只有 `gateway-control`、`gateway-fabric` 两个二进制不同：分轮校验被拒时报错里的数字写对了（每轮至多 24 条，原因是锁定的二进制超过 42 条不返回）；`compile --agentgateway` 给相对路径也找得到二进制（以前因为校验在临时目录里跑而找不到）。做法与上一次相同（三个池各自停看守、`layout`、`config`、起看守，万邦另重启 `gateway-fabric`，没有 `start`），换完文件摘要、容器、发布历史与换之前逐项相同，三个看守 `IN_SYNC`，四组冒烟与以前一样；在机器上用相对路径给锁定的二进制，对入口池现在的规格做原生校验：`COMPILED`、`native_validated: true`、7 轮，摘要与在跑的快照相同。换完空闲 230 秒：logd 的记录计数没有涨，只有 `dropped.read_back` 涨了 8（万邦池旧配置），池的状态仍与换之前逐项相同。

## 证书续期

池里的叶子证书一年到期，**没有东西自动去续**。控制台在到期前 30 天起提醒，池页列着每一张还剩几天。`layout` 只补缺的，快到期的它不管。续期是单独的一步，只动证书：二进制、compose 文件、快照、发布历史、限额、封禁都不碰。

```
install.sh <site.env> certs                     # 只看：每一张还剩几天
systemctl stop <POOL_NAME>-keep.service         # 看守开着时下一步会拒绝（退出码 3）
install.sh <site.env> certs-renew               # 不到 30 天到期的都重签；要提前换：certs-renew 400
systemctl start <POOL_NAME>-keep.service
install.sh <site.env> certs                     # 再看一眼
```

一个池一个池地做，每次做完在控制台的池页上看过再做下一个。`certs-renew` 依次做这些：

1. 在旁边的临时目录里签好新的一对：身份、DNS 名、用途照旧证书抄，私钥重做，CA 不变。核对证书与私钥是一对、是这个池的 CA 签的。到这里池里什么都没有动。
2. 旧的一份留在 `$ROOT/pki-before-<时间>/`（`0700`），新的换进 `pki/` 和各处的副本。
3. 用到它们的容器**一个一个**重启（入口池：限流服务、桥；出站池：`gateway-authz`、`pdp-mtls`，顺丰另有签名器），`egress forget`，最后重启网关。新旧证书是同一张 CA 签的、身份相同，所以换到一半时两边仍然互认。
4. 连到每个口上，核对对外出示的就是磁盘上的那一张，不是就以非零退出。

**中途断了**：重跑同一条。它看每个容器启动之后证书有没有换过，没重启的接着重启，不会再签一次。**换回旧的**：`install.sh <site.env> certs-restore $ROOT/pki-before-<时间>`，同样的换法，看守同样要先停。确认没问题之后把那个目录删掉，里面有私钥。

- 看守和 `gateway-fabric` 是宿主机上的进程：看守在最后一步起来时读到新的；`gateway-fabric` 不用重启，下一次握手就读新的（演练里核对过）。Fabric 还有没结局的发布时 `certs-renew` 拒绝。
- **不在里面的**：池的 CA（五年）、运维控制台客户端 CA、控制台自己的客户端证书（`ops` 会续，见「加一个查看者、换客户端证书」）、Fabric 的客户端证书（私钥在 Fabric 那边，要它重交请求，见「接上 gateway-fabric 的池」）。`certs` 会把后两类里这个池看得到的也列出来。
- 装在机器上的包比这一步旧时，把新包解开放在旁边，用新包里的 `install/install.sh` 跑这几条就行，不用先 `layout`。

**演练过的**（开发机，2026-12-22，`tests/integration/bodies/cert_renewal_rehearsal.py`；真的 `install.sh`、docker、看守，每 0.25 秒一个请求）：

| 池 | `certs-renew` 用时 | 其间没有答 200 的时间，几次演练里 | 是什么 |
|---|---|---|---|
| 入口池 | 7 秒 | 0.8 到 1.8 秒，分两段 | 限流服务重启时 503，网关重启时 502 |
| 顺丰 | 13 秒 | 1.5 到 2.0 秒 | `gateway-authz`、`pdp-mtls`、签名器重启时 503，网关重启时 502 |
| 万邦（接 Fabric） | 7 到 9 秒 | 1.0 到 1.8 秒，分三段 | 同上，没有签名器 |

时间是按 0.25 秒一次的探测推的，机器忙的时候会长一些；换回旧的（`certs-restore`）没有更长。

三种池都核对了：每个口换之前和之后出示的序列号，都换成了新的；发布历史和池里别的文件一字不差；控制台的证书在操作员口上仍被接受；换到一半停下再跑能做完；`certs-restore` 之后每个口又是原来那一张；接 Fabric 的池续完之后再发布一次是 `ACTIVE`。**没有做过的：** 真机（root、systemd）；带着在途的长请求；已经过了期的证书（演练里的都没有到期，用 `400` 天提前换的）。

## 接上 gateway-fabric 的池

2026-12-03 决定：两个出站池的路由由 API Fabric 经 `gateway-fabric`（[ADR-0020](../../docs/adr/ADR-0020.md)）发布，先接万邦速达。网关一侧改的是宿主机的安装，Fabric 一侧只配置 Fabric。下面的步骤与数字在开发机上演练过（仓库外的程序，包用 `BUNDLE_FROM_WORKTREE_PATHS=deploy/install make-bundle.sh` 从工作区编；一个万邦形状的池和一个顺丰形状的池并排，承运商和 Gatekeeper 的 PDP 用替身，Fabric 的 worker 用一个在 docker 网络里的 Python 客户端），**不是验收**。

**是什么。** `gateway-fabric` 在宿主机上，用池的账号（`RUN_USER`）跑，听 Fabric 的 mTLS；它把目录里的意图编成网关配置，经池的发布器证书发布到池里（热换，网关不重启），再原子换上 gateway-authz 读的登记表并等它报出新版本。一个进程一个池一家承运商；两个池各一个进程、各一个地址。

**site.env。** 写了 `FABRIC_LISTEN` 就是声明这个池接 Fabric，下面几项都要写，没有默认值（说明在 `site.env.example` 末尾）：`FABRIC_LISTEN`（Fabric 的 compose 网络在宿主机上的网关地址加端口，不要 `0.0.0.0`）、`FABRIC_TARGET_ID`（Fabric 登记目标后给的 `fabric-target:…`，所以先在 Fabric 登记、再写）、`FABRIC_SERVER_NAME`（本池 gateway-fabric 服务端证书的 DNS 名，每个池不同，**不要从 `pool.name` 推**：两家的池的 `pool.name` 都是 `egress-test`）、`FABRIC_IDENTITY`（`spiffe://idp.xyz/fabric/publisher`；新身份一律在信任域 `idp.xyz`，2026-12-03 定，install.sh 拒绝别的信任域，池里已有的身份与 `*.idp.test` 别名暂时不动）、`FABRIC_AUTHZ_PORT`（gateway-authz 在本机回环上的口，每个池不同）、`FABRIC_CLIENT_DIR`（Fabric 客户端 CA 与客户端证书的目录，池的目录之外）、`FABRIC_CLIENT_CSR`（Fabric 做的证书请求的绝对路径，见下）；顺丰的池另写 `FABRIC_SIGNER_REF`（`signer:…`）。`layout` 因此多做三件：在 `.env` 里加 `GATEWAY_AUTHZ_POLICY_DIR`、`GATEWAY_AUTHZ_LOOPBACK_PORT`、`GATEWAY_AUTHZ_PUBLISHER_IDENTITY` 三行（`layout` 整份重写 `.env`，再跑一遍字节不变）；建 `$ROOT/authz/policy/`（0700，只放登记表）；第一次把接之前的 `.env` 留在 `$ROOT/fabric/backup/env`。compose 文件里排在最后的是叠加文件 `gateway-authz-fabric.yml`（万邦）或 `gateway-authz-fabric-sfintl.yml`（顺丰）。

**为什么要改 gateway-authz 的挂载（两处，只改接了 Fabric 的池）。**

- 原来 `policy.json` 是单文件挂载。gateway-fabric 换登记表是写临时文件再改名，宿主机上的路径换了 inode，容器里的挂载仍钉着旧文件，gateway-authz 永远读不到新的：每一次发布都在等版本时超时，结局 `FAILED`。演练里量到：`FAILED`，从发布到失败约 6 秒（Fabric 按 1、3、9 秒的间隔读，13 秒才读到），池没有被动，宿主机上的登记表被换回原样。所以叠加文件另挂 `$ROOT/authz/policy/`（只有 `policy.json` 一个文件，不是 `authz/`：那里有 `pdp-token` 和凭证）到容器里的 `/authz/policy`，`--policy` 指向里面那个文件。
- gateway-authz 原来没有宿主机上够得着的口，也没有 `--publisher-identity`。叠加文件发布一个回环口（`127.0.0.1:$FABRIC_AUTHZ_PORT`→9443）并加 `--publisher-identity=spiffe://idp.test/gateway-control/publisher`（它只许 `GET /v1/egress/policy-version`）；gateway-fabric 校验证书名 `gatekeeper.idp.test`，回环地址无妨。

为什么是叠加文件而不改 `deploy/compose/gateway-authz.yml`：改基础文件，没接 Fabric 的池下次 `up` 也要重建 gateway-authz（命令变了），而且基础文件的目录挂载还要迁移 `GATEWAY_AUTHZ_POLICY` 的含义；叠加文件对没接的池一个字不变。代价是叠加文件要把 `command` 整段重写（compose 整段替换列表，顺丰的池里 `provider-signer.yml` 已经这样做了一次）：所以万邦、顺丰各一份，`tests/contracts/test_fabric_install.py` 锁住「改的只有 `--policy`，多的只有 `--publisher-identity`，顺丰另带签名器的两个参数」。只用 command 整段替换、volumes 按挂载点合并、ports 追加这三条规则，所有 docker compose 2.x 一样，不要求 `!override`。

**步骤**（每个池各做一遍；动手之前停这个池的看守）：

1. 包要是带 `gateway-fabric` 的（五个二进制）；Fabric 一侧先登记目标，拿到 `target_id`。登记要贴 pool-base，而 `fabric` 这一步写的那份还没有（它要 `target_id`），所以先单独编一份，写在池的目录之外，池里什么都不动：
   `python3 -I <包>/install/mkfabric.py base --spec <包>/providers/<承运商>.compile-spec.json --policy $ROOT/authz/policy.json --issuer <ISSUER> --caller-host <CALLER_HOST> --out <文件>`。
   不带记录正文的参数，所以里面没有 OTLP 令牌，可以交出去；目标用到的那几项与之后 `$ROOT/fabric/pool-base.json` 里的相同（演练里比过）。site.env 加上面几项；顺丰的池同时删掉 `KEEPER_OPS_ROLLBACK`（接 Fabric 的池不许有，`install.sh` 拒绝）。
2. `install.sh <site.env> layout`。
3. `install.sh <site.env> fabric`。这一步**池里什么都不动**，只准备并证明：
   - 备份 `authz/policy.json`、`control/snapshots/pool.yaml`、`.env` 到 `$ROOT/fabric/backup/`（只留第一次的）。
   - `agentgateway` 二进制：从池在用的镜像里取（`docker create` 一个名为 `<POOL_NAME>-agentgateway-extract` 的容器、`docker cp`、删掉），SHA-256 对包里带的 `providers/agentgateway.lock.json`，对不上就不收；放 `$ROOT/fabric/agentgateway`。不放进包：一百来兆，镜像就在机器上，取出来的与池里跑的是同一个文件。
   - `pool-base.json` 和 `bindings.json`：目录取自包里的 `providers/<承运商>.compile-spec.json`，签发者和调用方主机名取自 site.env，租户、客户端、账户取自这个池已有的 `authz/policy.json`（各行必须一样，不一样说明有人手改过，拒绝）。
   - **证明编出来的与现在的相同，不同就停：** 用 `gateway-control compile` 把 pool-base 编成网关配置和登记表（带原生校验），与 `control/snapshots/pool.yaml` 按结构比较（注释、引号、次序不算），登记表与 `authz/policy.json` 逐行比较（`version`、`notes` 不比）。这一步要 PyYAML（Ubuntu：`python3-yaml`），没有就不往下。演练里手改一处快照、手改一行登记表，都被拒绝，什么都没有切。
   - 证书：Fabric 的客户端 CA 和客户端证书在 `FABRIC_CLIENT_DIR`（`mkpki.sh --fabric-client`，P-256，CA 五年，客户端证书一年，CA 私钥 0600，只留给 root；**客户端私钥由 Fabric 自己做，这里只签它的请求**，见「交给 Fabric 团队」），几个池共用，不是任何一个池的 CA；本池的服务端证书由本池的 CA 签（`mkpki.sh --server-leaf`，URI `spiffe://idp.xyz/gateway-fabric`，DNS 名 `FABRIC_SERVER_NAME`）。放 `$ROOT/fabric/tls/`：`server.{crt,key}`、`client-ca.crt`、`endpoint-ca.crt`（本池 CA，给 Fabric 验服务端用）。
   - `$ROOT/fabric/state/`（0700，池的账号），`$ROOT/authz/policy/policy.json`（现在登记表的一份拷贝；已经在就是 gateway-fabric 写过的，不覆盖）。
   - `$ROOT/fabric/units/`：`<POOL_NAME>-fabric.service`（gateway-fabric：池的账号，`After`/`PartOf` 池的开机单元，`Restart=always` 隔 5 秒，因为 Fabric 的网络没起来时绑不上地址），以及池的开机单元和看守按带叠加文件的这一组重做的两个（看守的 `--compose-file` 少了叠加文件，它起回来的 gateway-authz 就是没有策略目录的那个）。只生成，不装进 `/etc/systemd/system/`。
4. `install.sh <site.env> start`：gateway-authz 重建一次（挂上策略目录和回环口），发布的是手写快照，此时它与登记表一致。演练里这一步调用方每个路由见到 **0.5 秒的 503**（两个 0.25 秒的轮询）；顺丰形状的池 2026-12-23 量到 1.0 到 1.5 秒。
5. 把 `$ROOT/fabric/units/` 里的三个单元换进 `/etc/systemd/system/`，`daemon-reload`，`enable --now <POOL_NAME>-fabric.service`，起看守。
6. 交给 Fabric 团队：见下。

**第一次激活的部分窗口（不预置状态，已接受）。** gateway-fabric 的有效集起始为空，第一条意图 ACTIVE 之后池里只有它这一条路由，其余的 404，直到它们各自的意图 ACTIVE。演练（万邦，四条意图按目录次序、Fabric 的读状态间隔 1、3、9、21 秒；每 0.25 秒打四条路由）：每条意图从 POST 到真正 ACTIVE 约 2.8 到 3.0 秒（另一个线程每 0.2 秒读，量得 2.77、2.98、2.92、3.01），Fabric 按间隔读到则是 4.07 到 4.12 秒；四条合计从第一笔 POST 到最后一条 ACTIVE 15.5 秒（Fabric 读到是 16.6 秒）。调用方看到的：`whoami` 一直 200；`parcels.create` 5.25 秒不是 200、`parcels.get` 9.5 秒、`parcels.delete` 13.75 秒，从第一次发布生效（POST 后约 1.1 秒）起；每条路由开头那 1.0 秒是 **403**（登记表先换成只有一行的那份，网关配置还没换），之后是 404（路由不在网关里）。顺丰的池按同样的节奏：一条意图 ACTIVE 2.78 秒、Fabric 读到 4.12 秒。别的路由有多久不可用，取决于 Fabric 发多少条意图和它们之间的间隔，一般每条约 4 秒；要避开，就挑没有调用方的时候做第一次激活，或者以后由我们预置状态（做成有测试的子命令，要改 Go，没做）。之后每次发布是热换，调用方没有看到失败。

**顺丰形状的池与真的 Fabric（2026-12-23，`tests/integration/bodies/fabric_sfintl_rehearsal.py`，承运商和 PDP 是替身）。** 宿主机在用的包 `ca06ce4` 两遍、`40b2e5f` 一遍，各 106 项全过。`start`：每条路由 1.25 秒。第一次发布：`orders.create` 没有断，`orders.cancel` 6.0 到 6.5 秒、`agent-numbers.query` 11.3 到 11.8 秒、`labels.print` 16.5 到 16.8 秒；重接一样。之后的重新下发、下一版、填错一行、`gateway-fabric` 或 worker 中途停掉、阻断和退回，调用方没有看到失败；整池停了再起，约 6.5 到 7.5 秒。旁边的万邦池从头到尾没有失败。Fabric 要 `28a187f` 或之后的：之前的 worker 在一个池的 `gateway-fabric` 停着时，不送别的池的发布。

**证明了相同。** 四条都 ACTIVE 之后：gateway-authz 在用的登记表与接之前的逐行、逐字段相同（连行的次序一样，只有 `version` 变成 `<原版本>-g<代次>-<八位摘要>`）；Fabric 报的最后一个 `desired_digest` 与 `observed_digest` 相等，且与手写快照发布时看守记下的 `expected_digest` 是同一个值（`5e526b3a…`）；在用的 `config.yaml` 与手写快照结构相同。看守（用生成的单元里的命令行直接跑）随 Fabric 的发布走：每分钟对一次账，`IN_SYNC`，`RESTORED` 是 0。

**单一写入者的守卫。** 池接上之后，写池的只有 gateway-fabric（Fabric ADR-0009 答 15 的承诺，代码不强制）。`install.sh start` 发布的是手写快照，会悄悄换掉 Fabric 发的配置，而登记表和 `state.json` 都不动，三处各说各的，所以：`$ROOT/fabric/state/state.json` 存在时 **`start` 拒绝**（退出码 3），哪怕 `site.env` 里把 `FABRIC_LISTEN` 删了也一样（看的是状态文件）。明知要盖：`install.sh <site.env> start --force-hand-snapshot`，它照常发布手写快照，并说明登记表和状态文件不动；之后的收拾是让 Fabric 重发一条意图（演练：POST 一条把 `parcels.delete` 的 `approval_ref` 改了的意图，约 4 秒回到 Fabric 编的那份，代次 +1），或者走下面的退回。演练里 Fabric 的有效集与手写集此时相同，所以强制发布没有让调用方看到任何变化；有效集比手写的小时，它会把被 Fabric 拿掉的路由放回来。`config`、`layout` 不发布，不受限。

**退回手写快照。** `install.sh <site.env> fabric-rollback [--accept-open]`，先做的是你自己的事：

1. 在 Fabric 一侧对这个去向做访问阻断（要产品的安全管理员角色）：已经送出的那条跟到底，没送过的取消，之后的发布和重新下发都被拒绝。没有别的「停用」。阻断时若有一条已经送过、还没被受理，它会一直重试，等它有了结局再往下。等 `state.json` 里没有没结局的记录（`BlocksNewPublish` 那几个状态），或者明知如此加 `--accept-open`。
2. `systemctl stop <POOL_NAME>-fabric.service`。脚本检查单元和进程，还在跑就拒绝（它的锁只在一次操作里持有，看锁看不出它还活着）。
3. 脚本：把 `$ROOT/fabric/backup/policy.json` 原子换进 `authz/policy/policy.json`（先登记表，超集先行，与 Fabric 一样）；经回环口读 `/v1/egress/policy-version` 等到是备份的版本；再发布手写快照（同 `start` 的命令，`--note rollback-from-fabric`）；把 `state.json` 挪成 `state.json.rolled-back-<时间>`（不删）；删掉暂存容器 `<POOL_NAME>-scratch`。看守在跑也不妨，它随新的已确认记录走，不重启网关。
4. 你再做：`systemctl disable --now <POOL_NAME>-fabric.service`；叠加文件、策略目录、回环口留着，但**登记表从此读 `authz/policy/policy.json`，不是 `authz/policy.json`**，手改登记表改前者（写临时文件再 `mv`）；Fabric 一侧保持阻断。以后重接：起 gateway-fabric，解除阻断，重新下发；网关的代次从 0 开始，与 Fabric 记的不同，目标停在 `GENERATION_CONFLICT`，在门户的「恢复目标」里填新状态的代次（`state.json` 的 `generation`，新的是 0），它就接着送。**重接与第一次激活一样有部分窗口。**`pool/history` 里 gateway-fabric 写的条目是追加的，留着。

演练：Fabric 的集已经是全部四条时退回用了约 2 秒、调用方没有看到失败；只有一条 ACTIVE 时（另三条 404）退回把三条放回来，404 到退回发布完成为止。

**历史里的池名。** 生成的单元给 gateway-fabric 传 `--history-pool <POOL_NAME>`，Fabric 的发布和 `install.sh` 的发布写在 `pool/history` 的同一条历史里，编号接着走，`gateway-control releases/rollback --pool <POOL_NAME>` 与看守看到的是同一条。不传这个参数时 gateway-fabric 用 pool-base 的 `pool.name`（两家都是 `egress-test`）。

**Fabric 的客户端证书。** 私钥由 Fabric 自己做，不经过这里：Fabric 在它那边跑 `deployments/compose/gateway-csr.sh spiffe://idp.xyz/fabric/publisher`（P-256，只带这一个 URI），把 `client.csr` 交来，写进 `FABRIC_CLIENT_CSR`；`fabric` 这一步只签它：请求的签名要对、公钥要是 EC P-256、SAN 要恰好是 `FABRIC_IDENTITY`，证书的主体（`CN=fabric-client`）与扩展由这里写，不抄请求里的。同一份请求再跑什么都不做；Fabric 换了私钥（请求的公钥变了）就失败并写明哪里不同，不悄悄重签，确认要换就把 `fabric-client.crt` 挪开再跑。目录里有旧做法留下的 `fabric-client.key` 也失败，先删它和证书。签回的证书交给 Fabric 存为 `secrets/gateway/client.pem`，端点 CA 存为 `secrets/gateway/<gateway_key>-ca.pem`（每个池一份），它们的 `chown`、`chmod` 他们自己做。

**交给 Fabric 团队。** 每个池：地址（`FABRIC_LISTEN`，在 Fabric 的 compose 网络的网关地址上，那个网络的子网要钉死，宿主机防火墙要放行这个口，不对外）、`server_name`（`FABRIC_SERVER_NAME`）、端点 CA（`$ROOT/fabric/tls/endpoint-ca.crt`，本池 CA 的证书，Fabric 的 worker 只按它验服务端；存为 `secrets/gateway/<gateway_key>-ca.pem`）、客户端证书（`$FABRIC_CLIENT_DIR/fabric-client.crt`，两个池同一张；Fabric 存为 `secrets/gateway/client.pem`）、`target_id`（它们给我们的）、`environment` 是 `sandbox`、目录（`$ROOT/fabric/pool-base.json` 里的路由行，由 Fabric 一侧的人贴进门户）、`gateway_generation` 的初值（`$ROOT/fabric/state/state.json` 的 `generation`，新装是 0）、绑定引用（`gatekeeper:wanbexpress-test`；顺丰是 `gatekeeper:sfintl-test` 加 `FABRIC_SIGNER_REF`）。信封里 `upstream_hostname`：万邦是 `api-sbx.wanbexpress.com`，顺丰是签名器，`provider-signer`（门户从 pool-base 抄的就是它）和带点的 `provider-signer.idp.test`（`rewrite_authority`）都收；登记表和配置里写的取自目录，两种发出来一样。客户端证书一年，到期前重签（把 `fabric-client.crt` 挪开再跑 `fabric`）；没有吊销表，要切断一个身份就改 `--fabric-identity` 重启。

## 备机

[ADR-0040](../../docs/adr/ADR-0040.md)。第二台机器照主机装一遍，平时不收流量，每分钟把主机上封禁、限额和接口权限的改动拉过来。**先看那篇的「要所有者定的」**：应用和 Gatekeeper 只有一份的时候，有没有备机对客户没有区别。

**装备机。**

1. 用主机在用的那个装机包，照「安装」一节装好同样的池。规格、桥的文件、限额文件从主机拷；证书、CA、OTLP 令牌由 `layout` 在这台上自己做，不拷。
2. 备机的 `site.env` 写 `STANDBY=1` 和 `STANDBY_PULL`。
3. 在备机上做一把专用的钥匙（`ssh-keygen -t ed25519 -f /root/.ssh/idp-gateway-standby`），公钥放进主机的 `authorized_keys`，前面限死：

   ```
   command="/bin/bash <包>/install/install.sh <主机的 site.env> standby-export",restrict ssh-ed25519 AAAA… idp-gateway-standby
   ```

   这把钥匙只能拿到封禁、限额和接口权限，跑不了别的。一个池一把。
4. 备机上 `install.sh <site.env> standby-pull` 先跑一次，看它说收了什么；再 `standby-units <目录>`，把两个单元装进 `/etc/systemd/system/`，`enable --now <POOL_NAME>-standby.timer`。
5. 负载均衡的健康检查：`GET /<后端>/<登记过的路径>`，不带令牌，4xx 算好，5xx 和连不上算不好。用登记过的路径：没登记的前缀由 front 答 404，网关停了也一样。

**顺丰的池在备机上只 `layout`、`config`，不 `start`**（会被拒绝）：它一起来就取新的访问令牌，主机手里的那一枚当场作废。

**主机停了，备机接管。** 负载均衡会自己换过去。人要做的：

1. 备机上 `systemctl disable --now <POOL_NAME>-standby.timer`，去掉 `site.env` 里 `STANDBY` 开头的两行。
2. 主机停之前最后一分钟里加的封禁没有过来，问一下当时在操作的人，补上。
3. 顺丰的池：确认主机上的 `gateway-authz` 确实停了，再在备机上 `start`。
4. 原来那台修好之后，让它当备机：它的 `site.env` 写 `STANDBY=1`，拉一次；被换下的在 `$ROOT/standby/*.before`，看里面有没有没带过去的封禁。

**两台用同一版的包。** 带接口权限（ADR-0045）的主机给出的那一份，旧包的备机不收，会一直说失败；反过来新备机收旧主机的没有问题。升级时先换备机。

**拉取失败怎么看。** `install.sh <site.env> status` 说上一次收到是多久以前；`systemctl status <POOL_NAME>-standby.service` 是失败的原因。规格不同时会一直失败，直到备机跟着改：每次在主机上改规格、换包，备机照做一遍。

**演练过的**（开发机，2026-12-23，`tests/integration/bodies/standby_rehearsal.py`）：数字在 ADR-0040。没有做：两台真的机器，真的 ssh，真的负载均衡，systemd 的定时器。

## 入口池接上 gateway-fabric

[ADR-0039](../../docs/adr/ADR-0039.md)。入口池里指定的后端，路由改由 API Fabric 发布，一个应用的全部路由作为一套一次换完；没指定的照旧手写。Fabric 从管理 API 0.49.0 起会发，但只在它那一侧登记了这个入口目标之后（下面第 4 步）。

与出站池不同的地方：没有 `gateway-authz`，所以没有登记表、叠加文件和 `FABRIC_AUTHZ_PORT`；不写 `FABRIC_TARGET_ID`（每次发布自己说目标，写了会被拒绝）；接上之后 `start` 不拒绝，只是不发布。

**步骤**（动手之前不用停看守）：

1. 在 `INGRESS_SPEC` 里给要交出去的后端写上开放的范围，写多宽外面最多就能开多宽：

   ```json
   "fabric": {"path_prefixes": ["/v1"], "methods": ["GET", "POST"]}
   ```

   这个后端手写的路由必须全部落在这个范围里，连准备关掉的也要，否则 `config` 拒绝（`route … is outside …`）。前缀按段匹配，不能写例外：`/api/v1` 会连 `/api/v1/admin` 一起放开，有不想放开的就把要开的前缀逐个写出来。

2. `site.env` 加 `FABRIC_LISTEN`、`FABRIC_SERVER_NAME`、`FABRIC_IDENTITY`、`FABRIC_CLIENT_DIR`、`FABRIC_CLIENT_CSR`（意思与出站池相同）；要控制台看得到，**先换上 ADR-0042 的控制台**，再加 `FABRIC_OPS_PORT`、重跑 `ops`（见「换上按接口统计的这一版」）；更早的控制台只认出站池，写了它 `ops` 会拒绝，手工把 `fabric_status` 加进池清单则控制台起不来。写了 `KEEPER_OPS_ROLLBACK` 的先去掉：接 Fabric 的池不能从控制台回滚。
3. `install.sh <site.env> layout`、`config`、`fabric`。三步都不动在跑的池。`fabric` 会列出交出去的每个后端；规格里一个都没写、或者规格改了还没跑 `config`，它就停。
4. 照它最后说的装单元、起 `<POOL_NAME>-fabric.service`，把地址和证书交给 Fabric 团队，把 `$ROOT/fabric/ingress-target.json` 贴进 Fabric 登记这个入口目标。登记过之后，Fabric 从 `gateway-fabric` 的 `GET /v1/ingress-target` 读现在的这一段（ADR-0043）。要在装机之前先看这一段：`python3 install/mkfabric.py ingress-target --spec <INGRESS_SPEC> --out <文件>`。

**第一次发布。** 某个后端第一次由 Fabric 发布时，它手写的路由整个换成发的那一套；这一套少了手写路由的某个方法，发布被拒绝并逐个列出，认下了才收。

**以后改后端**（加一个、改超时、改开放范围）用下面的 `app` 命令。发布过的后端，再往规格里手写路由不生效。

### 接一个应用（`app` 命令）

[ADR-0043](../../docs/adr/ADR-0043.md)。给接了 gateway-fabric 的入口池，应用是同机、经桥的明文后端。一个应用一份小文件，样子见 [`app.example.json`](app.example.json)：

```bash
install.sh <site.env> app look  shop.app.json   # 只算不改：会变什么、会不会断、过不过
install.sh <site.env> app apply shop.app.json   # 备份、改、核对；哪一步不对就自己退回
install.sh <site.env> app check shop            # 现在对不对
install.sh <site.env> app back  shop            # 退回最近一次 apply 之前
install.sh <site.env> app list                  # 各应用由谁发布、几条
```

| 字段 | 意思 |
|---|---|
| `key` | 应用的短名，对外路径就是 `/<key>/…` |
| `network`、`address` | 应用所在的 docker 网络，和 `容器名或别名:端口`。别名在别的应用网络里也有的，写容器名 |
| `host_header` | 转给应用时的 `Host` |
| `audiences` | 调用方令牌要带的受众 |
| `path_prefixes` | 开放给 Fabric 的路径前缀，按段匹配 |
| `methods` | 可省。开放的方法；新应用不写是全部 |
| `route_timeout`、`max_request_body` | 可省。新应用缺省 `9s`、`1m` |
| `caller_token` | 可省。`PRESERVE` 把调用方的令牌给应用，缺省 `STRIP` 不给 |
| `forward_request_headers` | 可省。另外转给应用的请求头，缺省没有 |
| `response_location` | 可省。见「应答里的 `Location` 和 `Set-Cookie`」，缺省 `STRIP` |
| `unrecorded_body_paths` | 可省。不保存正文的路径，见[「有的接口不保存正文」](#有的接口不保存正文adr-0046)，缺省没有 |

`app.json` 里没写的可省字段，已经在规格里的应用保持原样。主机名、后端引用、桥上的名字照现有应用的样子推出来。命令只改 `INGRESS_SPEC` 和 `BRIDGE_SPEC`，原来的写法和次序不动。

**`look` 查什么。** 盘上装着的是不是就是这两份输入和这个装机包生成的（不是就停，先把上一件事做完）；规格编不编得出来；手写路由有没有落在开放范围外（逐条列出，给出能盖住它们的最小前缀）；应用的网络、容器、端口连不连得上（从本机直接连容器的地址，不起临时容器）；池和看守现在是不是好的。

**`apply` 做什么**（就是以前手工做的那一套）：

1. 加锁，备份到 `$ROOT/backup/app-<key>-<时间>/`（0700）：两份输入、`site.env`、装到盘上的文件、在用配置、Fabric 的状态文件；日志是里面的 `app.log`。
2. 停 `<POOL_NAME>-fabric`，确认没有没结局的发布。
3. 只改开放范围时：不停看守，`layout`、`config`、`fabric`，不动任何容器。加应用或改后端时：停看守，`layout`、`config`、`start`、`fabric`；`start` 重建桥和 front，每个约 0.25 秒不通。最长的超时变了，网关也要重建，`look` 会说。
4. 核对：不该动的容器、证书、在用配置、systemd 单元都没变（单元不换）。
5. 起看守，等到 `IN_SYNC`；起 `<POOL_NAME>-fabric`。

中间哪一步失败，或者按了 Ctrl-C、ssh 断了，它放回备份的文件、需要时再跑一次 `start`，核对和动手之前一样。进程被 `kill -9` 或机器重启，下一次 `apply` 会拒绝，跑 `app back <key>` 放回去。新应用在第一次从 Fabric 发布之前，地址一律不通。

**`back` 什么时候拒绝。** Fabric 已经发布过这个应用（要拿下来在 Fabric 里撤下；要改回原来的范围，用原来的 `app.json` 再 `apply`）；那次之后两份输入又改过。

**还要人做的**，`apply` 最后会列出来：Gatekeeper 里的受众和客户端；Fabric 里点「发布应用」；请求体上限或超时变大时，宿主机 nginx 站点的对应项。命令不碰这三处。从规格里拿掉一个早先接上的应用，不在这条命令里。

**演练**（开发机）：`flock /tmp/idp-up/docker.lock python3 tests/integration/ingress/app_command_rehearsal.py --work <目录>`，约 5 分钟；真的 `install.sh`、池、看守、gateway-fabric、日志收集程序，systemd 和 Fabric 用替身；最后一段验不保存正文的路径（ADR-0046）。

**真机上（2026-12-24 14:52，所有者同意后做的，包 `c981d13`；不是验收通过）。** 入口池用新包跑了一遍 `layout`、`fabric`，池的目录里只有 `gateway-fabric` 一个文件变了，单元没变；重启 `<POOL_NAME>-fabric` 到重新在听 0.33 秒，容器没有重启，代次和 Fabric 的状态文件没变，期间 55 次不带令牌的探测都是 401。`app list`、`app check standin`、`app check myshop` 都是「一切正常」。15:10 Fabric 换成会读的版本，约 3 秒后读到了两个应用，与 `ingress-target.json` 逐项相同。`apply` 和 `back` 没有在真机上用过。脚本、日志和换之前的文件在机器的 `/root/ingress-swap-c981d13*`。**对入口池跑 `app`、`layout`、`fabric` 都用 `/opt/idp-gateway/bundle.c981d13` 或更新的**；`bundle` 是 `85caadf`，没有 `app`，会把 `gateway-fabric` 换回旧的。

控制台同时只换了页面（带帮助）：程序逐字节相同，没有重启；旧页面在 `ops/ui.prev-7de5ec8`。

**退回。** 先在 Fabric 一侧停用目标，`systemctl stop <POOL_NAME>-fabric.service`，再 `install.sh <site.env> fabric-rollback`：池回到手写快照，Fabric 新发的路由随之没有，状态文件挪开不删。刚退回时 Fabric 仍把发布过的后端当作自己的（本机用真的 Fabric 看到的）：这时 `REDELIVER` 它照收，网关拒绝整套并逐个列出手写的路由，什么都不会关掉。

**演练过的**（开发机，2026-12-23，`tests/integration/bodies/fabric_ingress_rehearsal.py`；真的 `install.sh`、docker、看守，Fabric 用替身）：一个在跑的、两个后端的池，交出一个；不认下就接手被拒，认下后发布、少一条的第二套、换回第一套、空的一套、再发回来、`start`、退回。每 0.25 秒各打一次两个后端手写的路由：没交出的那个全程 200，交出的那个只在空的一套生效时是 404。范围改小时 `fabric` 点出会关掉的那条。连跑三遍都过，一次发布约三到五秒。这一个没有做：真机，systemd 与 root 下的单元，真的 Fabric。接真的 Fabric 的演练是同目录的 `fabric_ingress_real_rehearsal.py`：一个应用 130 条路由、另一个从手写接手，Fabric `27619cd`（PR #122），连续三遍各 234/234，点下发布到生效多数是六到八秒；也不是在真机上。

**真机上（2026-12-24，所有者同意后做的，包 `85caadf`，只交出替身应用 `standin`；不是验收通过）。** `site.env` 去掉 `KEEPER_OPS_ROLLBACK`、加五项 `FABRIC_*`（`172.26.0.1:29445`），规格里只给 `standin` 写 `"fabric": {"path_prefixes": ["/v1"], "methods": ["GET", "HEAD", "POST"]}`；`layout`、`config`、`fabric` 之后停看守、换看守的单元、起 `gateway-fabric`、起看守。容器一个都没有重启，快照、在用的配置、发布历史逐字节没变，三个池每 0.2 秒一个的探测没有一次异常；替身和 myshop 带令牌的读都是 200。Fabric 的 Worker 重建后读得到 `standin`：手写，3 条路由。登记入口、导入契约、发布、撤下、恢复由所有者在门户里做，同一天做完，逐次核对过：三次各一次成功，点下到 Fabric 读到结果各约 9 秒；发布后 163 条路由的内容与手写的逐条相同，只有替身的几条换了排列位置；撤下只去掉替身的路由，`myshop` 158 条一直没变；恢复后的配置与撤下前逐字节相同。这几次前后入口没有别的请求，所以真机上调用方看到什么没有量到。替身的契约在 `tests/integration/ingress/ingress-standin.json`，与手写的路由一条不差；同一天在开发机上用真的 Fabric 和浏览器从登记产品点到发布、撤下、恢复，都通，发布约 6 秒，撤下后四个接口都是 404。

**第二个后端 `myshop`（真机，同一天 12:25，所有者同意后做的）。** 先在开发机上用真的 Fabric 按同样的次序试发过：29 个前缀，手写 158 个接口，契约 152 个，关 6 个、不多开；发布约 6 秒生效，152 个都是 200、关掉的 6 个都是 404，两个后端的探测没有一次失败。留下的方法不再与关掉的方法同在一条手写路由时，编出来的路由会换名字（去掉方法后缀），内容不变。真机上改规格，`layout`、`config`、`fabric`，再 `systemctl restart <POOL_NAME>-fabric.service`，没有跑 `start`：容器没有重启，在用的配置和发布历史逐字节没变，探测 60 次都正常，`standin` 仍由 Fabric 服务，`myshop` 仍是手写的 129 条。12:37 从 Fabric 发布 1.0.0：一次成功，点下到页面显示生效约 11 秒；158 个接口变 152 个，关掉的正是认下的 6 个，没有多开，其余 156 条路由逐条相同，路由以外的配置也相同。发布前后 130 轮不带令牌的探测里，留下的接口和 `standin` 一直是 401（路由在），关掉的 `GET` 从 401 变 404，没有别的状态码；带令牌的读之后都是 200。

**撤下不是退回手写**：发布过的后端在 Fabric 里撤下，它的接口全部关掉；要回到手写的路由，照上面的「退回」做，整个池一起回去。

**接上之后、还有后端是手写的时候要知道**：改手写后端的路由，`start` 不再发布它，要等 Fabric 对这个池的下一次发布；`standin` 在 Fabric 里点一次「重新下发」就算一次。

## 外部客户的接入

[ADR-0028](../../docs/adr/ADR-0028.md) 决定 8。一个外部客户的系统在 Gatekeeper 里有自己的一个 M2M 客户端，客户端只登记它可以调的那些应用的受众；入口池于是只在这些应用的路由上收它的令牌，别的应用的路由上令牌的受众不对，一律 401。接入靠 `gk/onboard_client.py` 加下面这套流程，由人来跑。控制台「调用方」页的「接入客户…」（[ADR-0041](../../docs/adr/ADR-0041.md)）照在用的配置写好下面第 1 步的命令和「对客户说什么」那一段，并能看客户接上没有；它自己不碰 Gatekeeper。打开了「在页面上建客户账号」（下面一节，缺省没有）的机器上，第 1 步在页面上点一下就行。

**谁来跑。** 仓库所有者，或他指名的人。每一次运行（`create`、`rotate`、`revoke`）都是对生产 Gatekeeper 的写，每一次都要仓库所有者对这一次运行点头；上一次的同意不算这一次的。Agent 不自己对生产跑它。`list` 和 `show` 只读，但同样用管理密钥。

**前提。** 租户已经在 Gatekeeper 里：脚本不建租户，租户不存在就退出码 2、什么也不改。要调的应用的受众已经定了（应用的 key 与它在 Gatekeeper 里登记的受众名由所有者给出）。

**管理密钥。** 脚本只从环境变量 `ADMIN_API_KEY` 读，不收参数，不打印。这个值在 Gatekeeper 一侧（「二、Gatekeeper 一侧」里 `gk_data.py` 用的是同一个）；由所有者在宿主机上读入当前 shell 的环境变量，不写进命令行、不写进文件、不贴进对话。这份 README 其余各节没有写它在宿主机上的存放位置，这里也不写。

**步骤。**

1. 所有者点头之后，在宿主机上，`ADMIN_API_KEY` 已在环境里：

   ```bash
   python3 gk/onboard_client.py create --admin-url <login-consent 的根地址，例如 http://127.0.0.1:3000，脚本自己加 /admin/api> --token-url <令牌端点> \
       --tenant-id <租户 id> --name <客户端名> --audience <应用的受众> [--audience <另一个受众> ...] \
       --out <凭证文件>
   ```

   脚本先核对：`--out` 不存在、租户存在、租户下没有同名的客户端，任何一条不满足就退出码 2、什么也没创建。然后建客户端，把受众设成恰好给定的那些，再验证：每个受众取得到令牌，令牌的 `aud` 含它、`sub` 是客户端 id、`tenant_id` 是租户；一个没登记的受众（`onboard-not-registered-probe`）取不到。凭证文件权限 0600、独占创建，内容是 `tenant_id`、`client_id`、`client_secret`、`audiences`、`token_url`、`created_at`。报告里没有密钥。建好之后哪一步失败，脚本写明 Gatekeeper 里现在留着哪个客户端和怎么用 `revoke` 清掉；它不重试，不会建出第二个。
2. `show --admin-url … --tenant-id … --client-id …` 看名字和登记的受众。
3. 把凭证文件交给客户（见下面「交接」），然后按下面的办法处理本机的那份。
4. 以后换密钥：

   ```bash
   python3 gk/onboard_client.py rotate --admin-url … --token-url … --tenant-id … --client-id … \
       --out <新凭证文件> [--old <旧凭证文件>]
   ```

   旧密钥立即失效；新密钥对每个登记的受众验证；给了 `--old` 就再验证旧密钥确实被拒绝。新密钥只返回这一次，写不进文件就只能再轮换一次。
5. 以后停掉一个客户：

   ```bash
   python3 gk/onboard_client.py revoke --admin-url … --tenant-id … --client-id … [--token-url … --credentials <凭证文件>]
   ```

   删这一个客户端，不碰别的；给了凭证就验证删除后取不到令牌。已经签发的令牌到各自的有效期结束前仍然有效，`rotate` 与 `revoke` 都不收回它们。

退出码：0 成功；2 用法错误或前置条件不满足（什么也没改）；1 某一步失败（报告写明现状）。

**交接。** 用邮件发给客户（仓库所有者 2026-12-03 定），由所有者来发。Gatekeeper 只在创建和轮换时给一次密钥，没有第二次。

交接之后，本机的凭证文件要删掉，或者只放在只有 root 能读的密钥目录里（入口池的 `$ROOT/secrets` 是那一类位置）。不放进仓库，不贴进对话和工单。

**对客户说什么。**

- 令牌端点是 `<令牌端点>`，授权方式是 client credentials：`POST`，表单 `grant_type=client_credentials&audience=<应用的受众>`，用 `client_id` 和 `client_secret` 做 HTTP Basic。一个令牌对应一个受众；客户调几个应用就按各自的受众取几次。
- 公网地址是 `https://<公网名字>/<应用的 key>/<应用自己的路径>`。
- 令牌会过期，过期前或收到 401 之后重新取，不要长期存着用。
- 限额（ADR-0028 的起始值，没有压测依据，接真的应用时会调）：按调用方每个应用每秒 10 个请求、突发 20；每个应用合计每秒 100 个。超了得 429，带 `Retry-After`，等这么久再试。具体数字以部署里的限额文件为准（见上面「入口池」的「限流服务」）。
- 网关自己的状态码：401 没有令牌、令牌无效或受众不对；403 令牌里没有主体（`sub`）；404 路径没有登记；429 超限；503 限流服务或后端不可用。应用自己的状态码另算，原样透出。

**不做的。** 客户自助申请、审批流程、API key、按客户的 IP 白名单。

**测过什么。** 2026-12-02 只对着本机的 Gatekeeper 栈（`tests/integration/gatekeeper/stack.sh`）测过，没有碰生产。测的是：建一个有两个受众的客户端；同名再建被拒绝且客户端个数没变；租户不存在被拒绝；`show`；带 `--old` 的 `rotate`（旧密钥 401、新密钥取得到令牌）；带凭证的 `revoke`（之后取不到令牌）；`--out` 已存在被拒绝且什么也没创建；没有 `ADMIN_API_KEY` 退出码 2；建好之后验证失败时的报告和用 `revoke` 清掉；凭证文件权限 0600；所有输出里找不到客户端密钥和管理密钥。没有测的：对生产 Gatekeeper 跑；经入口池带着这个客户端的令牌打真的应用路由（本机栈没有入口池）；限额的实际数字。

2026-12-03 第一次对着生产跑（所有者对这几次写点了头）：`create` 两次（一个保留给检查当第二个调用方，一个用来测吊销），`revoke` 一次。`--admin-url` 是 login-consent 的根地址；写成带 `/admin/api` 的，脚本现在会说地址不对，不再说租户不存在。吊销之后，已经签发的令牌在网关上还被接受到它过期后约 60 秒（网关离线验令牌），按现在 600 秒的有效期最长约 11 分钟（[ADR-0029](../../docs/adr/ADR-0029.md)）。

## 客户文档站

[ADR-0042](../../docs/adr/ADR-0042.md) 决定 11。一个静态网页，写明怎么取令牌、每个接口的参数与应答、限额和报错。里面没有密钥，没有哪个客户的名字，也没有只对某个客户的限额。先定两样：放在哪里，公开还是要口令才能看。放的地方有两种：入口自己的域名下（`https://<入口域名>/docs/`，不要新的域名和证书），或者单独一个域名。

1. 控制台「调用方」页「接入客户…」：勾上应用，填对外的地址和令牌端点，选上各应用的接口文档（OpenAPI 3，JSON），点「下载文档站网页」，得到 `index.html`。页面提醒说明里有内部地址的，先让应用团队改掉再生成。发出去之前自己通读一遍：接口的说明是照应用的文档写的。
2. 配 nginx，两种选一种：
   - **入口域名下的 `/docs/`**：`nginx-docs-location.example.conf` 拷成 `/etc/nginx/snippets/idp-gateway-docs-location.conf`，在入口站点的 443 `server` 里、`location /` 之前加一行 `include snippets/idp-gateway-docs-location.conf;`。只占 `/docs` 和 `/docs/` 两个路径，别的都照旧交给网关；应用的 key 从此不能叫 `docs`。
   - **单独的域名**：解析到宿主机，照「五、入口」的办法取证书，把 `nginx-site.docs.example.https` 放进站点，换掉里面的 `docs.example`。
3. 口令文件（决定公开就删掉站点里 `auth_basic` 的两行，跳过这一步）。口令从提示里输入，不写进命令行：

   ```bash
   umask 027; printf '%s:%s\n' <用户名> "$(openssl passwd -6)" > /etc/nginx/idp-gateway-docs.htpasswd
   chgrp www-data /etc/nginx/idp-gateway-docs.htpasswd
   ```

4. 放上去，`nginx -t` 通过再重载：

   ```bash
   install -d -m 0755 /var/www/idp-gateway-docs
   install -m 0644 index.html /var/www/idp-gateway-docs/index.html.new && mv /var/www/idp-gateway-docs/index.html.new /var/www/idp-gateway-docs/index.html
   nginx -t && systemctl reload nginx
   ```

**以后更新**：接上自动更新（下面一小节）就不用管。没接的，接口、共用的限额或应用的文档变了，重做第 1 步和第 4 步的前两行，不用重载；页首写着哪一天生成的。

**退回**：去掉站点文件（或入口站点里 `include` 的那一行），`nginx -t && systemctl reload nginx`。网关和控制台不受影响。

**真机上（2026-12-24 13:27，所有者选的 `/docs/` 这一种）。** 先在本机的 nginx 上用同样的配置试过。换上之后：没有口令和口令不对都是 401，对的口令是 200，页面与生成的文件逐字节相同；`/docs/` 下面别的路径仍由网关答 404；两个应用的入口和同一台 nginx 上别的六个站点，前后的状态码相同；容器和网关没有动。页面写的是 `myshop` 的 152 个接口，与当时生产的路由和 Fabric 的契约一一对上。用自动化的 Chromium 按宽 1440 和 390 各打开一次，没有报错，没有横向滚动，页内的链接都有去处；样子由所有者看。

### 自动更新（ADR-0044）

发布生效之后两分钟之内，网上那一页自己换好；应用只改了接口说明的，一小时之内。前提：上面四步做过，控制台是带 ADR-0044 的那一版，看守给得出 `apps`。

1. `ops.env` 加：

   ```bash
   DOCS_POOL=ingress                       # 写哪个入口池的接口
   DOCS_DIR=/var/www/idp-gateway-docs      # nginx 给人看的那个目录
   DOCS_OPENAPI="<应用的 key>=http://127.0.0.1:<端口>/openapi.json"    # 几个应用用空格隔开；不写的只列方法和路径
   API_BASE=https://<入口域名>
   TOKEN_URL=<令牌端点>
   DOCS_URL=https://<入口域名>/docs/        # 可空：写了，「发布接口」页有链接
   FABRIC_URL=https://<Fabric 的域名>       # 可空：同上
   ```

2. 先留一份现在的 `index.html`，再 `install.sh <ops.env> ops`。它建账号 `idp-ops-docs`、`$OPS_ROOT/docs/{source,status}`，把 `DOCS_DIR` 交给这个账号，生成两个单元；控制台的单元多几项。
3. 装上控制台的单元，重启控制台，等 `$OPS_ROOT/docs/source/source.json` 出现（半分钟之内）。
4. 先只跑一次：装 `idp-gateway-ops-docs.{service,timer}`，`daemon-reload`，`systemctl start idp-gateway-ops-docs.service`。退出 0，和留下的那一份比：应该只有日期和真的变了的接口不同。
5. `systemctl enable --now idp-gateway-ops-docs.timer`。控制台「发布接口」页第 3 步写着「已经换好」。

**不成的时候**：网上那一页原样在。原因在「发布接口」页，`$OPS_ROOT/docs/status/status.json` 和 `journalctl -u idp-gateway-ops-docs` 里也有。连着 15 分钟不成，总览多一项「客户文档没有跟上」，接了企业微信的也会收到。说明里还有内部地址的不发布，要应用团队改掉。

**关掉**：`systemctl disable --now idp-gateway-ops-docs.timer`，那一页停在最后一版，仍能照上面手动换。连控制台上的状态也不要，去掉 `DOCS_` 开头的几项，再跑一遍 `ops`，换控制台的单元并重启。

**真机上（2026-12-24 18:04，所有者同意后做的，整包 `3e25008`；不是验收通过）。** 先在 `ops` 的副本上空跑一遍：生成的单元里只有控制台的变了（多几个参数和一个可写目录），另多文档页的两个；池清单、名单、登录代理、证书都一字不差。真的跑用一个脚本，验不过就全部退回，没有用到。控制台从重启到重新应答 0.9 秒，接口清单不到一秒就写出来了；`gateway-alert` 重启一次，好认得「客户文档没有跟上」；池、容器、nginx、`gateway-logd` 都没有动。写出来的一页仍是同样的 152 个接口，没有内部地址；和 13:27 手工放上去的那一页比，不同的只有应用自己这几个小时里改过的说明。再跑一次没有重写，定时器自己起的那一次也没有。没有验的：从 Fabric 真的发布一版之后它自己换（等下一次发布）；登录后「发布接口」页上的样子。

## 在页面上建客户账号

[ADR-0044](../../docs/adr/ADR-0044.md) 决定 5。**缺省没有，打开要仓库所有者点头**：打开之后，控制台的操作员点一下就会写生产 Gatekeeper，不再逐次问。不打开，「接入客户」照旧给一条命令。

**它能做什么、不能做什么。** 只能建客户端，只能登记 `ONBOARD_AUDIENCES` 里的受众，只能建在 `ONBOARD_TENANTS` 写明的公司和它自己建过的公司下；`ONBOARD_NEW_TENANTS=1` 才能新建公司。换密钥、删客户端、别的公司都不行，仍用上面「外部客户的接入」的脚本。管理密钥只有 `idp-gateway-ops-onboard@.service` 读得到，控制台拿不到。

1. `ops.env` 加：

   ```bash
   ONBOARD_AUDIENCES="<应用的受众>"                # 空格隔开；只用来测试的不要写
   ONBOARD_TENANTS='<租户 id>=<公司的名字>'        # 分号隔开；和下一项至少写一样
   ONBOARD_NEW_TENANTS=1                           # 可空：能在页面上新建公司
   TOKEN_URL=<令牌端点>                            # 建完要真的取一次令牌
   ```

   Gatekeeper 的管理地址和密钥文件不写，就用 `CALLERS_EXPORT_ADMIN_URL`、`CALLERS_EXPORT_KEY_FILE`。密钥文件不是 root 的 `0600` 时，单元会多一项 `CAP_DAC_READ_SEARCH`，原因写在单元开头，道理见「每天自动导出」。
2. `install.sh <ops.env> ops`，看一遍生成的 `idp-gateway-ops-onboard.socket` 和 `idp-gateway-ops-onboard@.service`：受众和公司写死在里面，对不对就看这里。
3. 装这两个单元和控制台的单元，`daemon-reload`，`systemctl enable --now idp-gateway-ops-onboard.socket`，重启控制台。名单的每日导出单元也变了（多读一份它自己建过的公司），一起换。
4. 宿主机上装好的 `/etc/nginx/snippets/idp-gateway-ops-location.conf` 手工加上新样例里的 `location = /ops/v1/onboarding/clients { … }` 那一段（嵌套在 `/ops/` 里，和回滚的那一段并排），`nginx -t && systemctl reload nginx`。不加的话，超过 15 秒就被切断：账号建成了，密钥却送不到。
5. 验：`$OPS_ROOT/onboard` 是 `0700` 属 root；登录控制台，「接入客户」第 1 步变成选公司，第 2 步是「建账号…」按钮。第一个真的客户就是第一次试，不要为了试去建一个假的。

**看得见的**：每建一个，修改记录里有一条「接入客户」（谁、为什么、哪家公司、哪个编号，没有密钥）；`journalctl -u 'idp-gateway-ops-onboard@*'` 里有一行，也没有密钥。

**关掉**：`systemctl disable --now idp-gateway-ops-onboard.socket`，页面当场回到给命令。去掉 `ONBOARD_` 开头的几项再跑 `ops`，换控制台的单元并重启，就和没有装过一样。已经建的客户端不受影响。

## 运维控制台

设计在 [ADR-0031](../../docs/adr/ADR-0031.md)。控制台管运行，不管定义：看每个池是否健康、查请求、立即封禁一个调用方、调限额。入口是 `https://gw.idp.xyz/ops/`，与出站网关同一个来源。**它在开发机上用本机的 Gatekeeper 整套走通过（见 ADR 的「做出来了」，工作包 7）；宿主机上 2026-12-03 装了，页面按 [ADR-0032](../../docs/adr/ADR-0032.md) 重做过。** 它不是验收通过。

### 装了什么、在哪里

| 东西 | 是什么 | 谁、什么权限 |
|---|---|---|
| `idp-gateway-ops-console.service` | `gateway-console`，听 `127.0.0.1:19100` | 账号 `idp-ops-console`（不在 docker 组）；只读自己的 `etc/`、各池 `pki/` 里的 `*.crt`、日志目录；只有 `console/` 可写 |
| `idp-gateway-ops-logd.service` | `gateway-logd`，UDP `127.0.0.1:5140`，按池按天写 JSONL，留 14 天、目录上限 `LOG_MAX_SIZE` | 账号 `idp-ops-logd`；只有 `logs/` 可写 |
| `idp-gateway-ops-jwks.service` | `gateway-control sync-jwks`（ADR-0015），每 15 秒同步 Gatekeeper 的 JWKS 到 `$OPS_ROOT/jwks/jwks.json`（0644） | 专用账号 `idp-ops-jwks`（不是控制台的账号）：控制台只读它，被攻破也改不了验签的密钥。不用 `DynamicUser`：它的状态目录在 0700 的 `/var/lib/private` 下，控制台读不到（2026-12-03 宿主机上撞到） |
| `idp-gateway-ops-login.service` | oauth2-proxy 容器（compose 项目 `idp-gateway-ops-login`），`network_mode: host`，只听 `127.0.0.1:4180` | root 起 compose；容器不是 root、没有 capability、根文件系统只读 |
| `idp-gateway-ops-alert.service`（可选，ADR-0037） | `gateway-alert`：读控制台写的 `attention/attention.json`，有事发到企业微信的群。不监听端口。`ops.env` 写了 `ALERT_WEBHOOK_FILE` 才有，见下面「告警发到企业微信」 | 专用账号 `idp-ops-alert`，没有网关的任何凭证，看不到各池的目录、日志和 `console/`；只有 `alert/` 可写 |
| nginx 的 `location ^~ /ops/` | gw.idp.xyz 站点里加一段（`ops/nginx/`），`/ops/oauth2/` 上 `limit_req`；里面嵌套精确匹配 `/ops/v1/pools/rollback` 和 `/ops/v1/onboarding/clients` 的两段，读超时 130 秒（别的接口 15 秒） | 宿主机 nginx |
| 看守的操作员口（ADR-0032 决策 9、11） | `site.env` 写 `KEEPER_OPS_PORT` 的池：看守（`<池名>-keep.service`）多听 `127.0.0.1:<端口>`，双向 TLS，只认运维控制台客户端 CA 签的、身份 `spiffe://idp.xyz/ops-console` 的证书，服务 `GET /v1/ops/releases`、`/releases/{n}/routes`、`/releases/{n}/diff`；`KEEPER_OPS_ROLLBACK=1` 再服务 `POST /v1/ops/rollback`。服务端证书 `$ROOT/pki/keeper-ops.{crt,key}`（池自己的 CA 签，名字 `keeper-ops.idp.test`，一年，私钥 0600 属池的账号）。池清单里的 `keeper_ops` | 池的账号（看守本来就是它）；控制台只读 `keeper-ops.crt` 和 `ca.crt` |
| Fabric 的状态口（ADR-0032 决策 10） | `site.env` 写 `FABRIC_OPS_PORT` 的 Fabric 池：`<池名>-fabric.service`（gateway-fabric）多听 `127.0.0.1:<端口>`，`GET /v1/ops/fabric-status`；用的服务端证书就是 gateway-fabric 的那一张（名字 `FABRIC_SERVER_NAME`）。池清单里的 `fabric_status`；有它的池控制台认作「Fabric 发布的」，不给回滚 | 池的账号 |
| `$OPS_ROOT/etc/callers.json` | 调用方名单（调用方的名字；ADR-0032 决策 7），`ops.env` 写了 `CALLERS_FILE` 才给控制台加 `--callers-file`；由 root 用 `gk/onboard_client.py export-callers` 写，见下面「调用方名单」 | `0640 root:idp-ops-console` |

`$OPS_ROOT`（缺省 `/opt/idp-gateway/ops`）下：`bin/`、`ui/`（root）；`etc/roles.json`、`etc/pools.json`、可选的 `etc/callers.json`（root 写、控制台组可读，`0640 root:idp-ops-console`）；`ca/`（运维控制台客户端 CA：`ca.crt` 0644，`ca.key` 0600 只有 root 读，`ops-console.crt`）；`console/`（`0700`，控制台账号：客户端证书 `client.crt` 与私钥 `client.key`（`0600`），`console-audit.jsonl` `0600`）；`logs/`（`2750 idp-ops-logd:idp-ops-console`，setgid：logd 建的池目录和天文件继承控制台的组，天文件 `0640`）；`login/`（`0700` root：`.env` 没有密钥，`secrets.env` `0600` 有客户端密钥和 cookie 密钥）；`units/`（生成的单元，只生成，不装进 `/etc/systemd/system`）。

**`gateway-logd` 的流量计数（ADR-0032 工作包 3）。** 除了按天的日志文件，新的 `gateway-logd` 还在同一个日志目录（`logs/`）里写三样东西，都由它自己写、控制台只读：`<池>/<日期>.stats.jsonl`（每分钟一格：按后端的请求数、五类、被拦下的原因、网关 5xx、延迟直方图，和每小时的调用方表、按路由的表（ADR-0042））、`_logd/alive.json`（存活标记，每 5 秒写一次，带每个池最后一行是什么时候收到的）、`_logd/pending.json`（最近 6 分钟还没定下来的数，每 30 秒重算一次）。它们与天文件同保留期、同算进 `LOG_MAX_SIZE`，权限同天文件（`--file-mode`、`--dir-mode`，`_logd/` 目录建出来时继承 `logs/` 的组）；缺了或写坏了，`gateway-logd` 起来时在后台从天文件重建，不挡收日志。一分钟结束 6 分钟之后才落盘（拼一条请求的窗口是 5 分钟）。新参数都有缺省值，**已经装着的单元不用改**就能用新的二进制：`--alive-every 5s`、`--stats-every 30s`、`--settle-lag 6m`、`--max-callers 200`（每个池每小时的调用方表留多少个，其余并进「其它」；按路由的表留 2000 条，没有参数）；`gateway-logd --help` 有说明。存活标记超过 2 分钟没动，控制台的总览报「日志收集没在跑」（控制台的 `--log-stale-after`，缺省 2m）；没有标记文件（旧的 `gateway-logd`）同样会报，升级 `gateway-logd` 就好。重启时 UDP 收不到的那一段没有记录，计数里那几分钟显示为「没有数据」，不是 0。装到宿主机是单独的一步，这里没有动单元与脚本。

池清单由各池的 `site.env` 生成（看守的指标地址、限流服务管理口或 gateway-authz 操作员口的端口、各池 CA 的公开证书、日志里的池名；ADR-0032 起还有看守操作员口 `keeper_ops`（`KEEPER_OPS_PORT`）与 Fabric 状态口 `fabric_status`（`FABRIC_OPS_PORT`、`FABRIC_SERVER_NAME`），写了才有）。池清单只在控制台启动时读，改了要重启控制台。

**让池给控制台管（2026-12-03）。** 控制台只带**一张客户端证书**，由整机一份的「运维控制台客户端 CA」签（`$OPS_ROOT/ca/`，`ops` 第一次跑时做；证书 `spiffe://idp.xyz/ops-console`，只有 `clientAuth`，一年，CA 带名字约束：URI 主机只能是 `idp.xyz`）。每个池信这张 CA，**只在专给操作员写的口上**信，不在网关的数据路径上：入口池是限流服务的管理口（`--admin-client-ca`），出站池是 `gateway-authz` 的操作员口（`--ops-listen`、`--ops-client-ca`、`--ops-identity`，只提供撤销、恢复、封禁、解封和两张表的读，别的路径是 404）。开关在池的 `site.env`：`OPS_CA_FILE=$OPS_ROOT/ca/ca.crt`，出站池另写 `OPS_AUTHZ_PORT=<回环端口>`；`layout` 把 CA 的公开证书拷成 `$ROOT/pki/ops-ca.crt`，出站池另建可写的状态目录 `$ROOT/authz/state`（撤销表和封禁表，根文件系统仍只读）；叠加文件 `gateway-authz-ops.yml` 排在所有叠加文件的最后，把万邦/顺丰、接不接 Fabric 的几种 `command` 并成一条（`tests/contracts/test_ops_overlay.py` 对四种池各验一遍）。每个池的服务端证书仍由池自己的 CA 签，控制台按池验（池清单里每个池写自己 CA 的公开部分）。一个池的 CA 签的证书上不了别的池，操作员 CA 签的证书上不了任何池的网关一路。可以管几个入口池。

出站池的 `site.env` 没写 `OPS_AUTHZ_PORT` 时，控制台的「出站」页对它答 `revoker_not_configured`（`ops` 提醒一句）；原来的 `--revoker-identity` 仍在 `gateway-authz` 里，装好的池不用它，留着兼容。

### 从 `302123d` 的包升级到这一版

已经装在机器上的池（出站池带 `LOGD_ADDR`，入口池带 `LIMITER_ADMIN_PORT` 与 `LOGD_ADDR`）和控制台，按这个次序升（开发机上用 `302123d` 的包装一遍、再升过，见 ADR-0031 工作包 8）：

1. 各池 `site.env` 加 `OPS_CA_FILE=$OPS_ROOT/ca/ca.crt`（只是一个路径，值现在就能写；出站池另加 `OPS_AUTHZ_PORT`）。这时池的 `layout` 还不能跑：那个文件还不在。
2. 新包解开，`install.sh <ops.env> ops`：做 CA 与控制台的新证书（`console/client.{crt,key}`；旧的 `ops-console.{crt,key}` 不动，在跑的控制台还用着它们）、重写池清单与单元。**还不重启控制台**，池也没动。
3. 每个池：停看守，`layout`、`start`（入口池另 `config`），`install.sh <site.env> units <目录>` 重做单元并换进 `/etc/systemd/system/`，`daemon-reload`，起看守。出站池重建 `gateway-authz`，入口池重建限流服务；`layout` 还会把入口池 `pki/` 里没有私钥的旧 `ops-console.crt` 删掉。
4. 换进新的控制台单元，`systemctl restart idp-gateway-ops-console`（单元里的客户端证书换成 `client.{crt,key}`，没有了 `--client-ca`）。从第 3 步入口池重建到这一步之间，旧证书对着已经只信操作员 CA 的管理口，控制台管不了入口池（总览里它「读不到」）。
5. 旧的 `console/ops-console.{crt,key}` 现在没有用了，`rm` 掉。
6. 加第二个入口池：它的 `site.env` 写 `OPS_CA_FILE`，列进 `POOL_SITE_ENVS`，再跑一遍 `ops`（池清单多一项），重启控制台。

### 调用方名单（ADR-0032 决策 7）

「调用方」页和请求日志里把调用方的 `sub`（Gatekeeper 的客户端 id）显示成名字，靠一份名单文件。名单由 `gk/onboard_client.py export-callers` 从 Gatekeeper 读出来写成，控制台只读它，没有改它的口。

**这条命令要读生产 Gatekeeper（`gk.idp.xyz`）的管理接口，手工每次跑都要所有者当次的同意，以前的同意不算；唯一的例外是下面「每天自动导出」的定时器（所有者 2026-12-16 同意的常设安排，只有它）。** 它只读（每个租户读一次客户端列表），不改 Gatekeeper；但它用的是管理密钥。

在装机包的目录里，用 root，管理密钥只从环境变量读，不进命令行和 shell 历史：

```
read -rs ADMIN_API_KEY && export ADMIN_API_KEY
python3 gk/onboard_client.py export-callers --admin-url https://gk.idp.xyz \
    --tenant <租户 id>=<租户的名字>:internal --tenant <另一个租户 id>=<名字>:external \
    --out /opt/idp-gateway/ops/etc/callers.json
unset ADMIN_API_KEY
chown root:idp-ops-console /opt/idp-gateway/ops/etc/callers.json && chmod 0640 /opt/idp-gateway/ops/etc/callers.json
```

`--admin-url` 是 login-consent 的根地址，不带 `/admin/api`。`--tenant` 每个要列的租户写一次，`internal` 或 `external` 是页面上的分类；租户不存在就拒绝，什么也不写。`--out` 原子写（先写临时文件再改名），权限 `0640`，覆盖旧的；组属主脚本不管，要自己改成控制台的组（上面第三行），否则控制台读不到（属主 root、组 root、`0640`）。控制台拒绝符号链接和组或别人可写的文件。

接上控制台：`ops.env` 加 `CALLERS_FILE=/opt/idp-gateway/ops/etc/callers.json`（只能是 `$OPS_ROOT/etc/` 里的文件），跑一遍 `ops`（把已有文件的属主与权限放对；单元里多一行 `--callers-file`），换进新的控制台单元，重启控制台。**先导出、再写这一项**：不写，页面是「没有配置」；写了而文件还不在，页面是「读不到」（`the file does not exist`，每次请求再试一次，文件一出现就读到）。名单变了控制台自己重读，之后重新导出不用重启。两处量到的细节：文件已经被组可写时控制台报 `must not be writable by group or others`，`ops` 把权限改成 0640 之后控制台**不会马上重读**（它按文件的大小和修改时间判断变没变，改权限不算）：`touch` 一下那个文件，或重新导出一次。名单里没有的调用方页面照常显示它的 `sub`。

#### 每天自动导出（所有者 2026-12-16 同意的常设安排）

`install.sh <ops.env> ops` 在 `ops.env` 写了下面的键时，多生成两个单元：`idp-gateway-ops-callers-export.service`（oneshot）和 `idp-gateway-ops-callers-export.timer`，同样只生成在 `$OPS_ROOT/units/`，不装、不启用。定时器每天一次（缺省本机时间 04:20，再随机晚最多 30 分钟；关机错过了开机后补一次）起这个服务，服务就是上面那条 `export-callers`：**每天用管理密钥读一次生产 Gatekeeper 的管理接口（每个租户的客户端列表，只 GET），那边什么也不写**，把名单原子地写到 `CALLERS_FILE`（`root:<控制台组>`、`0640`）。控制台自己重读（每次导出是一个新文件，`generated_at` 也变，所以内容没变也会被当成新的），不用重启。不写这些键，`ops` 的输出与没有这个功能时一字不差，也不会往 `$OPS_ROOT/bin/` 里多放脚本。

| `ops.env` 的键 | 意思 |
|---|---|
| `CALLERS_EXPORT_ADMIN_URL` | Gatekeeper login-consent 的根，不带 `/admin/api`。宿主机上是 `http://127.0.0.1:3000` |
| `CALLERS_EXPORT_KEY_FILE` | 一个 env 风格的文件，里面有 `ADMIN_API_KEY=…` 一行（可带 `export `、可整个括在引号里）。宿主机上就是 Gatekeeper 的 `/root/idp/idp-gatekeeper/deploy/compose/.env`。**只取这一行**：脚本 `callers_export.py` 自己读它，密钥只放进唯一一个子进程（`onboard_client.py`）的环境变量，不打印、不写任何地方；单元里没有 `EnvironmentFile=`，那个文件里别的密钥不会进进程 |
| `CALLERS_EXPORT_TENANTS` | 要导出的租户，**用分号隔开**，每个 `ID=名字:internal` 或 `ID=名字:external`。名字里可以有空格、冒号和中文（`t1=IDP Gateway 沙箱联调:internal`），不能有分号；整个值用单引号括起来。写进单元时每个词都加了引号，空格和 `$`、`%` 不会被拆或被 systemd 展开 |
| `CALLERS_EXPORT_ONCALENDAR` | 可空。systemd 的日历写法，缺省 `*-*-* 04:20:00`（本机时间） |
| `CALLERS_FILE` | 上面已有的那一项，导出写到这里；写了导出的键就必须写它 |

`ops` 还把 `callers_export.py` 和 `onboard_client.py` 放进 `$OPS_ROOT/bin/`（`0755`，root 的）：单元指向这里，不指向安装包的目录，包删了也照常跑。

**单元怎么加固的。** 它以 root 跑（要读密钥文件、写 `root:控制台组` 的名单）；密钥文件是 root 的 `0600` 文件时不需要任何 capability（别的情形见下一段）：`Group=` 是控制台的组，新文件天生就是 `root:<控制台组>`（所以不用 chown，也没有「文件换了、控制台还读不了」的空档）；`$OPS_ROOT/etc` 属 root、`0750`，root 作为属主就能写；密钥文件 `0600` 属 root，同理。`CapabilityBoundingSet=` 与 `AmbientCapabilities=` 都是空的，`NoNewPrivileges`，`ProtectSystem=strict` 且只有 `$OPS_ROOT/etc` 可写，`ProtectHome=tmpfs`（`/root`、`/home` 清空）再用 `BindReadOnlyPaths=` 只把密钥文件那一个文件绑进来，`PrivateTmp`、`PrivateDevices`、`RestrictAddressFamilies=AF_INET AF_INET6`、`MemoryDenyWriteExecute`、`SystemCallFilter=@system-service` 去掉 `@privileged @resources`，`RestrictSUIDSGID`；Gatekeeper 在回环地址时再加 `IPAddressDeny=any` 与 `IPAddressAllow=localhost`。在开发机上不是 root，用用户级的 systemd（去掉 `User=`、`Group=`，路径换到不在 `/tmp`、`/home`、`/run/user` 下的目录，因为 `PrivateTmp` 与 `ProtectHome` 把它们藏起来）把这整套加固加上替身 Gatekeeper 真起过：名字、引号、绑一个文件进 `ProtectHome=tmpfs`、写名单、缺密钥行时的失败都对。**没有在开发机上验过的**：真的以 `User=root`、空的 capability 集在宿主机上写 `root:控制台组` 的文件（理由在上面，要在宿主机上看一次 `ls -l` 才算数）、`/root` 下那个真的密钥文件被绑进来、`IPAddressAllow=localhost` 在宿主机的内核上放行 `127.0.0.1:3000`、定时器真的到点起。

**密钥文件不是 root 的 `0600` 文件时（宿主机上就是这样：Gatekeeper 的 `.env` 是 `660`，属另一个项目的账号 `idp-vanity`，不许改它的属主和权限）。** 空的 capability 集下 root 对这个文件只是「别人」，读不了（`cannot read the key file … (PermissionError)`）。所以 `ops` 在生成单元时看一眼密钥文件的属主和权限位（只看 `stat`，不读内容）：属 root 且属主有读权限，就保持空集；否则（不属 root，或属主没有读权限）单元的 `CapabilityBoundingSet=` 写成唯一的一项 `CAP_DAC_READ_SEARCH`，并把原因（例如 `uid 1002, mode 660`）写成单元开头的注释，`ops` 也打印一行。`AmbientCapabilities=` 仍是空的：root 起的服务，有效集就是边界集，不需要环境集。密钥文件在 `ops` 跑的时候还不存在：按空集生成并提醒，文件放好之后再跑一遍 `ops`。**之后文件的属主或权限变了**（改成 root 的 0600 不会出问题，多给的 capability 只是用不上；变成别人的才会）：单元读不了，以同样那一句话失败，旧名单原样在；再跑一遍 `ops`、换进单元、`daemon-reload` 就重新决定。

**`CAP_DAC_READ_SEARCH` 让这个进程读到什么，要说清楚。** 它绕过文件的读权限和目录的搜索权限：进程看得见的任何文件它都读得了，**包括 `/etc/shadow`、`/etc/ssh` 里的主机私钥、其它池的 `secrets` 与私钥、`$OPS_ROOT/ca/ca.key`**；它不能写（没有 `CAP_DAC_OVERRIDE`，`ProtectSystem=strict` 下也只有 `$OPS_ROOT/etc` 可写）。这个进程只跑 `callers_export.py` 与 `onboard_client.py` 这两个小脚本，只连 Gatekeeper 一个地址，所以风险是这两个脚本被攻破而不是日常的，但不是无害的。加了这项之后顺手收小的（每一项都有 `systemd-analyze verify` 和用户级真跑过）：`SystemCallFilter=~open_by_handle_at name_to_handle_at`（这项 capability 加 `open_by_handle_at` 能绕过挂载命名空间读底下整个文件系统，`@system-service` 里有它）；`TemporaryFileSystem=` 把 `$OPS_ROOT` 的上一级目录（缺省 `/opt/idp-gateway`，其它池住在里面）换成空的，只把 `$OPS_ROOT/bin`（只读）和 `$OPS_ROOT/etc`（可写）绑回来，`/var`、`/srv`、`/mnt`、`/media`、`/boot` 同样换成空的（`$OPS_ROOT` 或密钥文件在它们下面时不换）；`InaccessiblePaths=` 盖住 `/etc/shadow`、`/etc/gshadow`、`/etc/ssh`、`/etc/ssl/private`、`/etc/sudoers*`。**没有收的**：`/etc`、`/usr`、`/run` 等其余可见的东西，和宿主机上密钥文件所在的路径（`/root` 换成空的、只绑进那一个文件，别处不可见）。真以 root 带这项 capability 在宿主机上跑，和上面一样，没有在开发机上验过（开发机上验了：单元被 systemd 接受、绑与空目录起作用、其它池的目录看不到、`/etc/ssh` 进不去、读不了密钥时失败信息和旧名单不动）。

**失败是看得见的，旧名单原样在。** 密钥那一行缺或是空的、读不了密钥文件、Gatekeeper 连不上或答错、租户不存在：服务以非 0 退出，journal 里有一行原因（不含密钥；`callers-export: failed … the names file is unchanged`，前面一行是 `onboard_client.py` 自己说的原因），`systemctl status` 是 `failed`。`onboard_client.py` 先读完所有租户才换文件，所以失败时旧文件一个字节没动，控制台继续用它。**控制台页面不会因为导出失败而报：** 它判「名单旧了」只看名单里的 `generated_at`，超过 30 天才说「名单可能旧了」，不看文件的修改时间。每天一次的节奏下，这条线是连着失败三十天才亮；所以导出失败要看 systemd（下面的 `systemctl status`），不要等页面。阈值不用改。

**装、启用、手动跑、看结果、关掉。**

```
install /opt/idp-gateway/ops/units/idp-gateway-ops-callers-export.{service,timer} /etc/systemd/system/
systemctl daemon-reload
systemctl enable --now idp-gateway-ops-callers-export.timer      # 只启用定时器，服务不用 enable
systemctl start idp-gateway-ops-callers-export.service           # 手动跑一次，同一个单元；oneshot，跑完才返回
systemctl status idp-gateway-ops-callers-export.service          # 上次的结果：Result、退出码
journalctl -u idp-gateway-ops-callers-export.service -n 20       # 一次导出说了什么
systemctl list-timers idp-gateway-ops-callers-export.timer       # 下次什么时候跑
systemctl disable --now idp-gateway-ops-callers-export.timer     # 关掉：以后不自动读 Gatekeeper
```

**已经装着控制台的机器上加这个功能：**

1. 宿主机上的 `ops.env` 加四项（`CALLERS_FILE` 已经有就不用再加）：`CALLERS_EXPORT_ADMIN_URL=http://127.0.0.1:3000`、`CALLERS_EXPORT_KEY_FILE=/root/idp/idp-gatekeeper/deploy/compose/.env`、`CALLERS_EXPORT_TENANTS='<id>=<名字>:internal;<id>=<名字>:external'`，`CALLERS_EXPORT_ONCALENDAR` 要改时间才写。
2. 用新的包跑 `install.sh <ops.env> ops`。控制台、日志、登录那四个单元的字节不变（`diff` 与现在 `$OPS_ROOT/units/` 里的应该一样）；`$OPS_ROOT/bin/` 多两个脚本，`$OPS_ROOT/units/` 多两个单元。
3. `install` 两个单元到 `/etc/systemd/system/`，`systemctl daemon-reload`。
4. `systemctl enable --now idp-gateway-ops-callers-export.timer`。
5. 手动起一次：`systemctl start idp-gateway-ops-callers-export.service`，期望退出 0。
6. 验：`ls -l /opt/idp-gateway/ops/etc/callers.json` 是 `-rw-r----- root idp-ops-console`；文件里的 `generated_at` 是刚才；控制台「调用方」页的名单状态是新的生成时间，不用重启；`journalctl -u idp-gateway-ops-callers-export.service -n 5` 里没有密钥；`systemctl list-timers` 有下次的时间。

### 从 `4a8367a` 的包升级到这一版（ADR-0032）

这一版比 `4a8367a` 多的东西，装机脚本现在都能装：看守的操作员口（控制台读发布历史、路由和差别）、可选的回滚、Fabric 的状态口、调用方名单，和回滚要的两层代理超时。下面是对着这样一台机器写的：`4a8367a` 的包装了三个池，入口池 `ingress`（限流服务，`LIMITER_ADMIN_PORT`）、出站池 `sfintl`（手写快照发布，`OPS_AUTHZ_PORT`）、出站池 `wanbexpress`（由 gateway-fabric 发布，`FABRIC_*`）；三个 `site.env` 已经有 `OPS_CA_FILE`、`STAGING_PORT`、`GATEWAY_IMAGE`；`$OPS_ROOT` 下的控制台和 `gateway-logd` 二进制已经手工换成 `29cd806`，单元和 `pools.json` 还是 `4a8367a` 生成的。

**这一版的包（`29cd806` 起）里 `deploy/compose` 与 `deploy/install/compose` 的 compose 文件和 `4a8367a` 的一字不差**（`git diff 4a8367a 29cd806 -- deploy/` 只有 README、`gk/onboard_client.py` 与它的测试、`mkfabric.py` 的三行，没有 compose 文件）。所以升级里没有一步会因为 compose 模型变了而重建池的容器。二进制变了的有：`gateway-control`（看守，宿主机进程）、`gateway-fabric`（宿主机进程）、`gateway-console`、`gateway-logd`，以及两个在容器里跑的：`gateway-limiter`（多了用量的读口）和 `gateway-authz`（令牌桶多了只读的统计，行为不变）；`provider-signer` 的源码没变。容器里的两个二进制是单文件绑定挂载：`layout` 用 `install` 换文件，换的是新 inode，**在跑的容器仍然是旧二进制，直到它被重建**；`start` 只在 compose 模型变了或它比较的几个配置文件变了才重建，二进制变了它看不到，所以**升级的步骤里 `start` 一个容器都不会重建**。这也是下面不跑 `config`、`start` 的原因：快照、配置、compose 模型都没变，跑它们只会重发布同一份快照。要让限流服务用上新二进制（控制台的用量页要它），见最后的「可选」。

开发机上把这条路演练过（`4a8367a` 的包装一个入口池，再按下面升级，非 root、没有 systemd，单元里的命令用生成的 `ExecStart` 直接起；详见这一节末尾的「演练量到的」），**不是真机上跑过**。

**1. 拿新包，备份。** 新包解开在旧包旁边（旧包留着，退回用），`sha256sum -c SHA256SUMS`，`cat SOURCE` 应是 `29cd806` 或之后的提交。备份：三个 `site.env`、`ops.env`、`/etc/systemd/system/idp-gateway-*.service`、`$OPS_ROOT/etc/pools.json`、宿主机 nginx 的 `idp-gateway-ops-location.conf`、`$OPS_ROOT/login/oauth2-proxy.yaml`。不动请求路径、不重启任何东西。

**2. 改输入。** 只加，不删；不加的池一字不变。端口先用 `ss -ltn` 看一下空不空，每个池、每个口一个，不能与别的池的口或本池的 `READBACK_PORT`、`STAGING_PORT`、`KEEPER_METRICS_LISTEN`、`OPS_AUTHZ_PORT`、`LIMITER_ADMIN_PORT`、`FABRIC_AUTHZ_PORT` 重（`install.sh` 核对本池的，`ops` 核对各池之间的）：

| 池 | 加什么 |
|---|---|
| `ingress` | `KEEPER_OPS_PORT=9651`；要控制台能回滚它的话再加 `KEEPER_OPS_ROLLBACK=1` |
| `sfintl` | `KEEPER_OPS_PORT=9652`；`KEEPER_OPS_ROLLBACK=1` 同上 |
| `wanbexpress`（Fabric） | `KEEPER_OPS_PORT=9653`、`FABRIC_OPS_PORT=29111`。**不要写** `KEEPER_OPS_ROLLBACK`：`install.sh` 拒绝（写这个池的只有 gateway-fabric，ADR-0032 决策 11），控制台对有 `fabric_status` 的池也不给回滚 |

端口数字只是例子。`KEEPER_OPS_ROLLBACK=1` 开不开是所有者的决定：开了，控制台的操作员能在页面上把这个池回滚到历史里到过 ACTIVE 的一条（热换，不重启网关，看守最多做 90 秒），写进发布历史和控制台的审计。不开就只读。这两个池可以先只写 `KEEPER_OPS_PORT`，以后再加 `KEEPER_OPS_ROLLBACK=1`、重做单元、重启看守。**网关容器用 `local`/`none` 驱动（OTLP 的第二阶段）的池，回到没有 `otlp:` 的旧发布会让它一条请求也不记：看守的口答 422 `would_lose_records` 挡下，发布列表里那几条没有回滚的按钮**（见「从「头与正文走 syslog」的包升级到 OTLP 通道」一节的「回滚不会让一个池没有请求记录」）。

**3. 每个池（一个一个来；先 `sfintl`，再 `ingress`，最后 Fabric 的 `wanbexpress`）。** 用新包的 `install/install.sh`，root：

1. `install.sh <site.env> layout`。做什么：把新包的 `bin/*` 换进 `$ROOT/bin/`（新 inode）；做 `pki/keeper-ops.{crt,key}`（池的 CA 签，一年，私钥 `0600` 属池的账号；`ca.key` 仍只有 root）；整份重写 `.env`、front 与桥的配置（内容与以前相同，`cmp` 一下备份）。**不碰任何容器，请求路径没有中断。** 入口池若控制台改过限额，`layout` 拒绝（退出码 3，什么也没动）：先 `install.sh <site.env> limits-export`，再 `layout`。验证：`ls -l $ROOT/pki/keeper-ops.*`（crt `0644`，key `0600`，属池的账号）；`cmp $ROOT/deploy/compose/.env <备份的 .env>` 无差别；`docker ps` 里容器的启动时间都没变。
2. 生成单元：普通池 `install.sh <site.env> units <目录>`；Fabric 池 `install.sh <site.env> fabric`（单元在 `$ROOT/fabric/units/`，它还核对手写快照与目录、不动池，要 PyYAML，要 `FABRIC_CLIENT_CSR` 在；它多生成 `<池名>-fabric.service`）。`diff <目录>/<池名>-keep.service /etc/systemd/system/<池名>-keep.service`：只应该多出一段 `--ops-listen … --ops-client-ca … --ops-identity spiffe://idp.xyz/ops-console --ops-tls-cert … --ops-tls-key …`，开了回滚的再多 `--ops-allow-rollback --image … --staging-publish 127.0.0.1:<STAGING_PORT> --staging-container-port 8443 --staging-tls-dir … --staging-work-dir … --staging-name <池名>-scratch`。池的开机单元 `<池名>.service` 应与已装的一字不差（`diff` 为空）：不要为它重启池。
3. 换看守的单元：`systemctl stop <池名>-keep.service`；`install -m 0644 <目录>/<池名>-keep.service /etc/systemd/system/`；`systemctl daemon-reload`；`systemctl start <池名>-keep.service`。**池照常服务，请求路径没有中断**；看守停着的那几秒没人给容器兜底（那几秒里有容器死了，要等看守起来才被拉起）。看守起来先对一次账，`journalctl -u <池名>-keep.service` 里没有错误行。
4. 验证操作员口（控制台的客户端证书只有 root 和控制台账号读得到）：

   ```
   O=/opt/idp-gateway/ops/console; P=<ROOT>/pki
   curl -s --cacert $P/ca.crt --cert $O/client.crt --key $O/client.key \
     --resolve keeper-ops.idp.test:<KEEPER_OPS_PORT>:127.0.0.1 https://keeper-ops.idp.test:<KEEPER_OPS_PORT>/v1/ops/releases
   ```
   应给出这个池的发布列表 JSON，`"rollback_enabled"` 与 `KEEPER_OPS_ROLLBACK` 一致。再用池自己的 CA 签的证书试一次，必须失败：把 `--cert`、`--key` 换成 `$P/publisher.crt`、`$P/publisher.key`，curl 以 56 退出（`tlsv1 alert unknown ca`）。不带证书同样失败。
5. 只有 Fabric 池：换 `gateway-fabric` 的单元之前看 Fabric 有没有没结束的发布：`python3 <包>/install/mkfabric.py open $ROOT/fabric/state/state.json`，要是 `0`；不是 0 就等。然后 `install -m 0644 $ROOT/fabric/units/<池名>-fabric.service /etc/systemd/system/`（Fabric 池的三个单元都在 `$ROOT/fabric/units/`，第 2、3 步里的 `<目录>` 就是它），`daemon-reload`，`systemctl restart <池名>-fabric.service`。gateway-fabric 停的几秒里 Fabric 的请求连不上，它会重试；**请求路径没有中断**。验证状态口：

   ```
   curl -s --cacert $P/ca.crt --cert $O/client.crt --key $O/client.key \
     --resolve <FABRIC_SERVER_NAME>:<FABRIC_OPS_PORT>:127.0.0.1 https://<FABRIC_SERVER_NAME>:<FABRIC_OPS_PORT>/v1/ops/fabric-status
   ```

**4. `install.sh <ops.env> ops`**（所有池的看守都起来之后）。做什么：重写 `$OPS_ROOT/etc/pools.json`（每个有 `KEEPER_OPS_PORT` 的池多一项 `keeper_ops`：`127.0.0.1:<端口>`、名字 `keeper-ops.idp.test`、池的 `pki/ca.crt`；每个有 `FABRIC_OPS_PORT` 的池多一项 `fabric_status`：`127.0.0.1:<端口>`、名字 `FABRIC_SERVER_NAME`、池的 `pki/ca.crt`），重写单元（`$OPS_ROOT/units/`）、页面（`ui/` 整个换）、二进制、`login/oauth2-proxy.yaml`（多了上游超时 120 秒）。cookie 密钥与客户端密钥不动。**什么都不重启、不碰池。** 验证：`diff` 旧备份的 `pools.json`，只多了上面两种项；`$OPS_ROOT/units/` 里四个单元与 `/etc/systemd/system/` 里的一字不差（这一步还没加 `CALLERS_FILE`）。

**5. 两层代理的超时（回滚要等最多 100 秒，缺省的会在 15 秒、30 秒切断）。** 控制台等看守最多 100 秒（`--rollback-timeout`），看守自己最多 90 秒；里层要先到，操作员才看到控制台说的「不知道做成没有」，不是代理的 502 或 504。由里到外：控制台 100 秒、oauth2-proxy 上游超时 120 秒、nginx 130 秒。

- oauth2-proxy：第 4 步已把新的 `oauth2-proxy.yaml` 放进 `$OPS_ROOT/login/`（上游加了 `timeout: 120s`；oauth2-proxy 7.15.6 的缺省是 30 秒，开发机上对着真的镜像量到：缺省时一个 40 秒的请求在 30.03 秒得到 502，写了 120s 得到 200）。配置只在启动时读：`cd $OPS_ROOT/login && docker compose -p idp-gateway-ops-login -f oauth2-proxy.yml up -d --force-recreate`。`/ops/` 有几秒的 502，会话在 cookie 里，不用重新登录。验证：`docker inspect -f '{{.State.StartedAt}}' idp-gateway-ops-login-login-1` 晚于第 4 步；`grep timeout $OPS_ROOT/login/oauth2-proxy.yaml`。
- nginx：**已经装好的 `/etc/nginx/snippets/idp-gateway-ops-location.conf` 要手工改**（包里的样例改了，但装好的不会自己变）。在 `location ^~ /ops/ { … }` 里面、`location ^~ /ops/oauth2/ { … }` 那一段之后、`/ops/` 自己的闭括号之前，加上：

  ```
      location = /ops/v1/pools/rollback {
          proxy_read_timeout 130s;
          proxy_pass http://127.0.0.1:4180;
      }
  ```
  `4180` 要与 `ops.env` 的 `LOGIN_LISTEN` 一致（与同一文件里别处的 `proxy_pass` 相同）。它必须嵌套在 `/ops/` 里面，不要写成与它并列的 `location`：嵌套的从 `/ops/` 继承 `add_header` 的四条（HSTS、nosniff、CSP、Referrer-Policy）、`proxy_cookie_flags`（会话 cookie 的 `SameSite=Strict`）、`proxy_set_header`（含清空 `X-Forwarded-Access-Token`）、`client_max_body_size`、`proxy_next_upstream off`；并列的要把这些全抄一遍，漏一条就是少一道防线（`add_header` 在一个 location 里只要写了一条，server 级与外层的就一条都不继承）。只有 `proxy_pass` 不继承，所以重写。精确匹配 `=` 只管这一个路径，别的接口仍是 15 秒。`nginx -t && systemctl reload nginx`（平滑重载，不断连接）。在开发机上用 nginx 1.27 和一个慢的上游量过：这一段上 20 秒的应答得到 200，带全四个头、cookie 被改成 `SameSite=Strict`、浏览器自己送来的 `X-Forwarded-Access-Token` 被清空；别的路径与 `/ops/v1/pools/rollback/x` 在 15.01 秒得到 504。

**6. 重启控制台。** 池清单只在控制台启动时读：`systemctl restart idp-gateway-ops-console`。控制台停几秒，`/ops/` 有几秒的 502，池不受影响；没有写到一半的东西（它没有后台写）。验证：`install.sh <ops.env> ops-status`；浏览器登录 `https://gw.idp.xyz/ops/`，打开池页：发布列表有、点一条看得到路由和与上一条的差别；开了回滚的池，历史里到过 ACTIVE、又不是当前在用的那几条有「回滚」按钮；`wanbexpress` 显示它由 Fabric 发布，没有回滚按钮，有 Fabric 的状态。

**7. 调用方名单（要所有者当次同意读生产 Gatekeeper）。** 见上面「调用方名单」：导出、`ops.env` 加 `CALLERS_FILE`、再跑 `ops`、换进控制台单元（`diff` 应只多一行 `--callers-file`）、`daemon-reload`、重启控制台。可以晚点做，不挡前面几步。

**可选：让限流服务用上新二进制。** 重建一次容器：`cd $ROOT/deploy/compose && runuser -u <RUN_USER> -- docker compose -p <池名> $(printf -- '-f %s ' <FILES，即 install.sh 里这个池的文件列表>) up -d --force-recreate --no-deps gateway-limiter`，再 `docker compose … run --rm --no-deps egress forget`（看守的 `--tend-pinned` 会自己处理，但手工做就都做）。限流服务那一跳有约 1 秒的 503（上次开发机上量到 1 个 503，约 1 秒），桶被重置。`gateway-authz` 的二进制不需要换：它的改动不改行为。不做这一步池照常服务，只是控制台看不到限流的用量，直到容器下一次被重建。

**每一步的退回。**

- 第 3 步（某个池）：`site.env` 去掉新加的几行，用旧包的 `install.sh` 跑 `layout`（换回旧二进制）和 `units`（`fabric` 池用 `fabric`），换回备份的单元，`daemon-reload`，重启看守（和 `gateway-fabric`）；`pki/keeper-ops.*` 留着无害，要删就删（回滚的开关只在看守的命令行里，单元换回去就关了）。只关回滚：去掉 `KEEPER_OPS_ROLLBACK=1`，`units`，换单元，重启看守，别的不动。
- 第 4 步：`site.env` 去掉键之后再跑一遍 `ops`，`pools.json` 就与旧的一字不差（开发机上量过）；或直接恢复备份。
- 第 5 步：恢复备份的 `oauth2-proxy.yaml` 与 nginx 片段，同样重建、`reload`。
- 第 6、7 步：恢复备份的控制台单元，`ops.env` 去掉 `CALLERS_FILE`，`ops`，重启控制台。名单文件留着无害。

**演练量到的**（开发机，非 root，没有 systemd；单元里的命令用生成的 `ExecStart` 原样起；`4a8367a` 的包装一个入口池再升级）：

- 键都不写时，新包生成的看守单元与 `4a8367a` 的包生成的逐字节相同，`pools.json`、控制台单元也逐字节相同。
- 升到这一版：`layout` 做出 `keeper-ops.{crt,key}`（`0644`、`0600`），没有一个容器被动；用生成的单元起看守，操作员口听在 `127.0.0.1:<端口>`；用 `ops` 做出的控制台证书调：发布列表、某一条的路由、两条之间的差别都对；池的 CA 签的证书（`publisher.crt`）、没有证书、名字不对都失败。两次发布之后，开了回滚的看守回滚一次：`result: done`，`outcome: ACTIVE`，历史里多一条 `command: rollback`，用时约 2.6 秒；经控制台的 `POST /ops/v1/pools/rollback` 再回滚一次，200，约 1.8 秒。
- 用 `ops` 生成的参数和 `pools.json` 起的 `gateway-console`，用本机一把 RSA 密钥签的令牌调 `/ops/v1/pools/releases`，读到了这个池的发布列表；`/ops/v1/callers/names` 文件不在时是 `unreadable`，写上名单、权限放对（`touch` 一下）之后是 `ok`。
- 整个升级过程中（`layout`、换单元、重启看守、第二次发布、回滚）每 0.25 秒从 `front` 打一次请求，约 400 次，没有一次 5xx。
- **没有做**：真机；root 和 systemd 下的账号、属主、单元；Fabric 池（`gateway-fabric` 的状态口只验了单元里的参数被真的程序的解析器接受，没有起一个 Fabric 池）；真的 Gatekeeper 与 `export-callers`；真的页面（只用 `CONSOLE_DIST` 的空页面，页面上的池页没有看）；限流服务的重建。

### 从 `8d9bd01` 的包升级到这一版（ADR-0033：记头与正文）

这一版让网关的访问日志多记请求与应答的头和正文（每个正文最多 2000 个字符，带凭证的头在网关里缩短，整串不出网关），`gateway-logd` 把它们拆到 `<池>/<日>.bodies.jsonl`，元数据行多一个 `req_id`。设计、字段和限制在 [ADR-0033](../../docs/adr/ADR-0033.md)。下面是对着这样一台机器写的：`8d9bd01` 的包装了三个池，入口池 `ingress`（`KIND=ingress`，规格经 `install.sh config`、`start` 发布）、出站池 `sfintl`（手写快照，`deploy/providers/sfintl`）、出站池 `wanbexpress`（由 gateway-fabric 从 `fabric/pool-base.json` 发布，`install.sh start` 对它拒绝；Fabric 最近一次发布是 2026-12-08）；每个池的看守有操作员口；日志经 docker 的 syslog 驱动走 UDP 到 `127.0.0.1:5140` 的 `gateway-logd`（单元 `idp-gateway-ops-logd`），控制台是 `idp-gateway-ops-console`。

**这一版的包和 `8d9bd01` 的差别（`git diff 8d9bd01 <这一版> -- deploy` 与对两个包的二进制逐个 `cmp` 看过）。**

- `deploy/` 下只有两份承运商的 `agentgateway.yaml`（访问日志多九个字段）和新文件 `install/udpcheck.py`。**compose 文件、`mkunits.py`、`mkops.py`、`install.sh`、`ops.sh` 一字没变**：`units` 生成的单元与旧包生成的逐字节相同（演练里 `diff -r` 为空），`ops` 生成的四个单元也不会变。所以升级里没有一步要换 `/etc/systemd/system/` 里的单元，也没有一个池的容器会因为 compose 模型变了而重建。
- 二进制变了的是 `gateway-control`（编译器在里面：入口池的 `config` 和 Fabric 池的编译都用它）、`gateway-fabric`、`gateway-logd`、`gateway-console`（只是重新编，不是这一版的功能；控制台一半的页面要等包里带着它，看 `SOURCE`）。**`gateway-authz`、`gateway-limiter`、`provider-signer` 与 `8d9bd01` 的逐字节相同**，容器里跑的三个都不用换，更不用重建。
- 网关的 agentgateway 版本不变（1.7.0，同一个镜像摘要）；新字段是 1.7.0 上量过的表达式（ADR-0033 的「量到的」）。`GATEWAY_IMAGE` 与 `8d9bd01` 不同的话先别升。

**次序和每一步的中断。**

| 步 | 做什么 | 中断 |
|---|---|---|
| 0 | 备份；预检回环 | 没有 |
| 1 | `gateway-logd` 换二进制、重启 | 重启的那 1 秒左右没有请求记录（UDP，不补）；请求不受影响 |
| 2 | 手写发布的池（`sfintl`、`ingress`）：`layout`、`config`、`start` | 没有：热发布，不重启网关，不重建容器；演练里每 0.25 秒一个探测，约 25 秒 99 个，全是 200 |
| 3 | Fabric 的池（`wanbexpress`）：`layout`、`config`，重启 `gateway-fabric` | 请求路径没有；**配置到 Fabric 下一次发布意图才变** |
| 4 | 控制台换二进制和页面、重启 | `/ops/` 几秒的 502，池不受影响 |

logd 一定先于网关：旧的 `gateway-logd` 收到带新字段的行不会出错（字段是带引号的字符串，旧的读法照样读完），但认不得它们：元数据行照写，`req_id` 和正文丢掉；要是行超过 16 KB，旧的把它记成 `malformed`。顺序反了，那一段的头和正文就没了。

**0. 备份、预检。**

- 新包解开在旧包旁边（旧包留着），`sha256sum -c SHA256SUMS`，`cat SOURCE` 要是包含这一版的提交。备份：三个 `site.env`、`ops.env`、`/etc/systemd/system/idp-gateway-*.service`、每个池的 `$ROOT/control/snapshots/pool.yaml` 与 `$ROOT/deploy/compose/.env`、`$OPS_ROOT/bin/gateway-logd` 与 `gateway-console`（退回用）。记下每个池现在的发布历史：`$ROOT/bin/gateway-control releases --history-dir $ROOT/pool/history --pool <POOL_NAME> --config-dir $ROOT/pool/config`（出站池的 `<POOL_NAME>` 是 `idp-gateway-pool-…`）。
- **预检：这台机器的回环能不能带 16 KB 的 UDP 数据报。** 一行带头和正文的日志最长约 16 KB（`docker` 的 syslog 驱动把一行整个当一个数据报发，上限 16384 字节加约 100 字节的头）；回环要是丢大数据报，**整行丢掉，元数据一起**，没有任何痕迹。开发机的 `127.0.0.1` 就是这样（超过 1472 字节全丢，WSL2 的镜像网络；ADR-0033 第 20 条），一台正常的 Linux 机器的 `lo`（MTU 65536）不会。**在动任何东西之前**，在宿主机上：

  ```
  python3 -I <新包>/install/udpcheck.py
  ```

  它在一个空闲的 UDP 端口（内核挑，不是 5140）上监听，自己给自己发 1472、4000、8000、16000、16500、17000 字节的数据报，只读不写别处，什么也不改。要的是最后一行 `udpcheck: every size arrived whole`，退出码 0。**不是这一行就不往下走**：看 `ip -br link show lo`（MTU 应是 65536）和 `ip route get 127.0.0.1`（应走 `dev lo`）；修好之前升级会让每个带大正文的请求在日志里消失。（开发机上这条命令对 `127.0.0.1` 的结果：`FAILED for [4000, 8000, 16000, 16500, 17000]`，退出码 1；对 `--host ::1` 全过。）

**1. `gateway-logd`（先）。** `install.sh <ops.env> ops`：做什么：把新包的 `gateway-logd`、`gateway-console`、页面换进 `$OPS_ROOT/bin`、`ui/`，重写 `pools.json`、单元（与现在的逐字节相同）、池的 `gateway-control` 副本（jwks 单元用的）；**什么都不重启**，`bin` 里是新 inode，在跑的 logd、控制台仍是旧二进制。然后 `systemctl restart idp-gateway-ops-logd`。**单元不用改**：`ExecStart` 里那八项（`--listen 127.0.0.1:5140 --dir … --pools ingress,wanbexpress,sfintl --retention-days 14 --max-size 5GiB --dir-mode 0750 --file-mode 0640`）照旧；新旗标 `--body-buffer-limit` 缺省是 2 MiB，就是网关的 `maxBufferSize` 缺省，编译器和两份手写配置都没有改它（契约测试查这两点），所以不写。验证：`systemctl is-active idp-gateway-ops-logd`；它的标准错误（`journalctl -u idp-gateway-ops-logd`）里有 `listening on 127.0.0.1:5140`；起来后各池的计数行里多了 `bodies_kept`、`bodies_dropped`（网关还没发新字段时是 0）。

**2. 手写发布的池：`sfintl`，再 `ingress`。** 每个池一遍，用新包的 `install/install.sh`，root，**看守不用停**：

```
install.sh <site.env> layout
install.sh <site.env> config
NOTE='adr-0033 headers and bodies' install.sh <site.env> start
```

- `layout`：把新包的 `bin/*` 换进 `$ROOT/bin/`（新 inode），整份重写 `.env`、front 与桥的配置（内容与以前相同）。**不碰容器。** 入口池若控制台改过限额，`layout` 拒绝（退出码 3，什么也没动）：先 `limits-export`，见「限流服务」。
- `config`：重新做快照 `control/snapshots/pool.yaml`。出站池是包里 `providers/*.agentgateway.yaml` 换上签发者和主机名；入口池是 `$ROOT/bin/gateway-control compile` 对 `control/ingress-spec.json` 编（**这时 `bin/` 已经是新的，编出来的有新字段**）。只写快照文件，不发布；`config.yaml`（启动用的那份）已经有了，不动。与旧快照的差别只有 `accessLog.add` 多九个字段（手写文件里连注释共 14 行，全是新增；演练量过）。
- `start`：`compose up -d`（compose 模型没变，**一个服务都不重建**；演练里 `agentgateway`、`front`、`gateway-limiter`、`backend-bridge`、`gateway-authz`、`pdp-mtls`、`provider-signer` 的容器编号和启动时间都没变）；`egress forget` 与几个一次性的工具容器（`egress`、`confirm`、`place`、`signer-egress`）再跑一遍；然后 **`gateway-control publish`：热发布**——先在暂存容器（`<POOL_NAME>-scratch`）里用同一个镜像加载一遍新配置，过了才经回读口换进在跑的网关，网关不重启；发布历史多一条（`NOTE` 写进去）。看守照常运行，随新的已确认记录走（演练：升级之后重启看守，第一次对账 `IN_SYNC`，`restarted: false`，没有恢复）。
- 请求路径上的影响：**没有中断**（演练：两个前面各 99 个探测，每 0.25 秒一个，跨过 logd 换、两个池的整套步骤、看守重启，全是 200）。每个请求多的开销：2 KB 正文 p50 0.64→0.69 毫秒，2 MiB 正文 21.6→23.0 毫秒（ADR-0033「做出来了」）。内存：每个在途请求的两个方向各多抄一份正文（ADR-0033 第 9 条：典型的几 KB 可以忽略；放大并发的大正文要看）。
- 验证：
  1. `$ROOT/bin/gateway-control releases --history-dir $ROOT/pool/history --pool <POOL_NAME> --config-dir $ROOT/pool/config`：多了一条 `ACTIVE`，上一条是 `SUPERSEDED`。
  2. `grep -c req_id $ROOT/pool/config/config.yaml` 是 1（在跑的配置里有新字段；退回之后是 0）。
  3. 发一个请求（调用方的令牌，一个被拒绝的也行），几秒后：`ls -l $OPS_ROOT/logs/<池>/`，出现 `<今天>.bodies.jsonl`；`tail -n1 $OPS_ROOT/logs/<池>/<今天>.jsonl` 的行里有 `"req_id"`。
  4. 取一个 `req_id`，`grep <req_id> $OPS_ROOT/logs/<池>/<今天>.bodies.jsonl`：`req.masked` 里的 `authorization` 是缩短过的（`Bearer eyJ….eyJ….****`，签名没有；承运商凭证是 `Sf-OpenApi ****AAAA [len 98]` 这样），正文是 `recorded`。**对一个无效令牌的请求和一个放行的请求各看一遍**：整个令牌、`appKey`、AES 密钥在文件里搜不到（演练里对整份 bodies 文件、天文件量过最长的逐字连续片段：好令牌的头和载荷 245 个字符是设计上留着的，签名段 0 次；承运商凭证 ≤ 方案词加 4 个字符）。
  5. **空闲的池上，看守自己的回读不在日志里**（装机之后发现的，见下面「装机之后发现的：看守的回读被记了正文」）：等两三分钟、期间不发请求，logd 的计数行里 `otlp_records`、`dropped.line_split`、`dropped.not_wanted` 不会自己涨（涨的只有网关启动时的几行 `not_wanted`，之后不动）；`docker logs agentgateway` 里没有 `listener=read-back` 的行，也没有 1 万字节以上的行。

**3. Fabric 的池 `wanbexpress`。**

*先看清楚这一条：* 新字段由 `gateway-fabric` 编译进配置，而 **`gateway-fabric` 重启不会重发**。它起来时只接着做没做完的发布和对账 `UNKNOWN`、`PARTIAL`（`fabricpub/application/service.go` 的 `resume`）；已经 `ACTIVE` 的什么都不做；配置是在**每次 Fabric 发来新意图**时由当前的有效集加这条意图重新编、重新发布的。所以升级完，这个池**继续只记旧的字段，直到 Fabric 的下一次发布**（任何一条意图，包括更新一条已有的）。没有受支持的办法在不经 Fabric 的情况下让它现在就重发（`fabric` 步骤只准备、不发布；`start` 对它拒绝）。演练（用仓库的 Fabric 套件，`tests/integration/bodies/fabric_upgrade_rehearsal.py`）：旧二进制发布两条意图（代次 2），换新 `gateway-fabric` 重启，8 秒后配置字节没变、代次 2、发布历史行数没变、网关进程没换、第一条意图仍 `ACTIVE`，请求照常 200 而日志行没有 `req_id`；再发一条更新意图（Fabric 的下一次发布），`ACTIVE`，代次 3，配置里有新字段（整个池的，不是只有这一条路由），之后的请求行有 `req_id`、`req_h`、`req_body`、`resp_body`。
**到那之前，控制台对这个池的请求详情写的是**「这个请求没有请求头和正文的记录：它是这项记录上线之前记的，或者这个池没有开这项记录」（`no_req_id`），请求列表、统计都照常。

步骤（root；池照常服务，看守不用停）：

1. `install.sh <site.env> layout`：换 `$ROOT/bin/*`；整份重写 `.env`。演练（site.env 里写着 `FABRIC_*`、状态文件在）：`.env`、`pool/config/config.yaml`、`pki/ca.crt`、`authz/policy.json` 逐字节没变。
2. `install.sh <site.env> config`：重做 `control/snapshots/pool.yaml`（手写快照，只多新字段）。**不发布，也不动 Fabric 发的在跑的配置**；这一步是为了让 `fabric`（核对「编出来的与现在的相同」）和 `fabric-rollback` 对着新快照。`fabric` 步骤要比的就是它：旧快照对新编译器的输出会不相同而停下，所以顺序是先 `config`。
3. **不要跑 `start`**：它拒绝（退出码 3，状态文件在）。
4. `pool-base.json` 不用重做：它的输入（包里的 `providers/wanbexpress.compile-spec.json`、`authz/policy.json`、签发者）没变；重跑 `install.sh <site.env> fabric` 也没有害处（池里什么都不动），但要 `FABRIC_CLIENT_CSR` 还在、要 PyYAML、要从镜像里取 agentgateway，而且这一版用不着它。要重跑，先做第 2 步。
5. 看 Fabric 有没有没结束的发布：`python3 <新包>/install/mkfabric.py open $ROOT/fabric/state/state.json` 是 `0`；不是就等。然后 `systemctl restart <POOL_NAME>-fabric.service`（单元不用换）。gateway-fabric 停的几秒里 Fabric 的请求连不上，它会重试。验证：`journalctl -u <POOL_NAME>-fabric.service` 没有错误；`curl` 它的状态口（见上面「从 `4a8367a` 的包升级」第 3 步）。
6. 等 Fabric 的下一次发布，然后同第 2 步的验证：`grep -c req_id $ROOT/pool/config/config.yaml` 变成 1。**这之前不用做别的，也没有别的可做。**

**要现在就有、不等 Fabric** 是所有者的决定，不是这一份步骤：只有 `install.sh <site.env> start --force-hand-snapshot`（README 上面「单一写入者的守卫」）：它发布手写快照，会盖掉 Fabric 发的配置；手写快照有四条路由，Fabric 当前的有效集要是小于它，被 Fabric 拿掉的路由就回来了；登记表和状态文件不动，三处不一致，要等 Fabric 的下一次发布才对回来。不建议。

**4. 控制台。** 步骤 1 的 `ops` 已经把二进制和页面换好；`systemctl restart idp-gateway-ops-console`，`/ops/` 有几秒的 502，池不受影响。验证：`install.sh <ops.env> ops-status`；登录，开一个新请求的详情：有头和正文的块。单元不用改（`ops` 生成的单元与现在的相同；要是包里的控制台带了新的命令行参数，`ops` 生成的会不同，`diff` 一下）。

**磁盘。**

- 文件：`$OPS_ROOT/logs/<池>/<日>.bodies.jsonl`，和天文件同目录、同权限（`--file-mode 0640`、目录 setgid、属组是控制台的组；logd 的单元里 `ReadWritePaths` 是 `$OPS_ROOT/logs`，不用改）。每个有 `req_id` 的请求一行。
- **算进 `--max-size`（5GiB）**，与天文件、计数文件共用一个上限；与同一天的天文件**一起**到期（14 天）、一起被上限从最旧的一天删（先天文件，再 bodies，再计数文件）。**单独的正文保留天数、「超限先删正文」还没有**（ADR-0033 工作包 3）：流量大时被删的是整天的元数据，不只是正文。
- 增长：演练里小请求（几十字节的正文）每个请求的 bodies 行约 0.7–0.9 KB（40 个请求 34 KB，77 个 57 KB），天文件行约 0.35 KB。真请求按 ADR-0033 第 27 条估：2 KB 请求加 4 KB 应答，正文每个最多 2000 个字符，**约 6–7 KB 一个请求**；单行上限约 30 KB（两个方向各 4000 字节的正文加各 3000 字节的头；JSON 再把 `<`、`>`、`&` 写成 6 字节）。每秒 1 个请求约 0.6 GB 一天，**5GiB 的上限大约 9 天就到**（三个池共用），到了从最旧的一天删；要 14 天就把 `--max-size` 放大（改单元里的值，重启 logd）。装之前对着宿主机真实的流量和磁盘再算一次。
- 一个被网关在读正文之前就拒绝的请求（401、403、404、429），请求正文没有（`not_read`）；超过 2 MiB 的正文没有（`too_large`）；压缩的正文没有文字（`compressed`）；每个正文最多 2000 个字符（汉字这类 1000 个，控制字符、组合记号这类 400 个）。见 ADR-0033「做出来了」。

**每一步的退回。**

- **logd：** 换回备份的 `gateway-logd`（`install -m 0755 <备份> $OPS_ROOT/bin/gateway-logd`），`systemctl restart idp-gateway-ops-logd`。**旧的 `gateway-logd` 读一个已经有 `*.bodies.jsonl` 的目录是安全的**，对 `8d9bd01` 的代码看过（`git show 8d9bd01:internal/gatewaylogs/adapters/filestore/store.go`）：`fileOf` 只认 `<日>.jsonl` 和 `<日>.stats.jsonl`，`<日>.bodies.jsonl` 去掉 `.jsonl` 后是 `<日>.bodies`，`time.Parse` 失败，被当成不是这个目录的文件：不读、不算进总量、不删、查询与计数都看不见。演练：新 logd 写了 bodies 文件的目录，换旧 logd 起来，网关仍发新字段：旧的照常收，天文件照写（行里没有 `req_id`，旧结构不认它），bodies 文件一个字节没变，`query` 退出码 0，没有 `malformed`。**但这些文件从此没有人管**：不到期、不算进 `--max-size`（磁盘可能超过 5GiB）、不删，里面有请求和应答的原文（可能含个人信息）。退回 logd 时要么同时退回网关（下一条），要么手工 `rm $OPS_ROOT/logs/*/*.bodies.jsonl`。
- **手写发布的池（`sfintl`、`ingress`）：** 两条路，都是热发布，都不重建容器。（a）用旧包的脚本再来一遍：`install.sh <site.env> layout`、`config`、`NOTE='back to 8d9bd01' start`（旧的 `gateway-control` 编出旧快照；入口池演练：发布历史 1、2、3，第 3 条是旧内容，之后的请求行没有 `req_id`）。（b）回滚到历史里的那一条：`$ROOT/bin/gateway-control rollback --history-dir $ROOT/pool/history --pool <POOL_NAME> --to <编号> --config-dir $ROOT/pool/config --read-back 127.0.0.1:<READBACK_PORT> --read-back-name egress-gateway.idp.test --tls-cert $ROOT/pki/publisher.crt --tls-key $ROOT/pki/publisher.key --tls-ca $ROOT/pki/ca.crt --note 'back to 8d9bd01' --image <GATEWAY_IMAGE> --staging-name <POOL_NAME>-scratch --staging-publish 127.0.0.1:<STAGING_PORT> --staging-container-port 8443 --staging-tls-dir $ROOT/control/tls --staging-work-dir $ROOT/control/work`（演练：`sfintl` 约 1.9 秒，历史第 3 条 `rollback`，之后的请求行没有 `req_id`）；控制台开了回滚（`KEEPER_OPS_ROLLBACK=1`）的池也可以在页面上点。**只关这个池的记录、不退版本：** 入口池在 `INGRESS_SPEC` 的 `pool` 里写 `"record_bodies": false`，再 `layout`、`config`、`start`（演练：快照里没有 `req_id`，之后的行没有 `req_id`；去掉它或写 `true` 再来一遍就回来）；手写发布的出站池没有这个开关（配置是手写文件，字段在里面），退版本走上面两条。
- **Fabric 的池：** 配置只在 Fabric 发布时变，所以退回也一样：旧的 `gateway-fabric` 换回去（旧包 `layout`，重启单元）之后配置不变，直到 Fabric 的下一次发布才不再有新字段。要立刻退：`install.sh <site.env> fabric-rollback`（见「接上 gateway-fabric 的池」，退回的是手写快照，**包括它的新字段**，要旧的就先用旧包 `config`）；不建议为这件事做。池的 `layout`、`config` 本身不用退（`.env`、`config.yaml` 不变，快照留着无害）。
- **控制台：** 换回备份的 `gateway-console` 和旧页面，重启。

**演练量到的**（开发机，非 root，没有 systemd；`8d9bd01` 的包装一个入口池（限流服务、桥、桥后面的替身应用）和一个手写发布的顺丰池（真的签名器、gateway-authz、pdp-mtls，PDP 与承运商是替身），各自的看守（用生成的单元的 `ExecStart` 直接起），真的 docker 与它的 syslog 驱动，`gateway-logd` 听在 `::1`；再按上面升级。脚本 `tests/integration/bodies/upgrade_rehearsal.py`，Fabric 的一半 `fabric_upgrade_rehearsal.py`）：

- 池里的 `GATEWAY_LOGD_ADDR` 在 `layout` 之后被改成 `[::1]:端口`，因为这台机器的 `127.0.0.1` 对超过 1472 字节的数据报丢包（上面的预检在它上面失败）；这是演练与上面步骤的唯一差别。
- 升级过程（logd 换 0.8 秒；`sfintl` 的 `layout` 0.1 秒、`config` 0.0 秒、`start` 5.8 秒；`ingress` 的 `layout` 0.2 秒、`config` 0.0 秒、`start` 9.0 秒；看守重启）：每 0.25 秒一个探测，两个前面各 99 个，**全是 200**；没有容器被重建；看守重启后 `IN_SYNC`，没有恢复。发布历史各多一条 `ACTIVE`。
- 升级之后：放行的、无效令牌的、没有路由的请求都进了 bodies 文件；对 bodies 文件和天文件搜无效令牌的签名段：0 次；好令牌最长逐字连续片段 245（头和载荷，设计上留着）。
- 退回 logd：新 logd 写过的目录上旧 logd 照常收，bodies 文件不变（见上）。退回池：入口池用旧包的脚本，`sfintl` 用 `rollback`，之后的请求行都没有 `req_id`；入口池的 `record_bodies` 关、开各一遍，行为如上。
- Fabric：见第 3 部分的数字。

**没有验的。** 真机；root 和 systemd 下的账号、属主、单元（`install -m 0644 … /etc/systemd/system/` 不需要，但 `systemctl restart` 的实际时间没量）；`wanbexpress` 真的由 Fabric 发布的那个池（用的是 Fabric 套件的本机进程，不是 `install.sh` 装出来的池；`install.sh` 的 `layout`、`config` 在写着 `FABRIC_*` 的 `site.env` 上跑过，没有 docker）；`install.sh <ops.env> ops` 没有跑（脚本与 `8d9bd01` 一字不差，靠对照）；真的 Gatekeeper、真的承运商、宿主机的 nginx；这一版的页面（`CONSOLE_DIST` 是空页面）；docker 真实的日志驱动在宿主机上的数据报上限（预检就是为了它）；磁盘与流量的真实数字。

### 从「头与正文走 syslog」的包升级到 OTLP 通道（ADR-0033 工作包 4）

这一版让一个池的头与正文走 **OTLP/HTTP**：每个方向的正文整个记（最多到网关的缓冲上限，缺省 2 MiB），不再按 2000 个字符截；元数据行、头与正文都由 OTLP 带到 `gateway-logd`，同一个请求在标准输出里的那一行只是副本。下面接在「从 `8d9bd01` 的包升级到这一版」之后：机器上已经是那一版（三个池、`gateway-logd` 听 `127.0.0.1:5140`、各池 `LOGD_ADDR` 写着它）。**一个池一个池地切，没切的池照旧走 syslog，同一个 `gateway-logd` 两条通道一起收**（演练过，下面）。

**先知道四件事。**

1. **分两个阶段，第一阶段是热发布，不重建任何容器。** `OTLP_STDOUT` 缺省 `syslog`：网关容器的创建参数一点不变（驱动不换、没有批次环境变量），切到 OTLP 只是 `start` 的那次热发布。演练（`upgrade_rehearsal.py --mode otlp`，两个池，每 0.25 秒一个探测）：两个池各 113 个探测全是 200，没有一个 502，`recreated` 是空的，出站池 113 个请求有 113 条请求记录。**第二阶段（可选）**：`site.env` 写 `OTLP_STDOUT=local`（或 `none`）换日志驱动并加批次环境变量，要重建网关容器，**约 1 到 1.5 秒的 502**，而且量过：重建时旧容器还在答的那几秒里的请求会没有记录（导出器已先关、带标记的标准输出副本被 logd 丢掉；一次演练 190 个探测里 20 个，出站池一段 7 秒的缺口）。所以第二阶段挑没有调用方的时候做，或者不做（第一阶段的缺点只是标准输出里每个请求仍有一份副本，logd 按标记丢掉，见下面「标准输出的那一份」）。`start` 在第二阶段里也保证先发布后换驱动。
2. **接收口不在回环上。** 网关在池的网络命名空间里，够不着宿主机的 `127.0.0.1`（容器的回环是它自己的）。`gateway-logd` 的 OTLP 口听在池的网络够得着的本机私有地址（`docker0` 的 `172.17.0.1:4318` 一类，`ip -4 addr show docker0`），不收通配和公网地址。这比 UDP 的回环口暴露得多：宿主机上别的容器也够得着它。所以路径里带每个池一个令牌（`/otlp/<池>/<令牌>`），令牌不对一律 404；令牌文件只有 logd 的账号读得到。令牌也写在池的网关配置里（0644），所以它挡的是别的容器，不是宿主机上别的账号。要更强的（网关与 logd 之间的双向 TLS），网关的 `otlp.policies` 收 `backendTLS`，这一版没做。
3. **网关的 OTLP 导出有一个写死的 64 MiB**：按条数攒的批次编码后超过它就**整批丢掉**，网关日志里只有一行（35 个 2 MiB 的请求只到了 9 个）。所以池的网关容器多了三个环境变量（`deploy/install/compose/otlp-env.yml`，标准的 OpenTelemetry 变量，网关认）：一批最多 4 条、隔 200 毫秒、队列最多 128 条。队列是网关的内存上限：不设就是 50 个并发的 2 MiB 往返 1.3 GB，设了是 0.95 GB（没有日志 84 MB）。 **这三个环境变量只在第二阶段（`OTLP_STDOUT=local` 或 `none`）才加到容器上**：停在第一阶段的池没有它们，正文都小的时候不要紧（一批几百条也远不到 64 MiB），有成批的大正文（几百 KB 以上）之前要先做第二阶段，否则大批次会被网关整批丢掉。
4. **接收端坏了或停了，网关重试 3 次就丢，不补**：接收端回 503 加 `Retry-After: 1` 时，网关在 0、1.1、2.7、4.3 秒各试一次，然后丢；接收端没人听时直接丢；接收端回来以后**不会重发**（量过：回来之后 0 个）。logd 停着的那段与 syslog 一样没有记录。

**换驱动前的检查（任何手工重建网关容器之前都先跑，`start` 自己已经照这个次序）：**

```
grep -Eq '^ +otlp:' $ROOT/pool/config/config.yaml && echo '在跑的配置里有 otlp，可以换驱动' || echo '还没有：不要把网关容器换成 local 驱动'
```

这条是第二阶段的次序所依据的：驱动是 `local` 而在跑的配置里没有 `otlp:`，就没有任何请求记录（2026-12-10 宿主机上入口池有过三分半钟这样的状态：发布失败，容器却已经换了驱动）。反方向相反：从 OTLP 退回 syslog 时先重建容器（驱动回 syslog），再发布不带 `otlp` 的配置。发布之前的预检：`install.sh <site.env> config` 之后，`start` 的发布自己会在一个临时容器里加载并核对摘要，失败就停在那里，容器没动。**发布也不会再因为网关列出的顺序不同而失败：** 网关把 `accessLog.remove` 当集合，同一份配置每次加载列出的顺序不一样（入口池的 `[http.path, url.query]`：14 次加载 9 次一种、5 次另一种），发布器比的摘要以前就会因此约一半的时候对不上（宿主机上两次 `FAILED`）；`gateway-control` 现在把它排序再算摘要（`tests/integration/bodies/run.py digest` 用宿主机的入口规格复现过）。升级用的 `layout` 先把新的 `gateway-control` 换进 `$ROOT/bin/`，`start` 用的就是它。

**回滚不会让一个池没有请求记录（看守的口和命令行都查，ADR-0033「没演练过的几条路」F）。** 网关容器的驱动是 `local` 或 `none`（第二阶段）的池，请求记录只经在跑的配置里的 `otlp:`。发布历史里更早的发布没有它（更早的连记录字段都没有）：回到那样的一条，驱动还是 `local`，从那以后一条都不记，没有任何一处会说。所以**目标没有 `accessLog.otlp`、在用的配置有、网关容器的驱动不是 `syslog`（或读不到）的回滚被挡下**：控制台的回滚口答 422 `would_lose_records`（池没有被碰过，历史里没有多一条），`gateway-control rollback --to` 退出码 3，原因里写着先把容器换回 `syslog` 驱动、或回到一条有 `otlp:` 的发布。读不到驱动同样挡下：看守的口在页面背后，操作员看不见宿主机，宁可挡；命令行上的人看得见，所以命令行可以明说 `--allow-losing-records`（结果里有一句警告），并且要给 `--compose-project <池名>` 才读得到驱动（看守的单元本来就带它）。发布列表（`GET /v1/ops/releases`）多两个字段：`log_driver`，和每条的 `would_lose_records`；页面据此在那几条上不给「回滚到这一版」的按钮，只写「不能回到这一版」和为什么，不让人点了确认才失败。只有看守开了回滚、在用的那一条有 `otlp:`、驱动不是 `syslog` 时才有标记。**没有被守的：** 带 `--with-restart` 的命令行回滚（驱动是容器的创建参数，重启进程不换它，规则同样适用但没有接上）；Fabric 的发布（`gateway-fabric` 不知道驱动，它的 `pool-base.json` 带不带 `bodies_otlp` 由 `fabric` 步骤定；Fabric 的池也不开看守的回滚）；`install.sh start` 本来就按次序做：要去掉 `otlp:` 的池先重建成 syslog 驱动、再发布（演练：入口池和 SF 池从 `local` 切到 `RECORD_BODIES=0`，每 0.1 秒量一次容器的驱动和在跑的配置，没有一次是「驱动不是 syslog 而配置里没有 `otlp:`」）。

**步骤。**

0. 备份：三个 `site.env`、`ops.env`、`/etc/systemd/system/idp-gateway-*.service`、每个池的 `$ROOT/deploy/compose/.env` 和 `$ROOT/control/snapshots/pool.yaml`。记下每个池的发布历史。
1. **输入。** `ops.env` 加 `OTLP_LISTEN=172.17.0.1:4318`。每个要切的池的 `site.env` 加 `OTLP_ADDR=172.17.0.1:4318`（与 `OTLP_LISTEN` 写成一样，`ops` 核对）；`OTLP_STDOUT` 缺省 `syslog`（第一阶段，见上面第 1 点与下面「标准输出的那一份」）。池要先写着 `LOGD_ADDR`。
2. **每个池 `install.sh <site.env> layout`**：做 `$ROOT/secrets/otlp-token`（没有才做，0600）、`.env`；入口池把规格加上 `pool.bodies_otlp` 写进 `control/ingress-spec.json`（你写的规格文件不动）。**不碰容器。**
3. **`install.sh <ops.env> ops`**：写 `$OPS_ROOT/otlp/tokens`（每个 OTLP 池一行 `池 令牌`，0400，属 logd 的账号），生成的 `idp-gateway-ops-logd.service` 多 `--otlp-listen … --otlp-tokens-file …` 和 `After=… docker.service`（接收口的地址要 docker 起来才有）。**换进去**：`install -m 0644 $OPS_ROOT/units/idp-gateway-ops-logd.service /etc/systemd/system/`；`systemctl daemon-reload`；`systemctl restart idp-gateway-ops-logd`。**logd 先于网关**：网关切过去之前接收口要在。验证：`ss -lnt | grep 4318`；`curl -s -o /dev/null -w '%{http_code}\n' -X POST http://172.17.0.1:4318/otlp/x/y` 是 404（口在，路径不认）；logd 的标准错误里有 `OTLP/HTTP on 172.17.0.1:4318 for pools …`。logd 重启的那 1 秒左右没有请求记录。
4. **每个池，一个一个来（先出站、再入口）**，看守先停：`systemctl stop <POOL_NAME>-keep.service`；`install.sh <site.env> config`（入口池：编译器对带 OTLP 的规格编；出站池：编译器对包里的承运商规格加上本机的签发者、主机名和 OTLP 编，与手写文件逐项相同加 OTLP 段）；`NOTE='adr-0033 otlp' install.sh <site.env> start`（**次序保证没有一刻没有记录：** 在跑的网关配置里还没有 `otlp:` 时，`start` 先不重建网关容器，先热发布带 `otlp` 的配置（标准输出仍走 syslog，副本被 logd 按标记丢掉，记录经 OTLP 来），缺省（第一阶段）到此为止，容器一个都不重建；选了 `local`/`none` 才在**发布成功了**之后、最后重建网关容器换日志驱动与环境变量（并多等 OTLP 地址的出口规则放行和导出队列排空）；发布失败它在那里就停，容器没动、驱动没换，池还在原来的通道上。`confirm` 等一次性容器再跑一遍，历史多一条）；`install.sh <site.env> units <目录>` 并把 `<POOL_NAME>-keep.service` 换进 `/etc/systemd/system/`（文件列表多了 `logging-otlp.yml`、`otlp-env.yml`，看守的 `--compose-file` 要跟着变），`daemon-reload`，`systemctl start <POOL_NAME>-keep.service`。
5. **Fabric 的池 `wanbexpress`：配置只在 Fabric 下一次发布时变，所以次序不同，整套在 [下面「宿主机上万邦池接下来要做的」](#宿主机上万邦池接下来要做的) 里，演练过。** 要点：第一阶段（`OTLP_STDOUT` 缺省）不重建任何容器；`start` 对它拒绝（退出码 3），第二阶段换驱动用 `install.sh <site.env> gateway-recreate`；`fabric` 之前要先 `config`（不然 `fabric` 停在核对上，见下）；配置里有了 `otlp:` 才能换驱动，`gateway-recreate` 自己查（没有就拒绝，退出码 3）。
6. **验证**（每个池）：`grep -c 'otlp:' $ROOT/pool/config/config.yaml` 是 1；发一个请求（放行的、令牌坏的各一个），几秒后 `tail -n1 $OPS_ROOT/logs/<池>/<今天>.jsonl` 有 `"req_id"`；`grep <req_id> …bodies.jsonl` 里正文是整个的（`body_truncated` 是 false，`body_size` 与正文字节数相符）；logd 的计数行里 `otlp_requests`、`otlp_records` 在涨，`otlp_rejected` 是 `{}`，`dropped` 里 `otlp_copy`（标准输出的副本，按标记丢掉）与请求数相当，`line_split` 不再涨；**空闲的池上 `otlp_records`、`line_split`、`not_wanted` 不会自己涨**（看守每分钟读一次配置，那一读不记，见下面「装机之后发现的」）。**令牌很长的请求（真的 Gatekeeper 令牌，头 96、载荷 520 个字符）在 `masked` 里是 `Bearer <头>.<载荷>.****`，整个看得见**（以前的 600 个字符的预算会把收尾的 `.****` 截掉，logd 的守卫随后写 `[redacted:bearer]`：控制台上看不到令牌里的 `sub`、`tenant_id`、`jti`；这一版 syslog 通道的预算也放宽到 1100 个字符，每个 JWT 的头与载荷分别设上限，超过的写 `...`，`.****` 总是在）。
7. 控制台：`/ops/` 的请求详情读 `<日>.bodies.jsonl` 的一行，一行最多约 9 MB（两个 2 MiB 的正文加转义），控制台读一行的上限是 16 MiB，够。多 MB 的正文在页面里怎么显示要看控制台那一半（见 ADR）。

**标准输出的那一份。** 1.7.0 里 `accessLog` 的 `filter` 管 OTLP 与标准输出两边，没有只关标准输出的开关（`config.logging` 与 `accessLog` 不能同时配置），所以那一份几 MB 的行只能在 docker 这一层处理。量过（开发机，同一份网关、同样的请求，正文 2 KB、256 KB、2 MiB）：

| | p50 / p95（毫秒） | 网关 CPU 毫秒/请求 | logd 收到的数据报/请求 | logd CPU 毫秒/请求 |
|---|---|---|---|---|
| 不记正文 | 0.65 / 0.81、3.55 / 4.3、23.9 / 26.0 | 0.2、1.2、8.8 | 0 | 0 |
| syslog 通道（截 2000 个字符） | 0.81 / 1.1、3.78 / 4.61、23.2 / 25.6 | 0.33、2.1、12.6 | 1、1、1 | 0.2、0.4、0.3 |
| OTLP，标准输出走 syslog 驱动 | 0.81 / 1.06、5.89 / 6.95、40.4 / 44.8 | 0.34、5.4、40.1 | 1、39、**305** | 0.2、18、**58** |
| OTLP，驱动 `local` | 0.77 / 1.0、6.06 / 6.9、41.1 / 44.8 | 0.38、5.0、33.4 | 0 | 0.3、17、124（OTLP 解码与写盘） |
| OTLP，驱动 `none` | 0.79 / 0.97、5.93 / 7.2、41.2 / 44.8 | 0.35、5.5、40.5 | 0 | 0.13、17.5、48 |

网关一侧三种驱动看不出差别（噪声以内）；差别在 logd：走 syslog 驱动时每个 2 MiB 的请求把 305 个 16 KB 的数据报送给 logd，logd 只能按标记丢掉，**接收缓冲（8 MB）装不下**：35 个 2 MiB 的请求跑下来 logd 记了 9415 个 `line_split`（有标记的第一段丢了，后面的段就只能记成被切开的行），挤掉的还有别的池的行。所以缺省换驱动。`local`（2 个 1 MiB 的文件滚动）比 `none` 好在：网关自己启动和出错的行、`docker logs agentgateway` 还在（`install/check_ingress.py` 的 C7 读 `docker logs agentgateway` 里带 `limit_decision_id` 的那一行，`none` 下它读不到）；代价是磁盘上多写一份几 MB 的行，滚掉。`OTLP_STDOUT=syslog` 只在不想重建容器的驱动、只想先试 OTLP 时用（环境变量的改动仍要重建一次）。

**磁盘。** bodies 文件每个请求：2 KB 的正文约 5.5 KB（头、两个方向的正文、JSON 转义）；256 KB 的约 620 KB；2 MiB 的约 5 MB（约 2.4 倍的正文总字节）。算进 `--max-size` 的办法和前一版一样，正文先删（工作包 3）。**每秒 1 个 2 MiB 的请求是 430 GB 一天**；真请求的体积今天没有量，装之前对着流量再算一次。

**每一步的退回。**

- **单个池回 syslog 通道：** 去掉 `site.env` 的 `OTLP_ADDR`（和 `OTLP_STDOUT`），停看守，`layout`、`config`、`start`（网关容器重建一次，约 1 到 1.5 秒 502），重做单元换进去，起看守。演练：出站池这样回去之后，同一个 logd 一边收 OTLP（入口池）一边收 syslog（出站池），每个请求各一条，元数据行同样的字段有值。
- **第二阶段回第一阶段（接 Fabric 的池也一样）：** 去掉 `OTLP_STDOUT`，`layout`，停看守，`install.sh <site.env> gateway-recreate`（驱动回 syslog，`otlp:` 还在在用的配置里，不用守卫），接 Fabric 的池再 `fabric`（重做单元），手写发布的池 `units`，换单元、起看守。演练：见下面「宿主机上万邦池接下来要做的」（约 1.5 秒 502，旧容器收尾那几秒里的请求没有记录）。
- **logd：** 不写 `OTLP_LISTEN` 重新跑 `ops`，换回单元，重启。**这时还在 OTLP 上的池的记录就没有人收了**（网关重试 3 次后丢）：先退池，再退 logd。
- **令牌换新：** 删 `$ROOT/secrets/otlp-token`，`layout`、`config`、`start`（网关配置里的路径换了），`ops`，重启 logd；中间两边对不上的那段记录丢掉。

**演练量到的**（开发机，非 root，没有 systemd；从当前 `main` 的包装一个入口池（限流服务、桥、echo 应用）和一个手写发布的顺丰池（真的签名器、gateway-authz、pdp-mtls，PDP 与承运商是替身），各自的看守，真的 docker；再按上面升级到这一版。`tests/integration/bodies/upgrade_rehearsal.py --mode otlp`）：

- 升级过程中每 0.25 秒一个探测：入口池 101 个里 96 个 200、5 个 502（重建网关的那 1.2 秒）；出站池 101 个里 94 个 200、7 个 502（1.5 秒）。`start` 入口池 10.2 秒、出站池 6.9 秒（含 `confirm` 等一次性容器）。发布历史各多一条。
- 入口池一个 1 MiB 的 JSON 请求（经桥到一个回显的应用）：请求与应答两个方向的正文都整个记下来（`body_truncated` false，大小一致）。出站池的 1 MiB 请求被签名器拒绝（413，它的上限是 1 MiB）：这一条没有记下的东西可看，不算。
- 每个请求在天文件里一次（82 个 `req_id` 全不同，没有写两遍的）；无效令牌的签名段在 bodies 文件和天文件里 0 次。
- 混合：一个池 OTLP、一个池 syslog，同一个 logd：入口池 4 行、出站池 3 行，各自的 `req_id` 都在；logd 计数行里 `otlp_copy` 是入口池标准输出的副本数。
- 没有做：真机；systemd 与 root 下的单元；Fabric 的池的 OTLP 切换已经演练（`fabric_otlp_rehearsal.py`，见下面「宿主机上万邦池接下来要做的」）；`ops` 脚本本身没有跑（单元和令牌文件的生成靠契约测试）；从容器里够到 `172.17.0.1:4318` 是演练里的网关容器做到的，没有另外在宿主机的防火墙下量。

### 装机之后发现的：看守的回读被记了正文（ADR-0033 末尾那一节）

**现象（宿主机，装机五天后，几乎没有真请求）：** `gateway-logd` 的计数行 `otlp_records` 31988、`otlp_requests` 16105，而 `kept` 只有 646；`dropped.not_wanted` 47601、`dropped.line_split` 23372、`dropped.otlp_copy` 7957。**原因：** 看守每个周期（每池约一分钟）经 `read-back` 监听读网关的 `GET /config_dump` 与 `GET /api/runtime`；有了头与正文的字段，`/config_dump` 的访问日志行把整份配置转储当 `resp_body` 记下来：每池每分钟一行 52708 字节（`/api/runtime` 1103 字节）；转储里还有池的 OTLP 路径令牌。OTLP 池每分钟多一条 logd 不要的记录；标准输出还走 docker 的 syslog 驱动时，52 KB 的行被切成 16 KB 的数据报，记成 `line_split`（它本来是警告）；`local` 驱动的池，2 MiB 的网关日志大半是配置转储。「全记」说的是调用方的请求，不是看守的管理读。

**修法：** 编译器在访问日志里写一个 `filter`（`internal/routecompile/domain/bodylog.go` 的 `ReadBackFilter`）：回读口上的 `GET /config_dump`、`GET /api/runtime`、应答 200，这样的请求不记（`filter` 管 OTLP 与标准输出两边）。回读口上别的请求（看守不会发的路径、读失败）照旧记，行很小。池 `record_bodies: false` 时不写这一项，配置与以前逐字相同。看守和发布器读的是应答，不是日志，行为没有变；三个套件、`check_ingress.py`、黑盒套件读的网关文本行里没有回读的行（ADR-0031 第 4 条列的三处与看守都不读）。`gateway-logd` 另有第二道防线：回读口的行（旧配置还在跑的池里还会来）单独计数 `dropped.read_back`，不再算进 `not_wanted`、`line_split`、`otlp_copy`（被切成几段的转储，每一段都算 `read_back`）。

**一台装好的机器要做什么（热发布，不重建任何容器，网关不重启）：**

1. 新包解开，`install.sh <site.env> layout`（换 `$ROOT/bin/*`；这一步已经在升级到这一版的步骤里）。
2. 手写发布的池（入口池 `ingress`、出站池 `sfintl`，以及 `wanbexpress` 以外凡是 `start` 发布的）：`install.sh <site.env> config`（重做快照，入口池与 OTLP 的出站池由编译器出，别的出站池是包里的手写配置，两者已经相同），然后 **`install.sh <site.env> start`**：热发布，先在暂存容器里加载并核对摘要，再经回读口换进在跑的网关，**一个容器都不重建，请求没有中断**；发布历史多一条。看守先停，和其他发布一样。
3. Fabric 的池 `wanbexpress`：`layout`、重启 `gateway-fabric`（新二进制）；**配置到 Fabric 下一次发布意图才变**（`gateway-fabric` 重启不会重发）。到那之前这个池的回读照旧被记。
4. `gateway-logd` 换新二进制（`install.sh <ops.env> ops`，重启 `idp-gateway-ops-logd`）：只为了 `read_back` 这个计数项和第二道防线；不换也行，旧的 logd 会把这些行记成 `not_wanted`、`line_split`。
5. 验证：`grep -c "request.path == \"/config_dump\"" $ROOT/pool/config/config.yaml` 是 1（在跑的配置里有这一项；这个文件是网关读的那一份）；然后等两三分钟，**什么请求也不发**：logd 计数行的 `otlp_records`、`line_split`、`not_wanted` 不再自己涨，`docker logs --since 3m agentgateway | grep -c listener=read-back` 是 0。

### 关掉与打开头与正文的记录（`RECORD_BODIES`，ADR-0033）

一个键，网关与控制台两边：`site.env` 写 `RECORD_BODIES=0`，这个池的网关配置**一个记录字段都没有**（没有 `req_id`、头与正文，没有回读的 `filter`，没有 `otlp`），就是 ADR-0033 之前那份配置；池清单里写 `record_bodies: false`，控制台对这个池的请求详情说「这个池不记」。不写或写 `1` 就是记（缺省），池与以前一字不差（开发机上对着 `2a3a289` 的包量过：两家承运商、syslog 与 OTLP 的池，`config` 写出的快照、策略、第一份配置逐字节相同）。入口池、手写发布的出站池、接 Fabric 的出站池都认这个键。

**`RECORD_BODIES=0` 与 `OTLP_ADDR` 不能一起**（`install.sh` 在任何一步之前拒绝，退出码 2）：不记就没有东西要走 OTLP，编译器也拒绝没有 `record_bodies` 的 `bodies_otlp`。要把一个在 OTLP 上的池切到不记，同时去掉 `OTLP_ADDR`、`OTLP_STDOUT`，见下面第 3 种。

**`config` 怎么出这个池的快照。** 键是 0 的出站池不再用包里的手写文件（它一直记），而是让编译器对承运商的规格（`providers/<承运商>.compile-spec.json`）编一份：`mkotlp.py egress-spec … --no-record` 写 `control/egress-spec.json`（只换签发者、调用方主机名和 `record_bodies: false`；这两个值正是 `mksnapshot.py` 换的那两个，别的都在规格里），再 `gateway-control compile`。结果与 `8d9bd01`（ADR-0033 之前）的手写配置逐项相同（结构比较，两家都量过），与今天的快照只差记录字段与 `filter`（`tests/contracts/test_record_bodies_egress.py`）。SF 的 `SF_CARRIER_URL`、`SF_EGRESS_HOST`、`SF_PLAIN_HTTP_HOST` 不在快照里（它们是签名器的 compose 设置与出口规则），所以不受影响。

**每一步重启什么：** 下面每种都是 `layout`、`config`、`start`（都在看守停着的时候），再 `units`、起看守，与 OTLP 一节的次序相同；`start` 的发布是热发布，网关不重启。只有第 3 种的第二阶段重建网关容器。

1. **入口池。** `site.env` 加 `RECORD_BODIES=0`（规格文件里不要写 `record_bodies`，`layout` 拒绝两处都写）；`layout` 把它写进 `control/ingress-spec.json`，`config` 编，`start` 发布。没有容器被重建，没有 502。演练（`otlp_switch_rehearsal.py --scenario d`，入口池，限流服务、桥、桥后面的替身应用，真的看守，每 0.25 秒一个探测）：完整的 `layout`、`config`、`start`（看守停着，之后 `units`、起看守）：**关**：62 个探测全是 200，没有容器被重建（只有一次性的 `confirm`、`egress`、`place` 重跑），发布历史多一条，快照没有 `req_id`、`req_body`、`otlp`、`filter:`，在用的配置里记录字段是 0，之后的请求在 bodies 文件里不多一行；**规格文件自己写了 `record_bodies` 时 `layout` 拒绝**（退出码 2，原因是「入口规格 … 里写了 record_bodies，请删掉它，只用 site.env 的 RECORD_BODIES」），`control/ingress-spec.json`、`.env`、快照一个字节没变；**再打开**（去掉键）：62 个探测全是 200，没有容器被重建，字段回来（syslog 通道），请求又记。
2. **手写发布的出站池，syslog 通道。** 同上。演练（`tests/integration/bodies/record_bodies_rehearsal.py`，顺丰池，从 `2a3a289` 的包装起，每 0.25 秒一个探测）：切到不记 6.5 秒，56 个探测全是 200；发布历史多一条（`ACTIVE`，上一条 `SUPERSEDED`）；网关容器没有重建（只有一次性的 `confirm`、`egress`、`place`、`signer-egress` 重跑）；之后 3 个调用方请求在天文件里有行、没有 `req_id`、bodies 文件一行都没多，`docker logs` 里的网关行没有 `req_id`，最长 439 字节；看守 `IN_SYNC`。去掉键再来一遍就是打开：又一条历史，请求又有 `req_id` 与 bodies 行，56 个探测全是 200。
3. **在 OTLP 上的出站池（或入口池）切到不记。** `site.env` 去掉 `OTLP_ADDR` 与 `OTLP_STDOUT`，加 `RECORD_BODIES=0`（`LOGD_ADDR` 留着：网关的行仍去 logd），`layout`、`config`、`start`。次序不用另想，`start` 已经是对的：驱动是 `local` 或 `none`（第二阶段）时，叠加文件换回 `logging.yml`，`start` 先重建网关容器（驱动回 syslog；这一刻在跑的配置里还有 `otlp:`，所以记录照旧经 OTLP 来，标准输出的副本被 logd 按标记丢掉），**然后**才发布不记的配置：没有哪一刻是 `local` 驱动而配置里没有 `otlp:`、也没有 syslog。代价是重建那一次的约 1 到 1.5 秒 502（演练：57 个探测里 6 个 502，都在重建那 1.5 秒；发布历史多一条；之后的请求没有 `req_id`，看守 `IN_SYNC`；`otlp_switch_rehearsal.py --scenario c` 对 SF 池又走了一遍，70 个探测 6 个 502，旧容器收尾那几秒里 64 个答 200 的探测有 16 个没有请求行，这是一次性的）。**整个过程中每 0.1 秒量一次网关容器的驱动和在用的配置里有没有 `otlp:`：没有一次是「驱动不是 syslog 而配置里没有 `otlp:`」**（入口池从 `local` 切到 `RECORD_BODIES=0` 也一样）。第一阶段（`OTLP_STDOUT=syslog`，没换过驱动）的池没有重建，只是热发布。之后可以再跑一次 `install.sh <ops.env> ops` 并重启 `idp-gateway-ops-logd`，把这个池从 `$OPS_ROOT/otlp/tokens` 里去掉（不做也不出错，logd 只是还认那个令牌）；`$ROOT/secrets/otlp-token` 留着，以后再切回 OTLP 沿用它。
4. **接 Fabric 的池。** `site.env` 加 `RECORD_BODIES=0`；`layout`、`config`（重做手写快照，供 `fabric` 核对与 `fabric-rollback`）、`install.sh <site.env> fabric`（`pool-base.json` 里写 `record_bodies: false`，并核对「编出来的」与快照相同），重启 `gateway-fabric`。**网关配置要到 Fabric 的下一次发布意图才变**（`gateway-fabric` 重启不会重发）；这之前网关照旧记。整套演练过（`fabric_otlp_rehearsal.py --scenario b`，上面「宿主机上万邦池接下来要做的」的 D）。控制台这段时间的样子：池清单（`ops` 重写之后）说「不记」，而这期间的新请求仍有 `req_id`，详情照常读得到（详情只看请求有没有 `req_id`：有就去读 bodies 文件，没有且池清单说不记才写「这个池不记」，没有且池清单说记才写「上线之前」）；发布之后的请求没有 `req_id`，写「这个池不记」。所以 **`ops` 要在 Fabric 发布之后再跑**，池清单与网关才同时说一样的话；先跑也只是页面比网关早说不记。
5. **控制台的池清单。** 每种都要 `install.sh <ops.env> ops`（重写 `pools.json`）、重启 `idp-gateway-ops-console`，页面才说「不记」；不跑它，网关不记了，页面还说记。

**已经写下的文件：** `<池>/<日>.bodies.jsonl` 与天文件里的 `req_id` 不动，留到保留期（`--bodies-retention-days`、14 天）到期；控制台继续能读到这些旧的请求的头与正文。**退回（打开）：** 去掉 `RECORD_BODIES`（或写 `1`），同样的步骤；**要回到 OTLP（并回到第二阶段），在同一次 `start` 里一起做：去掉 `RECORD_BODIES`，加 `OTLP_ADDR` 和 `OTLP_STDOUT=local`，`layout`、`config`、`start`（看守停着）、`units`、起看守**：这条路演练过（SF 池，`--scenario c`）：在跑的网关里没有 `otlp:`，`start` 先不重建容器、先发布带 `otlp` 的配置（标准输出仍走 syslog 驱动），等出口规则放行 OTLP 地址、等 3 秒，才重建网关换成 `local` 驱动；85 个探测 6 个 502（1.5 秒），旧容器收尾那几秒里 79 个答 200 的探测有 20 个没有请求行；之后的请求一次、整个、经 OTLP，发布历史多一条，看守 `IN_SYNC`。只回第一阶段（不要第二阶段）就不写 `OTLP_STDOUT`：热发布，没有容器被重建，没有 502（入口池 63 个探测，每一个都有请求行）。

### 有的接口不保存正文（ADR-0046）

正文里有收件人姓名、电话、地址的接口，在 `app.json` 里写上路径，网关对它们只记大小，不记内容：

```json
"unrecorded_body_paths": ["/api/v1/merchant-orders"]
```

写应用收到的路径，不带 `/<key>` 前缀，按整段比，下面的子路径都算。先 `app look` 看差别，再 `app apply`。只比路径：别的应用有同样的路径，那里也不留。没有接 `app` 命令的池，直接写在规格的 `backends` 里，再 `layout`、`config`、`start`。

- **生效的时候：** 接 Fabric 的池要到 Fabric 下一次发布。所以先写名单、发布一次，再开放新接口。`grep -c body_rule $ROOT/pool/config/config.yaml` 不是 0，就是生效了。
- 控制台要写出「设成了不保存正文」，日志收集程序和控制台也要是这一版（`install.sh <ops.env> ops`）。旧的也存不下正文，只是原因写得不对。
- 已经记下来的不删，等保留期到。

### 标出只用来测试的后端（`TEST_BACKENDS`）

入口池的 `site.env` 写 `TEST_BACKENDS="standin"`（规格 `backends` 里的 `key`，几个用空格隔开），控制台就在它的名字旁边写「测试用」：总览的图和后端表、「需要处理」、请求、路由、「接入客户」、搜索框。**只改显示**：网关不读这个键，流量、限流、出错的判断照算，「需要处理」和企业微信的告警照样有它（企业微信里的那句话没有这个标记）。

- 改了之后跑 `install.sh <ops.env> ops`，重启 `idp-gateway-ops-console`；池不用动，对调用方没有影响。
- `ops` 拿名字和 `$ROOT/control/ingress-spec.json` 核对，规格里没有的后端、出站池写了这个键，都拒绝（退出码 2）。
- 池的清单（`pools.json`）多一项 `test_backends`，旧的控制台程序不认识它、起不来。退回旧包时用旧包再跑一次 `ops`：它写的清单里没有这一项，`site.env` 里的键它不看。

**真机上（2026-12-24，所有者同意后做的，完整的包 `487b1d8`）。** `standin` 标上了「测试用」。先在 `$OPS_ROOT` 的副本上空跑一遍 `ops`，再动真的；在用的池清单只多了 `test_backends` 这一项，单元一字不差，`gateway-logd`、`gateway-alert` 与 `40b2e5f` 的逐字节相同。控制台重启约 1 秒，前后比过的服务和容器只有它变了。登录后的页面由所有者看。

### 宿主机上万邦池接下来要做的

**已生效（2026-12-22 14:50）。** 所有者在 Fabric 里发布了一个新 Release，四条路由逐条更新，约 12 秒：代次 4 到 8，发布历史 #9 到 #12 都是 `ACTIVE`，在用的配置 `872b2d970974…`，`req_id`、`otlp:`、`filter:`、`log_via` 都在，网关容器没有重启。随后的冒烟五项（200 一个，401 两个，403、404 各一个）每个在天文件和 bodies 文件里各一次，没有完整的令牌；logd 收到 5 条 OTLP 记录，丢掉 5 条标准输出的副本，`otlp_rejected` 是 `{}`；看守 `IN_SYNC`。发布期间没有另外放探测；带大正文的请求在这个池上没有试过。剩下的只有 E（可选）。

**在 Fabric 里怎样让已经生效的路由再发一次：** 网关路由目标的「重提」不行，它只交没有生效的路由，全部生效时答 409。要用同一个修订准备一个新的 Release（版本号没用过；这次先答了 409，对修订重新运行一次检查后就成了），再在「网关路由」那一块选「发布」。文档门户的「发布目标」是另一回事，不会到网关。下面 A 到 C 是当时的步骤，留着给下一个 Fabric 的池用。

万邦池（`wanbexpress`）由 `gateway-fabric` 发布，写这一节时在用的配置里还没有记录字段：Fabric 的池只在 Fabric 发布一条意图时才换配置。目标：所有者下一次触发 Fabric 发布，**这一次发布**就把池带到头与正文走 OTLP 的状态。下面每一步都在开发机上用真的安装脚本、真的 `gateway-fabric`（从生成的单元的 `ExecStart` 起）、真的看守、真的 docker 网关、一个按 Fabric 的做法发意图的替身 Fabric 走过（`tests/integration/bodies/fabric_otlp_rehearsal.py --scenario a`，和 `--scenario b` 管 `RECORD_BODIES=0`）。**不是验收**；没有碰宿主机；没有 root 和 systemd（单元用生成的文件里的命令行起，`ops` 在非 root 下跑过）；承运商、PDP、Fabric 是替身；开发机的 `127.0.0.1` 会丢超过 1472 字节的 UDP 数据报，演练里 logd 另听在 `::1`，宿主机不用（`udpcheck.py`）。数字是那一次的：probes 每 0.25 秒一个。

**起点（宿主机现在的样子，演练里照着做的）：** 池由 8d9bd01 的包装起、Fabric 发布过两条意图（配置没有任何记录字段）；`layout`、`config`、`fabric` 已用当前 `main` 的包跑过，`gateway-fabric` 和看守在当前的二进制上；`gateway-logd` 已经在听 OTLP（别的池在用）。新包是带 `gateway-recreate` 和回滚检查的这一版。

**A. 所有者触发 Fabric 发布之前，你可以先做的（第一阶段，不重建任何容器，请求路径不受影响）。** 每一步重启什么写在括号里。

1. 备份 `site.env`、`$ROOT/deploy/compose/.env`、`$ROOT/control/snapshots/pool.yaml`、`$ROOT/fabric/pool-base.json`、`$ROOT/fabric/units/`、`$ROOT/pool/config/config.yaml`（演练里它的 sha 前后对照）。记下 `grep -c req_id $ROOT/pool/config/config.yaml`（现在是 0）、`docker ps` 里各容器的启动时间、`python3 <新包>/install/mkfabric.py open $ROOT/fabric/state/state.json`（要是 `0`：没有没结束的发布）。
2. `site.env` 加一行 `OTLP_ADDR=<与 ops.env 的 OTLP_LISTEN 相同>`（`LOGD_ADDR` 本来就在；**不写 `OTLP_STDOUT`**：写了就是第二阶段）。别的池的 `OTLP_ADDR` 是什么，这个池就写什么。
3. `install.sh <site.env> layout`（不碰容器：换 `$ROOT/bin/*`、做 `$ROOT/secrets/otlp-token`、整份重写 `.env`；演练 0.1 秒）。
4. `install.sh <site.env> config`（**一定在 `fabric` 之前**：它重做手写快照，加上 OTLP 段；不发布、不动 Fabric 发的在用的配置。演练里先跑 `fabric` 再跑 `config`，`fabric` 停在「编出来的与池里在用的不同」，退出码非零，pool-base.json 已经被写成新的但池里什么都没动；所以顺序是 `config` 先）。
5. `install.sh <ops.env> ops`（写 `$OPS_ROOT/otlp/tokens` 里这个池的一行；生成的 logd 单元带 `--otlp-listen`、`--otlp-tokens-file`，与现在装着的 `diff` 一下，应当相同）。然后 `systemctl restart idp-gateway-ops-logd`（**logd 先于网关**：令牌文件只在 logd 启动时读。logd 停的 0.8 秒里所有池的请求记录都没有：演练里 4 个探测没有行；挑安静的时候）。验证：`ss -lnt | grep <OTLP 端口>`；`curl -s -o /dev/null -w '%{http_code}\n' -X POST http://<OTLP_ADDR>/otlp/x/y` 是 404。
6. `install.sh <site.env> fabric`（要 `FABRIC_CLIENT_CSR` 还在、PyYAML；重做 `$ROOT/fabric/pool-base.json`，多 `pool.bodies_otlp`，并核对「编出来的」与第 4 步的快照结构相同；池里什么都没动；演练 0.3 秒）。看 `grep -A2 bodies_otlp $ROOT/fabric/pool-base.json`：路径是 `/otlp/<LOG_POOL>/<令牌>`。
7. `install.sh <site.env> units /tmp/units-check`（只生成，不装），与 `/etc/systemd/system/<POOL_NAME>*.service` `diff`：第一阶段两个单元（池、看守）**与现在装着的相同，不用换、看守不用重启**（演练：`identical`）。`$ROOT/fabric/units/<POOL_NAME>-fabric.service` 也应相同；不同就换它。
8. `systemctl restart <POOL_NAME>-fabric.service`（第 1 步的 `open` 是 `0` 才做；`gateway-fabric` 停的 0.2 秒到几秒里 Fabric 的请求连不上，它会重试；**重启不重发**：它新读 `pool-base.json`，在用的配置一个字节不变）。`journalctl -u <POOL_NAME>-fabric.service` 没有错误。
9. **验证什么都没变**（演练里逐项对过）：`sha256sum $ROOT/pool/config/config.yaml` 与第 1 步相同；`grep -c req_id` 还是 0、`grep -c 'otlp:'` 是 0；`state.json` 的代次没变；`docker ps` 各容器启动时间没变（网关容器没有被重建）；请求照常 200，也还照旧记（日志行没有 `req_id`，bodies 文件不增）；看守 `IN_SYNC`。演练里这一段有 0.25 秒一次的探测，全部 200。

**B. Fabric 发布（所有者触发，任何一条意图，包括更新一条已有的）之后，马上验证：**

- Fabric 一侧该意图是 `ACTIVE`；`$ROOT/fabric/state/state.json` 代次加一；`gateway-control releases --history-dir $ROOT/pool/history --pool <POOL_NAME> --config-dir $ROOT/pool/config` 多一条 `ACTIVE`（演练：从 POST 到 ACTIVE 3.0 秒）。
- `grep -c req_id $ROOT/pool/config/config.yaml` 不是 0；`grep -Ec '^ +otlp:' …` 是 1；`grep -c 'filter:' …` 不是 0（回读的 `filter`）；`grep -c log_via …` 不是 0。整个池一起变（不是只有那一条路由）。网关容器没有重建（启动时间不变）。
- 发一个放行的请求、一个令牌坏的请求，几秒后：`tail -n1 $OPS_ROOT/logs/wanbexpress/<今天>.jsonl` 有 `"req_id"`；`grep <req_id> …bodies.jsonl` 的正文是整个的（演练里 6000 个字符的请求正文，`body_truncated` 是 false，整个在；syslog 通道会截到 2000）；每个请求在天文件里一次、bodies 文件里一次。
- logd 的计数行：`otlp_requests`、`otlp_records` 在涨，`otlp_rejected` 是 `{}`，`dropped.otlp_copy`（标准输出的副本被按标记丢掉）与请求数相当（演练：12 个请求，各一条记录，各一条被丢的副本；没有一个请求在天文件里两次）。
- 看守 `IN_SYNC`（`journalctl -u <POOL_NAME>-keep` 或 `:<KEEPER_METRICS_LISTEN>/metrics`）。
- 演练里发布前后每 0.25 秒一个探测：138 个全是 200；发布 2 秒之后的 28 个探测每一个都在天文件里有一行、都有 `req_id`（OTLP），没有丢。
- 要是这个池 `site.env` 写了 `RECORD_BODIES=0`（见下面 D），`install.sh <ops.env> ops` 放到这一步之后再跑，页面与网关才同时说一样的话。

**C. 要是它没有生效：**

- **Fabric 的发布被挡下（422、409）或没有走到 ACTIVE：池原样不动。** 演练里（用 `tests/integration/fabric` 的 FB-04 那几种）：未知字段 `api_key`、不是目录里的上游、不对的 `target_id` 各答 422，过时的 `expected_generation` 答 409；之后配置、代次、`state.json` 的记录、发布历史、登记表、网关容器都与之前一样，池还在原来的通道上继续记（带 OTLP 的池：每个请求一次、整个、经 OTLP）。`UNKNOWN`、`PARTIAL`、`FAILED` 由 `gateway-fabric` 的对账收拾（Fabric ADR-0009），看 `journalctl -u <POOL_NAME>-fabric` 和 `state.json`。
- **发布了，但记录没有来：** 先看 `grep -Ec '^ +otlp:'`（是 0：发布的不是新的 `pool-base`；回到第 6、8 步：`fabric`、重启 `gateway-fabric`，再让 Fabric 发一次）；再看 logd 的计数（`otlp_rejected` 里 `unknown_pool` 是令牌文件里没有这个池的一行：第 5 步没做或 logd 没重启）；再看网关容器到 `<OTLP_ADDR>` 通不通（`docker exec <网关容器> …` 没有 shell；看 `docker logs <网关容器>` 里 `Export.Failed`，和 `docker logs <POOL_NAME>-egress-watch-1` 里有没有 `pinned <OTLP_ADDR>`）。
- **回到发布之前的通道：** `site.env` 去掉 `OTLP_ADDR`，`layout`、`config`、`fabric`、重启 `gateway-fabric`，再等 Fabric 的下一次发布（它从没有 `bodies_otlp` 的 `pool-base.json` 编，池回到 syslog 通道的记录；要完全不记再加 `RECORD_BODIES=0`，见 D）。立刻要回、不等 Fabric 的，只有 `start --force-hand-snapshot`（见「单一写入者的守卫」），不建议。Fabric 的池没有看守的回滚口（`KEEPER_OPS_ROLLBACK` 对它拒绝）。

**D. 要是这个池不要记（`RECORD_BODIES=0`）：** `site.env` 加 `RECORD_BODIES=0`（与 `OTLP_ADDR` 不能一起，`install.sh` 拒绝）；`layout`、`config`、`fabric`（`pool-base.json` 写 `record_bodies: false`）、重启 `gateway-fabric`；Fabric 发布一次后，在用的配置**一个记录字段都没有**。演练：准备 5.8 秒，在用的配置不变；一次 Fabric 发布（1.7 秒到 ACTIVE）之后 `req_id`、回读的 `filter`、`otlp:` 都是 0，没有容器被重建，之后的请求不在 bodies 文件里多一行、天文件里没有 `req_id`；`install.sh <ops.env> ops` 之后池清单写 `record_bodies: false`。再打开（去掉这个键，同样的步骤，Fabric 再发布一次）：记录字段回来（syslog 通道，正文截到 2000 个字符），每个请求一次；再关一次（从在记的池关掉）：字段又全没有。三次发布 145 个探测全是 200，没有一次 5xx。

**E. 第二阶段（可选，挑没有调用方的时候）：网关容器的日志驱动换成 `local`**（标准输出的副本不再进 syslog，logd 不再被几百个数据报淹，见上面「标准输出的那一份」）。**前提：在用的配置里已经有 `otlp:`（B 做完）**，因为驱动是 `local` 而配置里没有 `otlp:` 时没有任何请求记录。`install.sh start` 对 Fabric 的池拒绝，所以换驱动用 `gateway-recreate`，**不要手打 `docker compose … up -d agentgateway`**：它与 `gateway-recreate` 做的 `docker compose -p <池名> <文件列表> up -d agentgateway` 是同一条命令，但手打要自己拼文件列表（`site.env` 现在说的那一组叠加文件）、自己查在用的配置有没有 `otlp:`、自己等出口规则放行 OTLP 地址和导出队列排空；少一样就是「容器换了而记录没了」。

1. `site.env` 加 `OTLP_STDOUT=local`（`none` 同理，但 `docker logs` 就读不到网关的行了）。
2. `systemctl stop <POOL_NAME>-keep.service`（看守的 `--compose-file` 列表是旧的，容器一停它会按旧的起回来）。
3. `install.sh <site.env> layout`（`.env` 不变，文件列表多 `logging-otlp.yml`、`otlp-env.yml`）。
4. `install.sh <site.env> gateway-recreate`：先查在用的配置里有 `otlp:`（没有就拒绝，退出码 3，什么都没动），等出口规则放行 OTLP 地址、再等 3 秒让队列里的记录发出去，然后只重建网关的容器（`docker compose up -d agentgateway`：compose 看到创建参数变了才重建；`place`、`egress` 这两步一次性的容器随之重跑，`gateway-authz`、`pdp-mtls`、`front`、`netns` 不动），等回读口 200。演练：整步 11.0 秒，其中 502 有 4 到 5 个探测（约 1 到 1.25 秒），旧容器收尾的那几秒里答 200 的请求没有记录（演练：46 个答 200 的探测里 20 个，约 5 秒；这是网关导出器先关、副本又被 logd 丢掉的缘故，与「标准输出的那一份」里量过的一致，所以挑没有调用方的时候）。
5. `install.sh <site.env> fabric`（重做 `$ROOT/fabric/units/`：池、看守的单元的文件列表带上新的两个叠加文件；它也核对一遍并重写 `pool-base.json`，没有害处），把 `$ROOT/fabric/units/<POOL_NAME>.service` 和 `<POOL_NAME>-keep.service` 换进 `/etc/systemd/system/`，`systemctl daemon-reload`，`systemctl start <POOL_NAME>-keep.service`。
6. 验证：`docker inspect -f '{{.HostConfig.LogConfig.Type}}' <POOL_NAME>-agentgateway-1` 是 `local`；`docker logs <POOL_NAME>-egress-watch-1` 有 `pinned <OTLP_ADDR>`；发请求，一次、整个、经 OTLP；看守 `IN_SYNC`。演练里这之后又让 Fabric 发布了一次：`otlp:` 还在，驱动仍是 `local`，请求照记（`pool-base.json` 带着 `bodies_otlp`，Fabric 每次发布都从它编）。
7. 退回：`site.env` 去掉 `OTLP_STDOUT`，`layout`，停看守，`gateway-recreate`（驱动回 syslog，`otlp:` 在配置里，不用守卫；演练：约 1.5 秒 502，旧容器收尾那几秒的记录没有），`fabric`，换单元，起看守。在这之后配置里的 `otlp:` 仍在，标准输出的副本被 logd 按标记丢掉。

**这套演练没有走到的、要知道的：** 真机（root、systemd 的单元怎么重启、`systemctl restart` 的实际时间、容器到 `172.17.0.1:4318` 在宿主机防火墙下通不通）；真的 Fabric（替身用的是 mkpki 签的客户端证书、信封的形状照 `tests/integration/fabric`）；真的承运商（替身是池的 compose 网络里一个别名为 `carrier.rehearsal.example` 的容器，演练的包里承运商的名字与登记表里的上游换成了它，别的字节一样）；`ops` 在非 root 下跑过，账号和属主没有走；看守的回滚口不对 Fabric 的池开，所以回滚检查在入口池和 SF 池的演练里走（下面）。

### 大正文在控制台里（ADR-0033 工作包 4 的控制台一半）：宿主机上要手改的

OTLP 池的正文每个方向可以到 2 MiB。控制台这一边不让它整个走一遍：**请求详情只给每个方向遮过的头 100 KiB**（应答约 0.2 MB，不是 4 MB），「显示全部」再取剩下的（仍然遮过，一次最多 8 MiB），「显示完整」（展开没遮的整份，写一行审计）一次给整份，最多约 2.4 MB（两个方向的正文各最多 2 MiB，JSON 转义之后更大一点）。所以路上能碰到的是这几个 2 到 8 MB 的 JSON 应答，对着本机的真镜像量过（`nginx:1.27-alpine` 加 `deploy/install/nginx-ops-location.example.conf` 里 `/ops/` 的那几行指令，`oauth2-proxy` 用 `compose/oauth2-proxy.yml` 钉的镜像，后面是个吐 8 MiB JSON 的小服务）：

- 8 MiB 的 JSON 一次到齐，逐字节相同，72 毫秒；
- 应答中间停 5 秒再接着给：照样到齐（`proxy_read_timeout 15s` 是两次读之间的间隔，不是整个应答的时限）；
- 应答停了 20 秒：nginx 在 15 秒切掉（`upstream timed out`）。控制台自己读正文的时限是 12 秒（原来 15 秒，与 nginx 的一样长，会抢跑），所以读不出时先答 `unreadable`，不会被切成半截 JSON；
- 缓冲：`proxy_buffers 8 16k`（128 KB）装不下的应答 nginx 写到临时文件（`proxy_max_temp_file_size` 缺省 1 GB），要 nginx 的临时目录（缺省 `/var/lib/nginx/proxy` 一类）可写、有地方放几个 8 MB；**没有要改的**，除非你的站点配置里关了 `proxy_buffering` 或设了很小的 `proxy_max_temp_file_size`（那样 8 MB 的应答会被切，要么放开要么别关）。

**已装的宿主机不用手改任何东西**：`/ops/` 的指令、`oauth2-proxy.yaml` 的 120 秒、控制台的单元都够用；新的是控制台二进制与页面（`ops` 再跑一遍、重启控制台）。没有开 gzip（也不要为了这个开：应答里有个人信息的片段，压缩加 TLS 是 BREACH 的条件，2.4 MB 在回环到 nginx 之后的那一跳上不算大）。

### 从 `9086a58` 的包升级到这一版（ADR-0035）

这一版是入口池压测之后的修正（[ADR-0035](../../docs/adr/ADR-0035.md)）。**2026-12-22 装到了宿主机，入口池断了约 21 秒，原因和改过的步骤见本节末尾「真机上」**：桥保持到应用的连接，front 与桥的连接表 4096，限流桶表一次回收到上限的 7/8。下面是对着这样一台机器写的：`9086a58` 的包装了三个池，入口池 `ingress`（两个后端、限流服务、OTLP 第二阶段 `OTLP_STDOUT=local`、控制台叠加文件、看守），出站池 `sfintl`（手写发布，`gateway-authz`、`pdp-mtls`、`provider-signer`、OTLP、看守），出站池 `wanbexpress`（由 `gateway-fabric` 发布，没有 `start`）。数字都是 2026-12-21 在开发机上量的（`tests/integration/bodies/capacity_upgrade_rehearsal.py`，真的 `install.sh`、真的 docker、真的看守，应用、承运商、PDP 是替身），**不是验收**，也不是宿主机的数字。

**这一版的包和 `9086a58` 的差别**（两个包各自 `make-bundle.sh` 出来，对每个文件算 SHA-256 比过）。变了的只有：

| 文件 | 影响 |
|---|---|
| `bin/gateway-limiter`（`18a654d2…` → `9c60b55f…`） | 入口池的限流服务：桶表回收到 7/8。**只改内存里的回收方式，不改判定的含义**；要用上就得让在跑的限流服务换二进制 |
| `bin/gateway-authz`（`5318f29e…` → `ea7b11cb…`） | 出站池的 `gateway-authz`：配额表同样的回收。同上 |
| `compose/front.nginx.conf` | 出站池的 front：`worker_connections` 256 → 4096，加 `worker_rlimit_nofile 8192` |
| `install/mkfront.py` | 入口池的 front，同样的两处 |
| `install/mkbridge.py` | 入口池的桥：`worker_connections` 64 → 4096、`worker_rlimit_nofile 8192`，每个后端一个 `upstream`（`keepalive 64`、`keepalive_timeout 1s`、`resolve`） |

**别的都逐字节相同**：`gateway-control`、`gateway-fabric`、`provider-signer`、`gateway-logd`、`gateway-console`、页面、`install.sh`、`ops.sh`、`mkunits.py`、所有 compose 叠加文件。所以：没有单元要换，`gateway-fabric` 不用重启，`gateway-logd` 与控制台不用动，快照和发布出去的网关配置与旧的相同（`config` 编出来的与旧快照一字不差）。

**先知道这两条**（都在开发机上量过）。

1. **`install.sh start` 只把 front 和桥的 nginx 文件换到在跑的容器里，不换 `gateway-limiter`、`gateway-authz` 的二进制。** `layout` 把新二进制换进 `$ROOT/bin/`（新 inode），而容器里挂的是单文件，在跑的进程还是旧的：只跑 `layout`、`config`、`start` 之后，限流服务容器里 `/proc/1/exe` 的摘要仍是 `18a654d2…`（演练：入口池 `start-only`）。`start` 每次还会**发布一次手写快照，发布历史多一条**（内容相同，上一条变 `SUPERSEDED`）。
2. **`docker compose restart <服务>` 就够了：它重启的是同一个容器，挂载的路径重新解析，新的二进制和新的 nginx 文件随即生效**（容器编号不变，`/proc/1/exe` 与 `nginx -T` 都是新的；演练里每次都是）。比 `up -d --force-recreate` 短（0.5–0.7 秒对 1.0–1.3 秒），而且**地址不变**：重启 8 轮（三个一起、一个一个各 8 轮；入口池、`sfintl` 池各一遍）没有一轮换地址（**但真机上三个一起重启的那一次换了，见「真机上」**）；重建三个一起 8 轮里有 4 轮入口池的限流服务和桥换了地址，一个一个地重建与出站池都是 0 轮。地址一换：网关钉住的出口规则和它自己的解析还是旧的，入口池所有调用方 503，只做 `egress forget` 时演练里持续约 9 秒（量了两次：整段 9.8 秒、11.3 秒）；`forget` 之后再重启网关容器就 0.5 秒左右恢复（看守的 `forget+stop+start` 就是这个）。

所以步骤是：**换文件（`layout`、`config`），然后 `docker compose restart` 那几个容器，再 `egress forget`，不跑 `start`**。三个池都一样，只是服务名不同。

**次序和每一步的中断**（每个池各 0.25 秒一个探测，数字是探测看到的）：

| 池 | 重启哪几个 | 命令用时 | 调用方看到的 |
|---|---|---|---|
| `ingress` | `front`、`backend-bridge`、`gateway-limiter` | 0.67–0.73 秒 | 每个后端 2 个探测不是 200（一个 503，一个连接被重置），共 0.5 秒；5 次里有 1 次（看守没停的那次）只有 1 个 503。限流服务停着，入口失败即拒绝：带有效令牌的请求 503，后端什么也收不到 |
| `sfintl` | `front`、`gateway-authz` | 0.49–0.52 秒 | 1 到 2 个探测不是 200（503），0.25–0.5 秒 |
| `wanbexpress` | `front`、`gateway-authz` | 0.64–0.70 秒 | 2 个 503（0.5 秒） |

只重启一个服务时：限流服务 0.52 秒，2 个 503；`gateway-authz` 0.50 秒，2 个 503。每个池 `egress forget` 约 0.5 秒，没有可见的影响（没有地址变时它只是把同样的地址再钉一遍）。三个池各做一遍，先 `sfintl`，再 `wanbexpress`，最后 `ingress`；池之间互不相干，不用排在同一个窗口里。

**0. 备份、预检。**

- 新包解开在旧包旁边（旧包留着），`sha256sum -c SHA256SUMS`，`cat SOURCE` 要是包含这一版的提交。`layout` 前后 `$ROOT/bin/` 与 `$ROOT/deploy/compose/` 的备份（退回用，也可以直接用旧包重跑 `layout`）。
- **容器的描述符硬限制要不低于 8192**（新的 `worker_rlimit_nofile 8192`；低了 nginx 起不来，`setrlimit(RLIMIT_NOFILE) failed`，那个 front 或桥就起不来）：`docker exec <POOL_NAME>-front-1 sh -c 'ulimit -Hn'`（入口池再看 `<POOL_NAME>-backend-bridge-1`），要 ≥ 8192。开发机是 1048576；宿主机入口池的 front 与桥容器里 2026-12-21 只读看过是 524288，**出站池的 front 动手前照这条再查一遍**。
- 记下换之前的样子，退回和核对要用：
  ```
  cd $ROOT/deploy/compose
  FILES=$(systemctl cat <POOL_NAME>-keep.service | grep -v '^ *#' | grep -o -- '--compose-file [^ ]*' | awk '{print "-f " $2}' | tr '\n' ' ')
  DC() { runuser -u <RUN_USER> -- docker compose -p <POOL_NAME> $FILES "$@"; }
  docker ps -q --filter label=com.docker.compose.project=<POOL_NAME> | xargs docker inspect -f '{{index .Config.Labels "com.docker.compose.service"}} {{.Id}} {{.State.StartedAt}} {{range .NetworkSettings.Networks}}{{.IPAddress}} {{end}}' | sort > /root/<POOL_NAME>.before
  $ROOT/bin/gateway-control releases --history-dir $ROOT/pool/history --pool <POOL_NAME> --config-dir $ROOT/pool/config
  ```
  `FILES` 取自看守的单元（与 `install.sh` 的文件列表一致，`units` 生成的单元里 `--compose-file` 就是它）；Fabric 的池装的是 `$ROOT/fabric/units/` 里那一份，`systemctl cat` 看到的就是装进去的。
- Fabric 的池另查：`python3 <新包>/install/mkfabric.py open $ROOT/fabric/state/state.json` 是 `0`（`gateway-authz` 重启的半秒里 Fabric 的发布会等不到它）。

**1. 手写发布的池：`sfintl`（出站）和 `ingress`。** 每个池一遍，root，新包的 `install/install.sh`：

```
systemctl stop <POOL_NAME>-keep.service
install.sh <site.env> layout
install.sh <site.env> config
# 上面「0」里的 FILES、DC
DC restart front gateway-authz
# ingress：一个一个来，不要写在同一条命令里（同时重启时限流服务和桥会抢对方的地址，真机上发生了）：
#   DC restart front; DC restart backend-bridge; DC restart gateway-limiter
DC run --rm --no-deps egress forget
systemctl start <POOL_NAME>-keep.service
```

- `layout`：把新包的 `bin/*` 换进 `$ROOT/bin/`，整份重写 `.env`、front（和桥）的配置、`compose/` 下的文件。**不碰容器。** 入口池若控制台改过限额，`layout` 拒绝（退出码 3，什么也没动）：先 `limits-export`，见「限流服务」。
- `config`：重做快照，**内容与旧的相同**（`sha256sum $ROOT/control/snapshots/pool.yaml` 前后一样）；不发布。
- `restart`：见上面的表。**不建新容器、不改地址、不发布，发布历史不多。**看守可以不停（演练里留着它重启，它没有出手：对账一分钟一次，半秒的窗口它没碰到），但停着更可预期，停的这几十秒错过一次对账无所谓。
- `egress forget`：丢掉钉住的地址，按现在的解析重新钉。
- **核对：容器编号没变、地址没变**：同样的命令再存一份，`diff /root/<POOL_NAME>.before /root/<POOL_NAME>.after` 只应在启动时间一栏有差别；**地址一栏有差别**就是上面第二条说的情形：`DC run --rm --no-deps egress forget` 之后 **再 `DC restart agentgateway`**（约 0.2 秒，网关起回来带的是最后确认的配置），这时请求会有一两个 502 或连接被重置，随后恢复。
- 核对新文件真的在用：
  1. 在跑的进程是新二进制：`docker exec <POOL_NAME>-gateway-limiter-1 sha256sum /proc/1/exe`（`gateway-authz` 同理）等于 `sha256sum <新包>/bin/gateway-limiter` 与 `$ROOT/bin/gateway-limiter`。**看 `/proc/1/exe`，不看挂载的路径：路径永远是磁盘上的新文件，进程不一定。**
  2. nginx：`docker exec <POOL_NAME>-front-1 nginx -T -c /etc/front/nginx.conf | grep -E 'worker_connections|worker_rlimit_nofile'` 是 4096、8192（入口池的桥：`-c /etc/backend-bridge/nginx.conf`，另有两条 `keepalive`）；`docker exec <POOL_NAME>-front-1 cat /etc/front/nginx.conf | cmp - $ROOT/deploy/compose/<ingress-front.nginx.conf 或 front.nginx.conf>` 没有输出。
  3. 看守：`curl -s http://127.0.0.1:<KEEPER_METRICS_LISTEN>/metrics | grep -E 'condition|outcome="IN_SYNC"'` 是 `whole` 1、`IN_SYNC` 1（看守起来之后的第一次对账）。
  4. 发布历史（`gateway-control releases …`）与换之前一样多的条目、最后一条仍 `ACTIVE`。
  5. 池在服务：入口池 `install/smoke_ingress.py`（或各后端一个 200、没有令牌 401、短时间内连发超限 429）；出站池 `install/smoke_sf.py`。
- **限流服务重启之后（入口池）：** 封禁表还在（状态目录 `$ROOT/limiter/`：演练里封了一个调用方，重启前后它的请求都是 403，`GET /v1/ops/blocks` 里还有）；限额文件的 `version` 不变；**桶清空，各自从满的开始**（演练：重启前 51 个桶，之后 5 个，是重启之后的请求新建的；这是期望的，被回收的键本来就是这样）。
- **`gateway-authz` 重启之后：** 撤销表与封禁表在状态目录 `$ROOT/authz/state/`（写了 `OPS_AUTHZ_PORT` 的池）：演练里封了一个操作、撤销了一个账户，重启前后表里都在，撤销的账户重启之后仍被拒（403），文件 `revocations.json` 的摘要重启前后相同；配额桶是内存里的，重启清空。

**2. Fabric 的池 `wanbexpress`。** `install.sh start` 对它**拒绝**（退出码 3：状态文件 `$ROOT/fabric/state/state.json` 在；演练里什么也没动），所以这里没有 `start` 可跑，步骤与上面相同：

```
systemctl stop <POOL_NAME>-keep.service
install.sh <site.env> layout
install.sh <site.env> config
DC restart front gateway-authz
DC run --rm --no-deps egress forget
systemctl start <POOL_NAME>-keep.service
```

- `gateway-fabric` **不用重启**（二进制没变）；Fabric 发布的在跑的配置、登记表（`authz/policy/policy.json`，在宿主机上，`gateway-authz` 起来读的就是它）、状态文件、发布历史**都不动**（演练：配置摘要、`generation`、记录数重启前后相同；重启之后 Fabric 的下一条意图照常 `ACTIVE`，代次 +1，历史多一条，那是那条意图自己的）。
- **不要用 `start --force-hand-snapshot` 来「顺手」换 front：** 它发布手写快照，盖掉 Fabric 发的配置（演练：路由从 Fabric 编的 3 条变成手写的 5 条），登记表和状态文件不动，三处不一致；它也**不换 `gateway-authz` 的二进制**（演练后进程仍是旧的）。要换 front 与 `gateway-authz`，只有上面的 `restart`。
- 核对同上；另外 Fabric 一侧不需要做任何事。`restart` 的半秒里 Fabric 若恰好在发布，那一次会等不到登记表的版本而按它自己的间隔重试；所以先查 `mkfabric.py open` 是 `0`。

**每一步的退回。** 同一套步骤，换成旧包：`systemctl stop <POOL_NAME>-keep.service`，旧包的 `install.sh <site.env> layout`、`config`，`DC restart <同样几个服务>`，`egress forget`，起看守。演练（三种池各一遍）：容器里的进程回到旧二进制（`/proc/1/exe` 的摘要回到 `18a654d2…` / `5318f29e…`），front 与桥回到 256 与 64，入口池的应用接受的连接数回到每个请求一条；调用方看到的与前进时一样（入口池 2 个探测 0.5 秒，`sfintl` 2 个，`wanbexpress` 2 个）；封禁表、撤销表还在；没有发布，历史不多。**一旦 `start` 跑过**（手写发布的池），发布历史里多了一条内容相同的 `ACTIVE`，不用管它，也不用回滚到它前面。

**量到的。**（开发机，非 root，没有 systemd；旧包 `9086a58` 装三种池，看守是用生成的单元的 `ExecStart` 直接起的进程；入口池跑在 `OTLP_STDOUT=local`，一个真的 `gateway-logd` 听着。）

- 应用接受的连接数（入口池，16 个调用方连发 6 秒，限额让约 700 个请求到达应用）：旧包 700 个请求 700 条连接（每 100 个请求 100 条）；新包 700 个请求 15 条连接（每 100 个请求 2.1 条）。`nginx -T`：front 与桥 `worker_connections` 4096、`worker_rlimit_nofile` 8192，桥有两条 `keepalive`（两个后端）。
- 各种办法的中断（入口池，每个后端的探测流；一次一遍，`restart` 是多遍）：

  | 办法 | 命令用时 | 不是 200 的探测 | 发布历史 | 在跑的是新二进制 |
  |---|---|---|---|---|
  | `start` 一个命令 | 9.3 秒 | 2（一个 503，一个连接被重置） | +1 | **否** |
  | `start`，再 `restart` 限流服务 | 9.4 + 0.5 秒 | 3–4 | +1 | 是 |
  | `start`，再 `up -d --force-recreate` 限流服务 | 9.4 + 0.8 秒 | 4 | +1 | 是 |
  | **`restart` 三个一起，再 `egress forget`**（上面的步骤后来改成一个一个） | **0.7 + 0.5 秒** | **2（0.5 秒）** | **0** | **是** |
  | `up -d --force-recreate` 三个一起，再 `forget` | 1.1–1.3 秒 | 3–4；**1 次换了地址：39 个探测、9.8 秒** | 0 | 是 |
  | 加了比较二进制的 `start`（见下） | 10.3–10.4 秒 | 3–4 | +1 | 是 |

  `sfintl`（`front`、`gateway-authz`）：`start` 5.5 秒、1 个探测，二进制不换，+1；`restart` 0.5 秒、1–2 个探测，0；`up -d --force-recreate` 1.0 秒、3 个探测，0；加了比较的 `start` 6.5 秒、3 个探测，+1。`wanbexpress`：`restart` 0.64–0.70 秒、2 个探测；`up -d --force-recreate` 1.2 秒、4 个探测（1.0 秒）；`start --force-hand-snapshot` 6.5 秒、2 个探测，盖掉 Fabric 的配置。
- 换地址之后怎么收拾（入口池，重建三个一起直到限流服务与桥换了地址）：只 `egress forget`：持续 11.3 秒；`forget` 再重启网关容器：约 0.5 秒恢复；什么也不做、看守开着：看守下一次对账（至多 60 秒）做 `forget+stop+start`，量到一次，请求在约 3 秒后恢复（这次看守的对账恰好很快；它一分钟一次）。
- 看守没停、`restart` 的半秒里：它没有出手（三种池各一遍）。

**没有验的。** 真机（root、账号与属主、`systemctl cat`、容器的描述符硬限制、`runuser` 下的 `docker compose`；宿主机的 docker 是 29.1.3，compose 版本没有看；开发机是 docker compose 5.5.1，「`restart` 重新解析单文件挂载」是 docker 引擎的行为，没有在别的版本上量）；`restart` 的半秒里恰好有一个很大的在途请求（front 重启时在途请求靠 SIGQUIT 做完，这里没有量大请求）；应用的闲置超时小于 1 秒的后端（ADR-0035 的前提；宿主机上的 myshop 从启动命令看是 uvicorn 的缺省 5 秒，没有发请求验过）；入口池的 OTLP 记录在换文件前后有没有断（网关容器没动，没有逐条核对）；每种办法大多只跑了一遍，`restart` 在入口池 5 遍（前进 4、退回 1），`sfintl` 池 4 遍（前进 3、退回 1），万邦池 4 遍（前进 3、退回 1）。

**真机上（2026-12-22，所有者同意后做的，包 `2816640`，docker 29.1.3、compose 2.40.3）。** 三个池都换好了：限流服务、两个 `gateway-authz` 的 `/proc/1/exe` 等于新包的，front 与桥是 4096 / 8192，容器编号没变，没有新的发布，三个看守 `whole`、`IN_SYNC`，冒烟都过。与演练不同的有三处：

- **入口池：`DC restart front backend-bridge gateway-limiter` 一条命令之后，限流服务和桥互换了地址**（`172.30.0.4` ↔ `172.30.0.5`）。`egress forget` 重新钉了规则，但网关仍用旧的解析，调用方从 12:30:16 到 12:30:37 约 21 秒得到 502/503；`forget` 再 `restart agentgateway` 之后立刻恢复。所以三个一起重启并不保住地址，演练 8 轮没碰到是运气。一个一个地重启时每次只空出一个地址，演练 8 轮也没换过，步骤改成了这样；当天下午换下一个包时照这样做，地址没变。不论怎样重启，都要在 `forget` 之后马上比地址，变了就立刻 `DC restart agentgateway`，不要等核对做完。
- `sfintl`：`gateway-authz` 重启丢掉了内存里的顺丰令牌，第一个请求要现领，顺丰沙箱超过 800 毫秒没有应答，那一个请求得 503 `CREDENTIAL_UNAVAILABLE`；下一个请求领到了（274 毫秒），200。**之后改了**（ADR-0014 V1.4）：`gateway-authz` 启动时和到换新时刻自己取，交换最多 5 秒，请求仍最多等 800 毫秒。令牌到手之后的请求不再因为现领而 503；启动后抢在令牌到手之前、而承运商又慢的请求仍会。带这个改动的包（`ca06ce4`）2026-12-22 14:25 装到了宿主机：授权服务重启后 0.3 秒令牌在后台领到，第一个查询 200。那一次顺丰只用了 278 毫秒，应答慢的情形在真机上没有再遇到，是用测试验的。
- `wanbexpress`：每 0.2 秒一个的无令牌探测里 1 个 502，其余照常；代次 4、在跑的配置、登记表都没变。

另外看到：`gateway-authz` 停下时收到的是 SIGQUIT（nginx 镜像里设的停止信号），程序只处理 SIGTERM/SIGINT，于是打印堆栈直接退出，不等在途的请求；限流服务用同一个镜像，应当也一样。当时没有改。**之后改了**（`internal/platform/stopsignal`）：这个镜像里跑的 Go 程序都接 SIGQUIT，收到后停止接受新连接，等在途的请求做完再以 0 退出；`provider-signer` 的停止时限改成 12 秒。装上带这个改动的包之后才生效；停止时限写在容器上，`restart` 不换它，`signer` 要重建过才是 12 秒。

**同一天下午换成了 `28a4054`（上面这处停止的改动，加上桥的停止时限），用的是一个一个来的次序，真机上跑通了。** 每个池停看守、`layout`、`config`，然后逐个：`DC restart jwks`，`DC restart gateway-authz`（入口池 `gateway-limiter`），`DC up -d --no-deps --force-recreate signer`（只有 `sfintl`）或 `backend-bridge`（入口池）；每个之后比一次地址、`egress forget`，最后起看守。重建只用于这两个，因为停止时限写在容器上。地址都没变，没有新的发布；入口池每 0.2 秒一个的探测里 2 个 503，出站池的无令牌探测没有异常；顺丰的第一个查询又因现领令牌得 503 一次（之后改了，也装了，见上面 `sfintl` 一条）。在途请求做完再退这一点，真机上只用不在请求路径上的 `jwks` 重启过一次来看（没有堆栈），带着在途请求的情形是在开发机上量的（IN-66、IN-67、SF-16、`cmd/gateway-limiter/stop_test.go`）。

### 从 `ca06ce4` 的包升级到这一版（入口池，ADR-0038、ADR-0041）

两件事分开做，第二件可以以后再做，也可以不做：

| 做什么 | 换来什么 | 动哪些容器 | 调用方看到的 |
|---|---|---|---|
| **A. 只换看守** | 控制台「接入客户」页能写出命令和给客户的那段话（[ADR-0041](../../docs/adr/ADR-0041.md)） | 一个也不动 | 没有影响 |
| **B. 打开统一的报错** | 池自己答的错是同一个 JSON 形状，带原因和编号（[ADR-0038](../../docs/adr/ADR-0038.md)） | 重建 `backend-bridge` 和 `front` | 断两下，每下不超过 0.5 秒 |

数字是 2026-12-23 在开发机上量的（`tests/integration/bodies/caller_errors_upgrade_rehearsal.py`：真的 `install.sh`、真的 docker、真的看守，两个后端是替身，每 0.25 秒一个探测），**不是验收**，也不是宿主机的数字。**A 和 B 在 2026-12-23 都装到了宿主机（见本节末尾「真机上」）。**

**两个包差在哪。** 新包是 `40b2e5f`；用更晚的提交出包，要重新比一遍。`gateway-limiter`、`gateway-authz`、`provider-signer` 逐字节相同，compose 文件也相同；池用到的只有 `gateway-control`、`gateway-fabric` 和安装脚本变了。看守的单元用两个包生成出来一字不差，不用换。

**`40b2e5f` 之后的包多一处**：`compose.yml` 给网关容器写了 `ulimits.nofile` 65536（[ADR-0035](../../docs/adr/ADR-0035.md) 的补记）。compose 文件一变，下一次 `up -d` 就要重建网关容器。做 `up -d` 的是 `start`、开机的单元和看守，看守只在有容器没在跑时才做：所以用这样的包做 A，`layout` 和重启看守本身仍不动容器，但网关会在下一次有人或看守跑 `up -d` 时被重建，时间不由人挑。要换这一处，照下面「三个池」一节挑时间换。上面那张表和下面的数字说的是 `40b2e5f`。重启之后验：`grep 'Max open files' /proc/$(docker inspect -f '{{.State.Pid}}' <POOL_NAME>-agentgateway-1)/limits` 是 65536 65536。

**0. 预检。** 新包解开在旧包旁边（旧包留着，退回要用），`sha256sum -c SHA256SUMS`，`cat SOURCE` 要包含这一版的提交；备份 `$ROOT/bin/`、`$ROOT/deploy/compose/`、`$ROOT/control/` 和规格文件。看 `$ROOT/limiter/limits.json` 的 `version`：是 `console-<n>` 就先 `limits-export`，否则 `layout` 会拒绝（退出码 3，什么也不改）。

**A. 只换看守。**

```
<新包>/install/install.sh <site.env> layout
systemctl restart <POOL_NAME>-keep.service
```

`layout` 把新的 `gateway-control` 放进 `$ROOT/bin/`，容器读的文件一个也没有变（对每个文件算摘要比过），所以没有容器要重启。演练里 62 个探测乘两个后端全是 200，封禁和限额都还在。验：看守的运维接口 `GET /v1/ops/releases/<n>/routes`（`<n>` 是在用的那一次发布）的应答里有 `apps`，每个应用带着自己的受众；控制台「接入客户」页出现表单。看守停着的几秒里控制台不能改这个池。做完 A 之后，规格没有变时再跑新包的 `start`，也不动任何容器（量过）。

退回：旧包的 `layout`，再 `systemctl restart` 看守。

**B. 打开统一的报错。** 先有新的 `gateway-logd`（由新包的 `ops` 装），不然错误里的编号在控制台查不到：旧的 `gateway-logd` 一个编号也没有存下，新的都存下了。然后在规格的 `pool` 里加 `"caller_errors": "JSON"`：

```
systemctl stop <POOL_NAME>-keep.service
<新包>/install/install.sh <site.env> layout
<新包>/install/install.sh <site.env> config
<新包>/install/install.sh <site.env> start
systemctl start <POOL_NAME>-keep.service
```

`start` 用了 13 到 18 秒（机器很忙时有一次 32 秒），其间先重建桥、再重建 front，发布历史多一条。来回切换 14 次（开 7 次、关 7 次），每次每个后端最多断两下：换桥时一两个 503，换 front 时一两个连接被重置，每下 0.25 到 0.5 秒，两下加起来最多 1 秒；`start` 以外的时间没有一个探测失败，容器的地址没有变。验：不带令牌调一次得 401，正文里 `code` 是 `token_missing`，应答带 `X-Request-Id`；拿这个编号在控制台「请求」页查得到这一次。

退回：**先从规格里去掉这一行**（旧包不认识它），再用旧包照上面四步做一遍。会留下一个没有人用的 `$ROOT/deploy/compose/ingress-errors.js`，不影响什么。

**B 的代价**（同一天在开发机上比的，`tests/integration/bodies/caller_errors_load.py --rounds 8 --seconds 12`：同一个池，关、开各 8 轮，交替着来；下面是 8 轮的中位数，括号里是最低和最高）：

| 负载 | p50 毫秒，关 → 开 | p99 毫秒，关 → 开 | front 每个请求的 CPU（微秒），关 → 开 |
|---|---|---|---|
| 放行，每秒 500 | 3.9（2.7–5.4） → 4.1（3.0–5.2） | 22.6（10.2–30.1） → 17.8（11.0–25.8） | 246 → 308 |
| 放行，每秒 2000 | 9.6（3.0–29.9） → 7.8（3.7–29.8） | 46.5（20.1–235.4） → 45.0（23.7–190.7） | 132 → 158 |
| 放行，32 个并发，全速 | 10.3（8.1–21.6） → 12.5（7.8–17.5） | 27.7（23.2–69.4） → 34.9（22.1–44.3） | 100 → 130 |
| 被拒（没带令牌），每秒 1000 | 1.8（1.5–2.0） → 1.9（1.5–2.1） | 10.3（8.6–13.6） → 9.5（8.2–13.1） | 192 → 245 |

- **CPU 是量得准的**：front 每个请求的中位数多 27 到 63 微秒，32 组对比里 31 组是多的，也就是每秒 1000 个请求多用不到 0.1 个核。
- **固定速率下，延迟分不出差别。** 机器是共享的，每一格里整机忙着 10 到 19 个核（共 20 个），延迟跟着它走，不跟着开关走。
- **全速压时，打开之后吞吐多半更低**：中位数每秒 2880 → 2348（约低 18%），8 轮里 6 轮更低。机器忙闲不一，这个比例不能当真，但应当按「会低一些」来打算。起始限额是每个应用每秒 100 个，离这里很远。
- 没有一个意外的状态码，也没有连接错误。

**没有验的。** 切换的那一刻有很大的在途请求；大正文开着统一报错时的开销。

**真机上，A（2026-12-23，所有者同意后做的，包 `40b2e5f`）。** 先把整个池目录复制到只有 root 能读的临时目录，把 `site.env` 的 `ROOT` 指过去，在副本上真跑一遍 `layout`：除了两个程序和 `.env` 里的路径，没有文件、权限、属主变化，再动真的。`layout` 之后逐个文件比摘要，变的只有 `bin/`；重启看守不到 1 秒恢复，一分钟后仍是 `whole`、`IN_SYNC`；容器编号、启动时间、地址都没变，没有新的发布。每 0.5 秒一个不带令牌的探测，135 个全是 401（没有用带令牌的请求探测）。操作员接口给出了两个应用的受众。登录后的「接入客户」页由所有者看。

之后要记得：别的池用的旧包还在原处，对入口池跑 `layout` 要用这个新包或更新的，用旧包会把看守换回去。新包放上去时拿掉了 `ops/`（出包时控制台页面是占位的），不能拿它跑 `ops`。

**真机上，B（同一天 22:28，所有者同意后做的，完整的包 `40b2e5f`，compose 2.40.3）。** 先在副本上空跑 `layout`、`config`：编出的网关配置只增不减（多 811 行，原有的一行没动）；空跑的目录要放在池的账号进得去的地方，放在 `/root` 下 `config` 会编译失败。`gateway-logd` 当天装告警时已经换好。`start` 13.7 秒，发布第 17 号；重建的只有桥和 front，地址没有变。每 0.25 秒一个带有效令牌的探测（替身应用），159 个里一个 503、一个连接被重置，其余 200，与演练一致。经公网核对：没带令牌、令牌不对、受众不对、路径没登记、前缀没登记，都是 JSON、有 `code`、头与正文的编号相同；替身和 myshop 的读接口仍是 200；前三种和放行的编号在请求记录里查得到，前缀没登记的查不到（见上）。限流的 429、应用连不上的 502、504 没有在真机上试。宿主机 nginx 站点自己答的 413、502 没有改。

### 从 `ca06ce4` / `40b2e5f` 的包升级到 `82c239a`（三个池）

**变了什么。** `compose.yml` 给网关容器写了 `ulimits.nofile` 65536；`gateway-control`、`gateway-fabric`、`gateway-authz`（只多一个错误标签）和安装脚本。`gateway-limiter`、`provider-signer`、nginx 的文件、单元、网关配置都没有变。用更晚的提交出的包，只要池用到的文件相同，下面照样适用；`swap-pool.sh` 会在动手前核对要换哪些文件。

**怎么换。** 不要用 `start`（接了 gateway-fabric 的池它拒绝），用 [`swap-pool.sh`](swap-pool.sh)，root 跑，一次一个池，旧包留在原处：

```
./swap-pool.sh <site.env> <新包> --check-only     # 只查，池里什么也不改；日志在 /var/tmp
SWAP_CALLER_CHECK='<带令牌调一次、成功才退出 0 的命令>' ./swap-pool.sh <site.env> <新包>
```

脚本做的事：

1. 查：看守是 `whole`、`IN_SYNC`；没有没走完的 Fabric 发布；容器都在；在池目录的副本上跑新包的 `layout`，除了上面那几个文件别的内容都不许变（只是属主换成池的账号的，提一句）；用新的 compose 文件空跑 `up -d`，除了网关不许重建别的；镜像在本机。哪一条不过，退出码 3，什么也没动。
2. 把 `bin/`、`deploy/compose/` 复制一份到 `$ROOT/swap-backup-<时间>/`。
3. 停看守和 `gateway-fabric`，跑新包的 `layout`。不跑 `config`：它只重写快照文件，新包编出来的逐字节相同。
4. 出站池：停网关，重启 `gateway-authz`，再建新网关。**次序不能反**：网关问一个名字时那个名字不存在，它会把「没有」记到解析器给的时间为止（常见一小时），其间答 503，重启网关就好（[ADR-0010](../../docs/adr/ADR-0010.md)，`SH-15`）；脚本自己的几项核对看不出这种状态。入口池只重建网关。
5. 设了 `SWAP_CALLER_CHECK` 就跑它；失败就重启一次网关再跑，还失败以退出码 6 结束。没设只提一句没有用带令牌的请求试过。
6. 起 `gateway-fabric` 和看守，核对：网关的文件句柄上限、在跑的程序是新的、别的容器没动、地址、配置、发布历史、Fabric 的 generation 都没变。

中途出错、网关 30 秒内没回来、或脚本被叫停，它自己把旧文件放回去（退出码 4）。退出码 5 是放回去也不行，要马上看。6 是已经换上、在服务，但有一项核对没过。

**调用方看到什么。** 换网关时答 502。没有在途请求时：出站池 1.1 到 1.8 秒，入口池 0.2 到 0.3 秒。有在途请求时更长，量到最长 6.2 秒。

**在途请求等多久。** 停下来的那个网关说了算。`487b1d8` 和更早的包没有设时限，网关停止收新连接之后只再等 5 秒，还没做完的请求被切断，调用方得到 502；之后的包等 15 秒（见下一节）。网关收到停止信号后有时立刻不收新连接，有时还收约 5 秒（这时在途请求也跟着多出约 5 秒）。为什么两样：照锁定版本（agentgateway 1.7.0）的源码，它先关访问日志的 OTLP 导出、再停止收新连接，导出关得慢时就晚几秒。这是读源码得出的，没有另做实验证实。

**退回。** 同一条命令，`<新包>` 换成旧包（`ca06ce4` 或 `40b2e5f`），调用方看到的一样。

数字是开发机上三个池一起量的（`tests/integration/bodies/pool_package_swap_rehearsal.py`，2026-12-23 连跑三轮，脚本照宿主机改过之后又跑一轮，每 0.1 秒一个请求，compose 2.40.3），**不是验收**。

**真机上（2026-12-24 03:03，所有者同意后做的，包 `487b1d8`，池用到的文件与 `82c239a` 逐字节相同）。** 先 `--check-only`，它在宿主机上查出三处演练碰不到的（演练用的是自己的账号）：池的账号没有可写的主目录，`up --dry-run` 要在那里建 `.docker`，失败；机器的语言设置让 `sort` 与 `comm` 的次序对不上；顺丰池的 `pki/gateway-fabric.*` 是 `fabric` 那一步以 root 签的，`layout` 会把它交给池的账号，内容不变。前两处改了脚本，第三处改成只提一句、不拒绝。然后一个池一个池换，每 0.2 秒一个探测：万邦最多断 1.8 秒，顺丰 1.6 秒，入口 1.0 秒，答的都是 502；换一个池时另外两个不受影响。换完带真令牌各调一次，都通。重建的只有三个 `agentgateway`，重启的只有两个 `gateway-authz`；地址、网关配置、发布历史、Fabric 的代次都没有变，文件数上限是 65536。用旧包 `--check-only` 也都过，退回本身没有在真机上做。

### 升级到重启不切断慢请求的包（三个池）

**变了什么。** 网关停下时，在途的请求最多再等 15 秒，以前是 5 秒：`compose.yml` 给网关容器写了 `CONNECTION_TERMINATION_DEADLINE`（[ADR-0010](../../docs/adr/ADR-0010.md) 文末补记）。15 秒够所有请求做完：出站池的 front 最多等 10 秒，入口池现在的 `route_timeout` 是 9 秒。`gateway-control`、`gateway-fabric` 比较启动设置时不再看这一项，所以换完之后 Fabric 的发布和手工发布都照常，不会要求重启。网关配置、单元、`.env` 都没有变。

**怎么换。** 与上一节相同：`swap-pool.sh`，一次一个池。脚本先说在跑的那个网关等多久，换完核对新的等多久。**换的这一次，停下来的还是旧网关，它仍只等 5 秒**；从下一次重启起才是 15 秒。

**代价。** 重启时有一个慢请求在途，新来的请求就要等它做完才有人接，最长 15 秒（再加起来的一秒多）。没有在途请求时与以前一样。

**量到的**（开发机，`pool_package_swap_rehearsal.py`，从 `487b1d8` 换到这一版再退回，2026-12-23 连跑三轮，每轮 231 项检查都过，**不是验收**）：停新包的网关时，三个池里在途的 7 秒请求每一次都得到了应答；停旧包的网关时不一定：九次里有七次赶上（那几次它先照常收了约 5 秒），顺丰池和入口池各有一次在约 5.3 秒被切断（502）。没有在途请求时断 0.2 到 0.5 秒：这两个包的 `gateway-authz` 相同，出站池不用重启它，所以比上一节短。有在途请求时最长断 7.0 秒。换完之后替身 Fabric 的发布和入口池的 `start` 每次都成功，没有要求重启。退回旧包之后看守仍是 `IN_SYNC`。

**入口池的 `route_timeout` 改到 10 秒以上时**，`layout` 会在 `.env` 里写 `GATEWAY_DRAIN`（最长的那个加 6 秒，封顶 50 秒），接着的 `start` 因此重建一次网关容器，断一两秒；只改路由的 `start` 不会。超过 44 秒的请求在重启时仍可能被切断。

**退回。** 同一条命令，换成旧包。

**真机上（2026-12-24，所有者同意后做的，包 `85caadf`）。** 三个池一个一个换，每个池只重建了 `agentgateway`，`gateway-authz` 没有重启（两个包里的程序相同）。每 0.2 秒一个的探测里，502 的时间最长：万邦 0.6 秒，顺丰 0.4 秒，入口 0.8 秒。换完三个网关都报 15 秒，带真令牌的调用都通，配置、发布历史和 Fabric 的代次（12、4）没变，看守 `whole`、`IN_SYNC`。停下来的是旧网关，换的时候没有慢请求在途，所以 15 秒这一条在真机上还没有遇到过。

### 告警发到企业微信（ADR-0037）

总览里的「需要处理」有事时发到企业微信的一个群，好了再说一次，每天一条小结。**可选：`ops.env` 不写 `ALERT_WEBHOOK_FILE`，什么都不多，单元与没有这个功能时一字不差。** 2026-12-23 装到了宿主机，真的群里收得到（见本节末尾「真机上」）。

**群里会收到什么。**

| 消息 | 什么时候 |
|---|---|
| 要处理、要留意 | 一件事持续 1 分钟；变重了，或者又多了一个后端、证书、服务时再说一次 |
| 仍要处理 | 「要处理」的一直没解决，每 4 小时一次（`ALERT_REPEAT`） |
| 已恢复 | 连着 5 分钟没再出现 |
| 运维控制台没有在更新网关的状态 | 控制台停了，或者写不出状态文件，超过 2 分钟。其间网关出了别的事这里不知道 |
| 网关告警已接上 | 第一次启动后 2 分钟左右，只有一次 |
| 网关每日小结 | 每天 09:00（`ALERT_DAILY_AT`，本机时间），没有事也发 |

**每天的小结是用来看它自己还活着的：哪天没收到，就是告警程序停了、机器停了，或者出不了网**，上机器看 `systemctl status idp-gateway-ops-alert`。

**离开这台机器的只有**池名、后端名、服务名、证书的文件名、次数、比例、时刻和控制台的网址。没有调用方是谁，没有令牌、IP、请求与应答的头和正文。

**装（每一步都由所有者自己做，或者当次同意）。**

1. 企业微信里选一个群，在群设置里添加「消息推送」（以前叫群机器人），复制它的 Webhook 地址。**这个地址就是密钥，拿到的人都能往群里发东西**：不要贴进聊天、工单、仓库，也不要写进 `ops.env`。
2. 在机器上把它放进一个只有 root 读得到的文件。用下面的写法，地址不进命令历史：敲回车之后粘贴地址，再回车，再按 `Ctrl-D`。

   ```
   ( umask 077; cat > /root/idp-gateway-wecom.webhook )
   ```

3. `ops.env` 加一行 `ALERT_WEBHOOK_FILE=/root/idp-gateway-wecom.webhook`。要改账号、小结的时刻、多久催一次，看 `ops.env.example`。
4. 备份 `$OPS_ROOT/{bin,ui,units,etc,console}` 和 `/etc/systemd/system/idp-gateway-ops-*`。用**带 `gateway-alert` 的新包**跑 `install.sh <ops.env> ops`。它建账号 `idp-ops-alert`，做 `attention/`（控制台写、告警的组读）和 `alert/`（`0700`，里面有地址的一份，`0400`）。`ops` 同时会换掉 `bin/` 里别的程序和页面，它们要重启才用上新的。
5. 比单元：`diff -r $OPS_ROOT/units /etc/systemd/system | grep -v '^Only in /etc'`。应当只多一个 `idp-gateway-ops-alert.service`，控制台那个多 `--attention-file` 一行，`ReadWritePaths` 多一个目录。还有别的不同，先弄清楚再往下。
6. 先手动试一条，群里要看到「网关告警：测试」。不成时它以非 0 退出并说原因（`errcode` 的数字，或者连不上），不会打印地址。

   ```
   runuser -u idp-ops-alert -- /opt/idp-gateway/ops/bin/gateway-alert --webhook-file /opt/idp-gateway/ops/alert/webhook --test
   ```

7. 换单元，重启控制台（约 1 秒，经过网关的请求不受影响），启用告警：

   ```
   install -m 0644 /opt/idp-gateway/ops/units/idp-gateway-ops-{console,alert}.service /etc/systemd/system/
   systemctl daemon-reload
   systemctl restart idp-gateway-ops-console
   systemctl enable --now idp-gateway-ops-alert
   ```

8. 验：`ls -l /opt/idp-gateway/ops/attention/attention.json` 是 `-rw-r----- idp-ops-console idp-ops-alert`，时刻在 15 秒以内；2 分钟左右群里来一条「网关告警已接上」（这一条是单元自己在沙箱里发的，第 6 步证明不了这一点）；`journalctl -u idp-gateway-ops-alert -n 20` 没有错误。

**换机器人**：改 `/root/idp-gateway-wecom.webhook`，再跑一遍 `ops`。不用重启，下一条就用新的地址。地址漏出去了，先在企业微信里删掉那个机器人。

**关掉一阵**：`systemctl disable --now idp-gateway-ops-alert`。控制台照样写那个文件，没有人读，不碍事。

**拆掉**：先关掉；`ops.env` 去掉 `ALERT_` 开头的行，再跑一遍 `ops`；把控制台的单元装回去，`daemon-reload`，重启控制台；删掉 `/etc/systemd/system/` 与 `$OPS_ROOT/units/` 里的 `idp-gateway-ops-alert.service`、`$OPS_ROOT/{alert,attention}`、`$OPS_ROOT/bin/gateway-alert` 和 `/root/idp-gateway-wecom.webhook`（`ops` 不替你删）；在企业微信里删掉机器人。

**参数写错**时单元停在 `failed`（退出码 2），不会一直重起；别的原因停了，10 秒后自己再起。

**真机上（2026-12-23，所有者同意后做的，包 `40b2e5f`）。** 先把 `$OPS_ROOT`（不含日志）复制到只有 root 能读的临时目录，`OPS_ROOT` 指过去空跑一遍 `ops`，不写 `ALERT_` 的行：生成的单元、池清单、名单与在用的相同，再动真的。之后照上面的步骤：第 5 步比单元，差别与写的一字不差；第 6 步测试消息发成功；第 7 步另外重启了 `gateway-logd`（换成新版，开统一的报错要用它），它和控制台各约 1 秒。启动两分钟后发出「网关告警已接上」，日志里没有错误，也没有出现过地址。三个池没有动。真出事时的消息、「已恢复」和每天的小结还没有在真机上见过。

### 只换控制台

新的一版只改了 `gateway-console` 和页面、池用的程序没有变时，不必跑 `ops`：`ops` 还会换掉 `gateway-logd`、`gateway-control`、名单导出的脚本，重写登录代理的配置和池清单。先核对这个前提：`git diff --stat <在用的提交> <新提交> -- cmd internal deploy` 里只有 `cmd/gateway-console`、`internal/opsconsole` 和文档，并且 `main.go` 的命令行参数没有变（变了单元也要换）。

1. `make-bundle.sh` 出包，取其中的 `SOURCE`、`ops/bin/gateway-console`、`ops/ui`，重算 `SHA256SUMS`，拷成 `/opt/idp-gateway/bundle.console-<提交>/`，在机器上 `sha256sum -c`。
2. 备份 `ops/bin`、`ops/ui`、`ops/units`、`ops/etc`、`ops/console`（里面有控制台的私钥，备份要 `0600`）；另留 `ops/bin/gateway-console.prev-<旧提交>` 和 `ops/ui.prev-<旧提交>`。
3. 先比 `gateway-console` 的校验和：与在用的相同就只换页面，不用重启。新的程序和页面各先放在旁边再 `mv` 过去（程序 `0755`，页面的目录 `0755`、文件 `0644`，都属 root），`systemctl restart idp-gateway-ops-console`。用 `systemd-run` 起一个脚本来做，连接断了也不会停在半路。
4. 验：服务 `active`，`/proc/<pid>/exe` 等于新的，`http://127.0.0.1:19100/ops/` 是 200 而且里面是新的资源文件名，`/ops/v1/overview` 不带令牌是 401；然后登录看一眼总览、请求、修改记录、池页。
5. 退回：换回两份 `.prev-<旧提交>`，再重启一次。

**之后要记得**：`/opt/idp-gateway/bundle` 没有换，拿它再跑 `ops` 会把控制台换回那个包里的旧版；先换成不早于新提交的包再跑。

**真机上（2026-12-22，所有者同意后做的，`17dd308`，ADR-0036）。** 照上面做的，脚本里加了验不过就自动换回，没有用到。从重启到新的应答不到 1 秒；前后的服务、容器、单元、池清单、名单比过，只有控制台的启动时间不同。登录后的页面由所有者看。

**同一天晚上换成 `1c00a92`**（V1.1，所有者同意后做的），同样的做法；验过之后才给 `roles.json` 写上 `names`，再重启一次确认它读得进。前后比过，变的只有控制台的程序、页面、名单文件和它的启动时间。从这一版起，`/opt/idp-gateway/bundle` 换新之前更不能拿它跑 `ops`：换回去的旧控制台读不了带 `names` 的名单，起不来。要退回旧版，先把 `names` 拿掉。

**2026-12-23 换成 `2ec8d51`**（V1.2，所有者同意后做的），这一版只改了页面：出的包里 `gateway-console` 与在用的逐字节相同，所以只换了 `ops/ui`，没有重启。控制台每次访问现读页面文件，换完就生效。前后的服务、容器、单元、池清单、名单没有差别。

**同一天中午换成 `95e7b85`**（V1.3，所有者同意后做的），程序和页面都变了，照第 1 至 4 步做，脚本里仍有验不过就自动换回，没有用到。从重启到新的应答约 1 秒。前后比过，变的只有控制台的程序、页面和它的启动时间；名单没有动，所以退回 `2ec8d51` 不用先改名单。登录后的页面由所有者看。

**同一天傍晚换成 `ca8b78f`**（ADR-0036 的页面问题、ADR-0041 的页面，所有者同意后做的），同样的做法，没有用到自动换回，从重启到新的应答约 1 秒。这一版的提交还改了池用的程序，所以只取了控制台的那一份：新控制台不写 `--attention-file` 时参数和单元都与以前相同，读旧版 `gateway-logd` 的记录只是没有请求编号，入口池的看守是旧版时「接入客户」页只写着为什么没有表单。`gateway-alert` 也放进了 `ops/bin/`，没有账号、单元和收信地址，没有起；开它要照「告警发到企业微信」跑一遍 `ops`。前后比过，变的只有控制台的程序、页面、多出来的 `gateway-alert` 和控制台的启动时间；三个池的文件和容器没有差别。登录后的页面由所有者看。

### 换上按接口统计的这一版（ADR-0042）

`gateway-logd` 和控制台两个都换。池、网关、看守和各池的 `site.env` 不用动，请求不受影响。

1. 换之前备份 `$OPS_ROOT`（`ops/bin`、`ops/ui`、`ops/units`、`ops/etc`、`ops/console`；备份 `0600`），记下在用的 `gateway-logd`、`gateway-console` 的校验和。
2. 先在副本上空跑一遍 `ops`（`OPS_ROOT` 指过去），比生成的单元、池清单和名单：应该一字不差。再跑真的 `install.sh <ops.env> ops`。
3. `systemctl restart idp-gateway-ops-logd`，约 1 秒没有请求记录。日志里每个池每一天出现一行 `written before requests were counted per route; rebuilding the day from the log`：它在后台从日志补以前的小时，不挡收日志。
4. `systemctl restart idp-gateway-ops-console`，约 1 秒。
5. 验：两个服务 `active`，登录后「接口」页有数；刚换完时页上可能写着「有几个小时只记了总数」，补完就没有了。请求页按一个接口查出来的条数，与接口页同一段时间的一致。

**先后。** 先 logd 后控制台；反过来也不出错，只是接口页先写明没有按接口的数。入口池的看守不用一起换：看守还是旧的时候，「接入客户」页读不出网关转哪些请求头，会当场说明；下次给入口池换包时一起换。**退回**：两个程序换回备份、各重启一次；旧的 `gateway-logd` 不认得按路由的那几项，会照样读完，之后写的小时没有它们。

**真机上（2026-12-24 12:35，所有者同意后做的，包 `7de5ec8`；不是验收通过）。** 两个程序的参数和单元与在用的相同，所以没有跑 `ops`，照「只换控制台」的办法换了 `gateway-logd`、`gateway-console` 和页面三样，脚本里验不过就自动换回，没有用到。`gateway-logd` 从重启到重新在听 0.33 秒，控制台 0.52 秒；前后的服务、容器、单元、池清单、名单没有差别。旧的小时约 20 秒内从日志补完：三个池共 55 个小时，每小时按接口加起来都等于按调用方的合计，也都与换之前的数一样。完整的包在 `/opt/idp-gateway/bundle.7de5ec8`，**以后跑 `ops` 用它或更新的**，`/opt/idp-gateway/bundle` 里还是旧的。这一步三个池的程序都没有换。登录后的页面由所有者看。

**入口池也能有 Fabric 的状态口了。** 装了这一版之后，接了 Fabric 的入口池可以在 `site.env` 写 `FABRIC_OPS_PORT`（要先有 `OPS_CA_FILE`）：`layout`、`fabric`，换 `<POOL_NAME>-fabric.service` 的单元并重启它，再跑 `ops`、重启控制台。**在这之前不要写**：以前的 `mkops.py` 会停在这一步，以前的控制台读到这样的池清单起不来。所以要退回旧控制台，先把这一行去掉、重跑旧包的 `ops`。

**入口池的看守和 Fabric 状态口（真机，同一天 12:52，所有者同意后做的，同一个包）。** 入口池的 `site.env` 加一行 `FABRIC_OPS_PORT`，用新包跑 `layout`、`fabric`；看守的单元没有变，`<POOL_NAME>-fabric.service` 只多了三项 `--ops-*`。依次重启看守、`gateway-fabric`、控制台，从重启到重新应答分别是 0.76、0.37、0.59 秒；没有跑 `start`，容器没有重启，在用的配置、发布历史和 Fabric 的状态文件都没有变，不带令牌的 24 次探测都是 401。没有跑 `ops`：用新包的 `mkops.py` 按三个池的 `site.env` 生成池清单，先证明不加这个端口时与在用的那份逐字节相同，加上之后只多 `fabric_status` 一项，再换上去。之后看守读出两个应用转给后端的请求头，状态口报 `myshop` 的发布已生效。两个出站池的看守没有换，它们没有「接入客户」页要读的东西。

### 换上按接口开权限的这一版（ADR-0045）

入口池的限流服务、看守（`gateway-control`）和控制台三个都换；出站池、`gateway-logd`、规格、`site.env` 不用动。换之前备份 `$ROOT/limiter/`、在用的程序和 `$OPS_ROOT`。

1. 入口池，不跑 `start`（`DC` 是池的单元里那一串 `docker compose … -f …`，在 `$ROOT/deploy/compose` 下跑）：

   ```
   systemctl stop <POOL_NAME>-keep.service
   <新包>/install/install.sh <site.env> layout     # 没有 grants.json 就建一份空的，0600；看一眼它在
   <新包>/install/install.sh <site.env> config
   DC up -d --no-deps --force-recreate gateway-limiter   # 启动参数多了一个，要重建，restart 不够
   DC run --rm --no-deps egress forget                   # 限流服务的地址变了，再 DC restart agentgateway
   DC restart front                                      # 报错脚本多了一种
   systemctl restart <POOL_NAME>-fabric.service          # 接了 Fabric 的池才有
   systemctl start <POOL_NAME>-keep.service
   ```
2. 控制台：照「只换控制台」。
3. 验：带有效令牌的请求照常（表是空的，谁也没有限制）；控制台「接口权限」页列得出应用和接口，左边写着「没有限制」。

**先后。** 先池后控制台；反过来也不出错，那一页会说这个池还不能按接口设。**退回**：先看表是不是空的。不空的话，换回旧程序那一刻起受限制的客户又能调全部接口；`grants.json` 留着不动，旧的限流服务不读它。

**演练过的**（开发机，2026-12-25，`tests/integration/bodies/grants_upgrade_rehearsal.py --rounds 3`，从 `c981d13` 到 `7157c11`，来回四趟，28 项全过）：每趟最多断两下，换限流服务约 0.5 秒（503），重启 front 约 0.25 秒（连接被重置）；限流服务的地址没有变过；封禁和限额都在；退回去之后限制没有了，再换上来原来的表项又生效；没有 `layout` 就 `start`，在动容器之前停下。

**真机上（2026-12-25 17:12，所有者同意后做的，包 `7157c11`；不是验收通过）。** 先在副本上空跑 `layout`、`config`，变的只有三个程序、两个 compose 文件里的一行、报错脚本和新的空表。带有效令牌的探测每 0.25 秒一次，127 次里一次 503、一次连接被重置；重建的只有限流服务，重启的只有 front，地址没变，没有新的发布。替身和 myshop 的十种调用换前换后一样；看守给出的 156 个接口都有编号。控制台重启到重新应答 0.7 秒。登录后的「接口权限」页由所有者看。

### 换上按要办的事分的这一版（ADR-0044）

变的是 `gateway-console`、页面和 `gateway-alert`（多认一种「客户文档没有跟上」），另有两个缺省不装的脚本。`gateway-logd`、池、网关、看守都不用动。

- **只要新的页面**：照「只换控制台」做。没有写新的几项，控制台的参数和单元一字不差。首页「发布接口」不会有 Fabric 和文档的链接，页上照实写。
- **要链接、要文档自动更新**：照「客户文档站」的「自动更新」加 `ops.env` 的几项，跑 `ops`，换控制台的单元；接了企业微信的，`gateway-alert` 也重启一次。
- **要在页面上建客户账号**：另问所有者，照「在页面上建客户账号」。

验：登录后先到首页；四个入口各点一次；旧的地址（书签）照常。**退回**：换回旧的程序、页面和控制台的单元，重启一次；先停掉新加的 `.timer` 和 `.socket`。旧的控制台读到修改记录里「接入客户」的那几条，只会写「改了一项设置」，不出错。

**真机上（2026-12-24 15:45，所有者同意后做的，包 `3e25008`；不是验收通过）。** 只做了第一条：换 `gateway-console` 和页面，重启控制台一次，0.7 秒后恢复应答。`gateway-logd`、`gateway-alert`、单元、`ops.env`、池清单、名单、所有容器都没变；没有跑 `ops`。文档自动更新和在页面上建账号都没有开。装在 `bundle.console-3e25008`（只有控制台的两样）；旧的在 `ops/bin/gateway-console.prev-7de5ec8-3e25008` 和 `ops/ui.prev-c981d13`。以后跑 `ops` 要用 `3e25008` 或更新的整包，用旧包会把控制台换回去。登录之后的页面没有由执笔的助手在真机上看过，它没有账号。

### 登录是怎样接上的（在开发机上对着本机的 Gatekeeper 量过）

- 控制台自己验访问令牌：RS256、签发者、受众 `idp-ops-console`（`ops.env` 的 `AUDIENCE`）、`exp`；取 `sub`。令牌放在 oauth2-proxy 发给上游的 `X-Forwarded-Access-Token` 里（`oauth2-proxy.yaml` 的 `injectRequestHeaders`：用 alpha 配置时 `--pass-access-token` **不起作用**，上游收到的头是空的）。控制台不读任何身份头。
- 受众怎么进令牌：代理的授权请求带 `audience=idp-ops-console`（`oauth2-proxy.yaml` 的 `loginURLParameters`，与 API Fabric 在同一台机器上对同一个 Gatekeeper 的做法相同）。Gatekeeper 的 login-consent 把请求的受众原样放进令牌；Hydra 只放客户端登记过的受众。本机量到：带参数且客户端登记了 → `aud` 恰好是 `["idp-ops-console"]`，RS256，有效期 600 秒，有刷新令牌；不带参数 → `aud` 是 Gatekeeper 的整个 `TOKEN_AUDIENCE` 列表（别的服务的受众也在里面）；带参数而客户端没有登记 → Hydra 拒绝（`Requested audience 'idp-ops-console' has not been whitelisted`）。
- 会话放 cookie（不要 Redis）：访问令牌加刷新令牌加 ID 令牌拆成两个 cookie（约 4 KB 一个；代理会打一行警告，说超出 4 KB，建议 Redis，不用理它）。`SESSION_REFRESH`（缺省 5 分钟）要短于令牌的 600 秒：本机量到，刷新间隔设成 10 秒时，过了 13 秒的下一个请求让 cookie 的值整个换了，Gatekeeper 的刷新令牌流程通。
- 代理在 bridge 网络上连不到宿主机回环（本机量到：容器里连 `127.0.0.1:19100` 和 docker0 的网关地址都是 connection refused），所以用 `network_mode: host`；控制台的 `--listen` 只认回环的检查不放。代价写在 `compose/oauth2-proxy.yml` 的开头。
- **cookie 的属性与 `SameSite=Strict`。** 会话 cookie：`__Secure-idp-ops`（拆开后是 `_0`、`_1`），`Path=/ops/`，`HttpOnly`，`Secure`，`SameSite=Strict`（`__Host-` 要 `Path=/`，与 `/ops/` 冲突，所以用 `__Secure-`）。要做到 Strict 要两处配合，都是量出来的：（1）oauth2-proxy 对它自己的 CSRF cookie 和会话 cookie 只有一个 SameSite 开关；设 `strict`，从 Gatekeeper 跳回 callback 那次跨站导航不带 CSRF cookie，登录失败（`CSRF cookie ... was not found`）。所以代理出 `lax`，nginx 的 `proxy_cookie_flags` 把会话那几个 cookie 改成 `strict`，15 分钟的 CSRF cookie 留 `lax`。（2）Strict 的会话 cookie 也带不进「从 Gatekeeper 跳回来」那一连串导航，包括 callback 之后 302 到 `/ops/` 那一次：代理要是拦着 `/ops/`，登录后回到 `/ops/` 又被拦，转圈（量到：`limit_req` 把它挡成 429）。所以代理放行页面本身（`/ops/`、`/ops/assets/…`、图标，`OAUTH2_PROXY_SKIP_AUTH_ROUTES`，静态壳，里面没有数据），页面在同源的 `/ops/v1/me` 得到 401 之后自己去 `/ops/oauth2/start`（`console/src/App.tsx`；上一次送去之后一直没有登录成功又在 30 秒内得到 401 就不再送，说一句话，免得令牌被控制台拒绝时无限转圈）。`/ops/v1/` 上没有会话是 401（`OAUTH2_PROXY_API_ROUTES`），不是 302。
- 退出：`https://gw.idp.xyz/ops/oauth2/sign_out?rd=/ops/` 清掉控制台这边的会话（不带 `rd` 会落到 `/`，站点上是 404）；Gatekeeper 那边的登录不归它管（与 Fabric 的门户一样）：本机的 Gatekeeper 上再开 `/ops/` 又出登录页，生产上的会话策略没有量。页面里没有退出的链接。
- nginx：`add_header` 在一个 location 里只要写了就不再继承 server 级的，所以 HSTS 和 nosniff 在 `/ops/` 里重写；CSP 与控制台自己给页面的同一条；浏览器收到每个头两份（控制台自己也发），值相同。`/ops/oauth2/` 的访问日志用只记路径的格式（`idp_ops_oauth`，`nginx-ops-zone.example.conf`）：站点默认的格式会把 callback 请求行里 Gatekeeper 给的一次性授权码写进 `access.log`。oauth2-proxy 的请求日志关掉（同样的原因，登录和失败的事件仍在）。

### 在 Gatekeeper 上要做的（要所有者当次同意）

控制台不写 Gatekeeper。登记它的网页客户端要对 Gatekeeper 写三次，清单（端点、方法、正文、改变什么、怎么撤销）在 ADR-0031 的「做出来了（工作包 7）」。第一次写给的客户端密钥只出现一次，存进 `OIDC_CLIENT_SECRET_FILE`（0600，仓库之外）；`ops` 要读它，所以登记在先。

### 装的次序和每一步的回退

1. **先在开发机或这台机器的空目录里把包验一遍**：`sha256sum -c SHA256SUMS`；`make-bundle.sh` 的 `ops/` 在。
2. **Gatekeeper 上登记客户端**（上一节）。回退：见 ADR 里每一步的撤销。
3. **`install.sh <ops.env> ops`**（要 root）：账号、目录、二进制、页面、运维控制台客户端 CA 与控制台的客户端证书（私钥做出来就搬进 `console/`）、池清单、名单（没有才建）、登录代理的 compose 和密钥、单元。不碰任何池、不碰 nginx、不起任何东西。可重复跑。回退：删 `$OPS_ROOT` 和两个账号。
4. **各池加日志**（每个池一遍，先出站池再入口池）：`site.env` 写 `LOGD_ADDR=127.0.0.1:5140`（要与 `ops.env` 的 `LOGD_LISTEN` 相同），停看守，`layout`、`start`（`start` 重建网关和限流服务或 `gateway-authz`），`install.sh <site.env> units <目录>` 重做两个单元（叠加文件里多了 logging 的），换进 `/etc/systemd/system/`，`daemon-reload`，起看守。**要先起 `idp-gateway-ops-logd`**：它没起时池照常服务，只是这一段没有请求记录。预期的中断（开发机上用 0.25 秒一次的调用方量到）：入口池 7 个连续的 502 约 1.75 秒（`front` 在网关重建时答的；ADR 写的 503 是限流服务的超时，这里是网关整个重建，所以是 502）；出站池同样 7 个 502 约 1.75 秒。不加 `LOGD_ADDR` 的池，`layout`、`.env`、文件列表与没有这个开关时一字不差。回退：删 `LOGD_ADDR` 一行，同样的步骤再走一遍（回到 docker 的默认日志）。
   - 入口池先把装机包换成带管理口的这一版：用旧包（`d74c6d1`）装的入口池，`site.env` 加 `LIMITER_ADMIN_PORT`，`layout`、`config`、`start`：只有限流服务被重建，开发机上 0.25 秒一次的调用方看到 1 个 503（约 1 秒，限流服务那一跳的超时）；其余容器、证书、会话密钥都没动（当时 `pki/` 多了 `ops-console` 一对；现在控制台的证书不在池里做，见「让池给控制台管」），`limiter/` 多了 `blocks.json`（空）和 `changes.jsonl`。再跑一遍 `layout`、`config`、`start` 不重建任何容器。
   - **控制台改过限额之后，`layout` 拒绝覆盖**（退出码 3，见上面「限流服务」）：想在控制台改限额之后再给这个池加日志，先 `limits-export`。最省事的次序是日志先于控制台的第一次改动。
5. **装单元、起服务**：`install $OPS_ROOT/units/idp-gateway-ops-*.service /etc/systemd/system/`；`daemon-reload`；`enable --now` logd、jwks、console、login。回退：`disable --now` 这四个。池照常服务。
6. **nginx**：`nginx-ops-zone.example.conf` 放 http 级（例如 `/etc/nginx/conf.d/idp-gateway-ops.conf`），`nginx-ops-location.example.conf` 放成 `/etc/nginx/snippets/idp-gateway-ops-location.conf`，在 gw.idp.xyz 的 443 站点里 `/providers/` 之前 `include` 它（`nginx-site.example.https` 里有一行注释掉的），`nginx -t`，`reload`。要 nginx 1.25.1 以上（`proxy_cookie_flags` 要 1.19.3）。回退：去掉 `include`，`reload`；`/providers/…` 不受影响。 这个文件也把首页 `/` 用 302 送到 `/ops/`，只输入域名的人不会看到 404（真机上 2026-12-24 加的，前后比过，别的路径和同一台 nginx 上别的站点都没变）；站点里已经有自己的 `location = /` 时，删掉文件里的那一条。
7. **名单**：`$OPS_ROOT/etc/roles.json` 写操作员的 `sub`（仓库所有者一人），控制台马上读到，不用重启。

整套的回退：停四个单元，去掉 nginx 的 `include`；各池照常服务。拿掉封禁功能之前先在控制台里解封所有表项，改过的限额先 `limits-export`（ADR-0031「变更与回退条件」）。

### 加一个查看者、换客户端证书

- **加查看者（或操作员）**：在 Gatekeeper 的管理界面或 `GET /admin/api/users` 查到那个人的 `sub`（用户 id），root 改 `$OPS_ROOT/etc/roles.json`：`{"operators":["<sub>"],"viewers":["<sub>","<sub>"]}`。控制台看到文件变了就重读，不用重启；文件被组或别人可写时控制台拒绝使用。那个人所在的租户要在 Gatekeeper 上给这个应用启用（上面写的第三次写）。不在名单上的人登录了什么也看不到（403）。
- **给人写上名字**：同一个文件里另加一项 `"names":{"<sub>":"<名字>"}`（可以没有；名字 1 到 128 字节，不带控制字符）。修改记录、封禁、停用、发布历史里就显示名字，编号在提示里。名字只影响显示，**不给权限**：能不能进来只看 `operators` 和 `viewers`。离开的人从两份名单里拿掉、名字留着，旧记录才认得出是谁，「谁能用控制台」把这些人另列在「以前的人」。名字随文件走，名单上的人都看得到，不要写进仓库。**先换控制台、后写 `names`**：不认得这一项的旧控制台会拒绝整份文件，沿用上一份，重启时起不来；退回旧控制台之前同样先把 `names` 拿掉。
- **换控制台的客户端证书**（一年有效）：`ops` 在不到 30 天到期时自己重签（CA 不变、私钥重做、新私钥搬进 `console/`），所以到期前重跑一遍 `install.sh <ops.env> ops`，再 `systemctl restart idp-gateway-ops-console`。各池信的是 CA，不用重启。要提前换：删掉 `$OPS_ROOT/ca/ops-console.crt` 与 `$OPS_ROOT/console/client.key` 再跑。CA 本身五年；换 CA 要所有池的 `OPS_CA_FILE` 内容变了、各池 `layout` 加 `start`（`start` 发现容器里的 CA 与磁盘上的不同就重建那一个服务）。
- **换 cookie 密钥或客户端密钥**：改 `login/secrets.env`（或 `OIDC_CLIENT_SECRET_FILE` 后重跑 `ops`；cookie 密钥重跑 `ops` 不会换，要换就删掉 `secrets.env` 里那一行），`docker compose -p idp-gateway-ops-login -f oauth2-proxy.yml up -d --force-recreate`；所有会话作废，人要重新登录。

### 量到的、没有验的

- 开发机（非 root，一个账号）：权限靠另一个 uid 的容器核对：控制台组的成员读得到日志天文件、名单、池清单、证书，读不到客户端私钥和 `secrets.env`；组外的 uid 读不到任何一样（`0640`、setgid 目录的继承用真的 `gateway-logd` 验过）。**账号的创建、`chown`、root 下的单元、`DynamicUser` 的 jwks 单元没有验**：开发机上单元装成用户级的 systemd 单元，去掉了 `User=`、`Group=`、`ProtectHome=`、`PrivateTmp=`、`DynamicUser=`，其余的加固项（`ProtectSystem=strict`、`NoNewPrivileges`、`ReadWritePaths`、`RestrictAddressFamilies`、`SystemCallArchitectures` 等）在里面真的生效，三个进程都起得来、写得进自己的目录。
- 限流服务的 `changes.jsonl` 是 0600、属池的账号，控制台读不了，所以经管理口的 `GET /v1/ops/changes` 读：「修改记录」页合并控制台自己的审计与各入口池限流服务的记录；某个池的限流服务答不出来时，页面说一句、其余照常。
- 日志里没有令牌和 cookie：开发机上把本次登录的 cookie 值、调用方令牌、客户端密钥、cookie 密钥拿去扫了控制台、logd 的日志文件、控制台的审计、限流服务的改动记录、oauth2-proxy、nginx、看守和池里各容器的日志，没有一处出现；也没有 JWT 形状的串和 `ory_at_`、`ory_rt_`。nginx 站点默认的访问日志里有一次性授权码（`ory_ac_`），所以上面用了只记路径的格式。

## 为什么一家一个池

2026-12-02 头一次装机，把两家承运商放进了一个池，用合成的快照和一份合在一起的登记表（那个池的发布 1 和发布 2）。同一天发现这与 ADR-0020 决定 4 不合：接到那个池上的 `gateway-fabric` 会编译并发布一家承运商的配置，盖掉合成的那份。负责人定了一家一个池，合成的做法从这些脚本里删掉了。

改过的脚本先在本机演练：对着本机的 Gatekeeper 并排装了两个池，各自发布成功；两个调用方里只登记在万邦那个池的一个，打顺丰的池是 403 `SERVICE_NOT_GRANTED`；把顺丰的路径发到万邦的池、把万邦的路径发到顺丰的池，都是 404；顺丰那个池的看守把被杀掉的 `signer` 和 `front` 在 5 秒内起了回来，万邦的池没有被碰。

同一天在那台机器上换了过去：两个新池先装在新的端口上，旧的合成池照常应答；两个新池各自发布成功（各是自己的发布 1）、单元装好之后，宿主机 nginx 按路径前缀改指到两个 `front`，然后停掉旧池，删了它的单元、容器和目录。换过去之后经公网名字：没带令牌 401，受众不对 401，账户没有授权 403，登记表外的路径 404，两家之外的路径由 nginx 答 404；万邦 whoami 200；顺丰查一个不存在的单号 200；只登记在万邦那个池的调用方打顺丰的路由是 403 `SERVICE_NOT_GRANTED`。`install/walk.py` 又各走了一遍：万邦建单、查询、删除都是 200，删除后再查 404；顺丰建单、查询、面单都是 200，取消第 3 次被接受（7 秒）。两张测试单都清掉了。真的 systemd 下，顺丰那个池的看守把被杀掉的 `signer` 和 `front` 在 6 秒内起了回来。调用方用的地址没有变。

## 量过和验过的

下面这些除非另有说明，都是 2026-12-02 在头一个、两家合在一起的池上量的。

- 整个过程先在本机演练过一遍，包括在一个用原模型起的本机 Gatekeeper 上做模型迁移，然后才上那台机器。
- 在那台机器上经公网名字：没带令牌 401；令牌的受众不对 401；账户没有授权 403（含一家的账户去打另一家的路由）；登记表外的路径 404；万邦 whoami 200；顺丰查一个不存在的单号 200，带着承运商解密后的业务应答。
- 同一天用 `install/walk.py` 经公网名字各走了一遍：万邦建单 200、查询 200、删除 200，删除后再查 404；顺丰建单 200、查询 200（刚建的单落在 `wrongData` 里）、面单 200 并带回地址、取消第 4 次被接受（前三次是业务码 `500`，共 13 秒）。两张测试单都清掉了。各只走了这一遍。
- 真的 systemd 下，看守在 4 秒内把被杀掉的 `front` 和 `pdp-mtls` 起了回来（那时还没有加签名器）。
- 那台机器是 Ubuntu 26.04，docker 29.1.3，compose 2.40.3，systemd 259。
- login-consent 重启约 10 秒。
- 顺丰的令牌接口从那台机器应答，量到 84 毫秒到 1.2 秒；头两次顺丰请求是 503 `CREDENTIAL_UNAVAILABLE`（取令牌限时 800 毫秒），之后的请求用的是缓存的令牌。（2026-12-22 的改动把取令牌挪到后台、交换限时放到 5 秒，见 ADR-0014 V1.4；同日装到了那台机器上。）

## 没有做的、要知道的

- 没有真的重启过那台机器。
- 两家沙箱都是明文 HTTP，到承运商的 TLS 没有验过。
- `pdp-mtls` 检查的是客户端证书的 CN，不是 SAN 里的 URI；Gatekeeper 自己的端口仍然不要客户端证书就应答（只要 PDP 令牌）。
- 令牌里没有环境这个声明，路由上写的是常量 `TEST`；一个池只信一个签发者。
- 叶子证书有效一年，没有东西自动去续，要人来做（「证书续期」）；那一套步骤还没有在真机上做过。
- 顺丰的访问令牌，同一个沙箱应用只有最新的一枚有效：别处用同一个应用取了，机器上缓存的那枚就作废。
- 一台机器上两个池就是两个看守、两套 CA、两个 gateway-authz；顺丰令牌的取用不是两份：只有顺丰的池取。单元名和项目名都来自 `POOL_NAME`。
- 这些脚本只在一台机器上跑过。

接 gateway-fabric 的池另有（上面那一节是在开发机上演练的，没有在真机上做）：

- 演练是非 root、`RUN_USER` 就是跑脚本的人：以 root 跑、池的账号另是一个时的属主与权限（`own`、root 专有的 `ca.key`、`FABRIC_CLIENT_DIR` 的 CA 私钥）没有走过；systemd 单元只生成、没有装，看守和 gateway-fabric 都是直接跑单元里的命令行；宿主机防火墙、Fabric 的 docker 网络的子网、真正的 Fabric worker 都没有碰（演练里 worker 是 docker 网络里的 Python 客户端，网络是临时建的）；宿主机上 docker compose 的版本没有核对（叠加文件只用所有 2.x 都有的合并规则）。
- 核对要宿主机有 PyYAML；取 agentgateway 要宿主机上有池在用的那个镜像（已经在跑它，所以有）。
- 单一写入者靠安装脚本的守卫，不靠代码：直接跑 `gateway-control publish` 不受它拦。

入口池另有：

- 桥只核对客户端证书的 CN（`gateway`），不是 SAN 里的 URI（与 `pdp-mtls` 一样）。
- 桥后面的应用重启之后，请求会失败几秒：套件里在应用停下之后看到 504，分别持续到 5.6 秒和 8.1 秒（两次运行）。
- front 不看调用方送来的 Host：公网名字由宿主机 nginx 的站点管，front 只看路径的第一段。
- 限流服务的桶在它自己的进程里，是近似的（`LOCAL_APPROXIMATE`）：它重启或限额文件换入之后，每个桶都是满的；只有一个实例，没有多个网关之间共享的额度。
- 限额的数字是起始值，没有压测依据；限流服务在每个入口请求的路径上，没有在真机上装过；它挂了，入口就挂了（失败即拒绝，见「限流服务」）。
- 桶的表超过 8192 个键之后，每扣一次都要把全部的键排一遍（出站原来的做法，没有改）；要到那个数得有上万个验得过的不同主体或租户。
- 入口池在真机上后面只有一个替身应用（下面「入口池在真机上」），没有接过任何产品应用。
- 两份 nginx 站点示例的占位名不同：出站的是 `gateway.example`，入口的是 `ingress.example`。替换时各换各的；2026-12-02 在真机上就因为拿出站的占位名去换入口那一份，`nginx -t` 没过（证书路径还是占位名），按步骤退回到只有 80 口的那一份之后改对重做的。
- 入口池的 `pki/` 里只有 CA、网关、回读口、发布器这几张，带桥时另有桥的那一张，另有限流服务的服务端证书和控制台的客户端证书（`mkpki.sh --ingress --limiter`）；出站池才有的四张不做。
