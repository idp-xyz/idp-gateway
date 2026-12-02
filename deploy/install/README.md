# 单机安装脚本

这个目录是把 [`deploy/compose/`](../compose/README.md) 的单机池装到一台机器上的脚本，机器上已经有一个 Gatekeeper。2026-12-02 头一次用：装在 gw.idp.xyz，调用方令牌由同一台机器上的 gk.idp.xyz（Gatekeeper）签发，承运商接了两家沙箱，万邦速达和顺丰国际。

一个池只带一家承运商，这是 ADR-0020 决定 4 给 `gateway-fabric` 定的形状：一个进程、一个池、一家承运商。一台机器上装几家就装几个池，并排放，各用各的 `site.env`。

它不是通用的安装器。脚本是那一次装机里跑过的，按那台机器的样子写；换一台机器要先读、再改。池本身是什么、各组件做什么，仍以 [`deploy/compose/README.md`](../compose/README.md) 为准。

## 文件

| 路径 | 是什么 |
|---|---|
| `make-bundle.sh` | 从一个提交的干净导出里编出三个二进制，连同下面的文件和 `deploy/compose`、`deploy/providers` 里的文件装成一个目录（装机包） |
| `mkunits.py` | 由 `deploy/compose` 的两个 systemd 单元，给一个命名的池（`--pool-name`）和它的根目录（`--root`）生成带项目名、叠加文件和 `--tend` 的版本，单元名取自池名 |
| `site.env.example` | `install.sh` 的输入，每项一行说明；例子是万邦速达的池，顺丰国际的池要改哪几项写在它的注释里 |
| `nginx-site.example.http`、`nginx-site.example.https` | 宿主机 nginx 的站点：先只有 80 口（certbot 的 webroot 验证和跳转），证书有了之后再接上 443 的那一段；443 这一段一个公网名字，按路径前缀 `/providers/wanbexpress/`、`/providers/sfintl/` 分给两个池的 front |
| `install/install.sh` | `layout`、`config`、`start`、`status` 四步；每步可单独、重复地跑；一次装一个池，由 `site.env` 的 `POOL_NAME` 和 `CARRIER` 定是哪一个 |
| `install/mkpki.sh` | 这个池自己的 CA 和各跳的证书（openssl） |
| `install/mkpolicy.py`、`mktokens.py`、`mkapps.py` | 登记表（一家的样例、一个账户、一个或几个客户端，逗号分开）、万邦的开发者令牌表、顺丰的应用文件 |
| `install/mksnapshot.py` | 把一家承运商的 `agentgateway.yaml` 换上本机的签发者和调用方域名，写成这个池的快照 |
| `install/smoke.py`、`smoke_sf.py` | 只读的冒烟：万邦 whoami；顺丰查一个不存在的单号 |
| `install/walk.py` | 在沙箱里把两家的业务流程各走一遍：万邦建单、查询、删除；顺丰建单、查询、面单、取消。请求体是两个套件里沙箱接受过的那两份；单号一拿到就写进日记文件，全部清掉才删 |
| `gk/` | 改 Gatekeeper 用的脚本：`migrate_model.sh`、`fga_add_type.py`、`pdp_ask.py`、`gk_data.py`。`provider-account.types.json` 由 `make-bundle.sh` 从 `tests/integration/gatekeeper/` 取 |
| `compose/pdp-mtls.yml`、`pdp-mtls.nginx.conf.in` | 池和 Gatekeeper 授权口之间的 mTLS 代理（一个 nginx 容器）。`install.sh` 的 `layout` 把 `@PDP_UPSTREAM@` 换成 `PDP_UPSTREAM` |
| `compose/pdp-mtls.local.yml` | 只供本机演练：把 `pdp-mtls` 另接进本机 Gatekeeper 的网络。装包时要加 `--with-local-overlay` 才放进去 |

`install.sh` 不让两个池共用任何东西：每个池有自己的二进制副本、compose 目录、池的数据、`authz/` 文件、CA 和证书、`pdp-mtls`、JWKS，自己的 docker compose 项目和自己的一对 systemd 单元，本机口也各不相同。

装机包的布局是 `bin/`、`compose/`、`install/`、`gk/`、`providers/`，外加一行的 `SOURCE` 和 `SHA256SUMS`。`install.sh` 按自己所在的位置找其余的文件。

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
- 顺丰的令牌接口从那台机器应答，量到 84 毫秒到 1.2 秒；头两次顺丰请求是 503 `CREDENTIAL_UNAVAILABLE`（取令牌限时 800 毫秒），之后的请求用的是缓存的令牌。

## 没有做的、要知道的

- 没有真的重启过那台机器。
- 两家沙箱都是明文 HTTP，到承运商的 TLS 没有验过。
- `pdp-mtls` 检查的是客户端证书的 CN，不是 SAN 里的 URI；Gatekeeper 自己的端口仍然不要客户端证书就应答（只要 PDP 令牌）。
- 令牌里没有环境这个声明，路由上写的是常量 `TEST`；一个池只信一个签发者。
- 叶子证书有效一年，没有东西去续。
- 顺丰的访问令牌，同一个沙箱应用只有最新的一枚有效：别处用同一个应用取了，机器上缓存的那枚就作废。
- 一台机器上两个池就是两个看守、两套 CA、两个 gateway-authz；顺丰令牌的取用不是两份：只有顺丰的池取。单元名和项目名都来自 `POOL_NAME`。
- 这些脚本只在一台机器上跑过。
