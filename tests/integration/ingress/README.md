# 入口：编译结果在单机池上，两个应用后端

这不是验收通过。设计是 [ADR-0027](../../../docs/adr/ADR-0027.md)（Proposed）；2026-11-23 的单后端测量记在 [ADR-0016](../../../docs/adr/ADR-0016.md) V1.3，那份证据（`evidence/pool-standin.json`）是旧规格形状的，下面 2026-12-02 的结果还没有新的证据文件。

`pool.py` 用 `gateway-control compile` 编一份入口规格，再用 `gateway-control publish` 发到 `deploy/compose/compose.yml`。那份 compose 文件不改。池里有两个应用后端：

每个后端写着 `max_request_body`（`bridged` 是 `4m`，`direct` 是 `1m`，见 IN-48）。桥（`mkbridge.py`）在每个 server 里写 `client_max_body_size 64m;`，不压低 front 按规格放行的值。`direct` 另有一条只收 `POST` 的登记路径 `/v1/uploads`，给 IN-48 用。

- `direct`：`caller_token: STRIP`，替身是要网关客户端证书的 TLS 服务（`standin.py`），自己的证书。
- `bridged`：`caller_token: PRESERVE`，`forward_request_headers: ["idempotency-key"]`，替身是明文 HTTP（`standin.py --plain`），在套件自己建的一个 docker 网络里（`idp-gateway-ingress-test-app`，代表应用的网络），不在池的默认网络上。只有 `backend-bridge` 够得着它：桥由 [`deploy/install/install/mkbridge.py`](../../../deploy/install/install/mkbridge.py) 生成，叠加文件和 nginx 配置都在本次运行的临时目录里。桥的服务端证书由套件自己的 CA 签（套件已有签发的办法，CA 在内存里，不走 `mkpki.sh --server-leaf`），带桥的每个 `server_name` 作 DNS 名。桥有 `host_header`，应用看到的 Host 就是它。

调用方只打 `front`，不打网关自己的业务端口。池的 `front` 跑的是由本次运行的规格生成的配置：[`deploy/install/install/mkfront.py`](../../../deploy/install/install/mkfront.py) 读同一份规格，写出 `ingress-front.nginx.conf` 与只换 `front` 配置挂载的叠加文件（都在运行的临时目录里）。**对外一个域名**：调用方对 `front` 的每个请求都是 `/<后端 key>/<后端自己的路径>`，Host 都是同一个（`api.unified.example`）；规格里后端的 `hostname`（`direct.ingress.example`、`bridged.ingress.example`）只在 `front` 与网关之间用，调用方不再送。`front` 按请求行的原文切第一段，后面的部分（含查询串）一个字节不改地交给网关，Host 换成按第一段查出的 `hostname`（ADR-0027「去前缀按请求行的原文切」）。替身与网关看到的路径因此仍是后端自己的路径，不带前缀。没有 `gateway-authz`，没有承运商凭证。每条业务路由在令牌验过之后问池里的限流服务 `gateway-limiter`（ADR-0028，下面「限流」）。限流服务的叠加文件是安装脚本用的那一份，原样：[`deploy/install/compose/gateway-limiter.yml`](../../../deploy/install/compose/gateway-limiter.yml)（套件把它排在 `pool.yml` 之前）。`pool.yml` 最后一个叠加，只多出替身和一个 `outsider`；它还把桥和 `front` 的 nginx.conf 那两个卷换成运行目录里的文件（生成的叠加文件里写的是 `./backend-bridge.nginx.conf` 与 `./ingress-front.nginx.conf`，在这里会落到 `deploy/compose/`）。

## 怎么跑

```bash
.venv/bin/python tests/integration/ingress/pool.py
.venv/bin/python tests/integration/ingress/pool.py --evidence     # 写 evidence/pool-standin.json
.venv/bin/python tests/integration/ingress/pool.py --control no-readback-route
.venv/bin/python tests/integration/ingress/pool.py --control backend-untrusted-ca
.venv/bin/python tests/integration/ingress/pool.py --control loose-segment-class
.venv/bin/python tests/integration/ingress/pool.py --control shared-audience
.venv/bin/python tests/integration/ingress/pool.py --control no-subject-rule
.venv/bin/python tests/integration/ingress/pool.py --control bridge-no-client-check
.venv/bin/python tests/integration/ingress/pool.py --control front-normalising
.venv/bin/python tests/integration/ingress/pool.py --control no-limiter-hop
.venv/bin/python tests/integration/ingress/pool.py --control limiter-fail-open
.venv/bin/python tests/integration/ingress/pool.py --control front-default-body
.venv/bin/python tests/integration/ingress/pool.py --control log-full-query
.venv/bin/python tests/integration/ingress/pool.py --control bridge-default-body
.venv/bin/python tests/integration/ingress/pool.py --control no-block-check
.venv/bin/python tests/integration/ingress/pool.py --control no-version-check
.venv/bin/python tests/integration/ingress/pool.py --control front-fixed-wait
.venv/bin/python tests/integration/ingress/pool.py --control bridge-fixed-wait
.venv/bin/python tests/integration/ingress/pool.py --control bridge-short-grace
.venv/bin/python tests/integration/ingress/pool.py --control location-raw
.venv/bin/python tests/integration/ingress/pool.py --control location-unchecked
.venv/bin/python tests/integration/ingress/pool.py --control gateway-keeps-location
.venv/bin/python tests/integration/ingress/pool.py --control gateway-keeps-cookie
.venv/bin/python tests/integration/ingress/pool.py --control app-unmarked
```

要 docker、`/usr/local/go/bin/go`、锁定的 agentgateway 1.7.0 二进制，以及仓库的 `.venv`（PyJWT、cryptography、PyYAML）。`--evidence` 把这一次运行记到 `evidence/pool-standin.json`，与万邦、顺丰的池套件同一个做法：先提交代码，从干净的工作区跑，证据单独提交，文件里的 `commit` 指向被测的那份代码。它不能和 `--control` 一起用：对照不是这份配置的证据。

本机端口占 `27651`（front）、`27652`（回读口）、`27653`（发布器的临时容器）、`27654`（限流服务的管理接口，叠加文件发布到回环）。都绑 `127.0.0.1`。IN-60 另在宿主机上起限流服务进程和 `install.sh`，用的是空闲的临时端口。和黑盒、compose、万邦、顺丰的池不能同时跑。

限流服务判定的那个端口没有发布，只在池的网络上，别名 `gateway-limiter.idp.test:9445`；管理接口（ADR-0031）是第二个监听 `9446`，只发布到宿主机 `127.0.0.1:27654`。compose 项目名是 `idp-gateway-ingress-test`。结束时不论成败都 `docker compose down -v`，再删自己的容器、两个网络（池的和应用的）和临时目录。证书、密钥和令牌每次现做，不进仓库，也不进证据文件。替身记录里的 `Authorization` 只留 SHA-256，所以 `PRESERVE` 后端的记录里没有令牌，逐字节的比较靠哈希。

规格里的主机名、签发者、受众是 `.example` 或 `.test`。`listen_port` 也是 `front` 转给网关的端口（`mkfront.py` 取它）。`listen_port` 是 8081，`readback_port` 是 8443，这是 `compose.yml` 和 `front.nginx.conf` 用的端口。`direct` 的上游名字是 `stand-in.ingress.example`，在 compose 网络上是替身的别名。`bridged` 的 `upstream_host` 是 `backend-bridge.idp.test:9443`，那是桥服务在池网络上的别名（编译器只收带点的名字，服务名 `backend-bridge` 写不进规格，见 `mkbridge.py` 的 `gateway_name`）；`upstream_sni` 是桥的 `server_name`。网关把这个名字同时用作 SNI 和 Host，桥按它选 server。出口规则只放行发布文件里写了的地址，替身从这条规则出去，不绕开。

## 限流

规格有 `pool.limiter`（`gateway-limiter.idp.test:9445`，超时 `1s`）。套件现编静态的 `gateway-limiter`（`CGO_ENABLED=0 go build -trimpath`，与 `make-bundle.sh` 一样），用套件自己的 CA 签它的证书（URI `spiffe://idp.test/ingress-pool/gateway-limiter`、DNS 名 `gateway-limiter.idp.test`），只认网关的身份，限额文件、封禁文件（`blocks.json`，0600）和改动记录放在套件自己的目录里、挂进容器的是目录（对它可写：管理接口写文件靠临时文件改名），运行中靠「写临时文件再改名」换文件（`set_limits`，与 README 里说给人的办法一样）。

**限额的选择和理由**（`pool.py` 的 `limits_document()`）：

| 规则 | 写成 | 管谁 | 为什么 |
|---|---|---|---|
| `base-caller` | `[backend, subject]`，3000 个 / 10 秒，容量 3000 | 所有请求 | 老的 35 个用例用同一个主体打两个后端，全程几百个请求；这个数高到碰不到。它也在场，所以对限流服务自己那一跳的耗时与真实配置同形 |
| `base-backend` | `[backend]`，6000 个 / 10 秒 | 所有请求 | 同上 |
| `lim-caller` | `[backend, subject]`，3 个 / 3 秒，容量 3（每秒补 1 个） | `match.tenant = lim-caller-t` | 按调用方的限额：三个之后第四个 429；补充的速度让「等一个窗口」是 3 秒 |
| `lim-total` | `[backend]`，6 个 / 60 秒 | `match.tenant = lim-total-t` | 每个后端的总量：几个主体合起来用光 6 个；每 10 秒才补一个，一个用例里可当作不补 |
| `lim-nocharge` | `[backend]`，4 个 / 60 秒 | `match.tenant = lim-nocharge-t` | 没有主体的请求若被扣了，会先烧掉这 4 个；以此证明没有扣 |
| `lim-reload` | `[backend, subject]`，起初 2 个 / 60 秒，热重读时换成 5 个 | `match.tenant = lim-reload-t` | 热重读 |

后四条只管专用租户，每个用例用自己的主体名和租户，所以限流用例是确定的，也不会碰到老用例。**规则是相加的**（命中的规则一起查、一起扣）：`match` 只能让专用的请求更严，所以套件的做法是「底很高，专用租户另加一条低的」。

## 用例

| 用例 | 检查什么 |
|---|---|
| IN-01 | `gateway-control publish` 退出码 0，结局是 `ACTIVE`。证据里留下那一行 |
| IN-02 | 两个后端各自：不带令牌是 401，两个替身都收到 0 次 |
| IN-03 | 两个后端各自：相符的 JWT，`GET` 登记路径是 200，正文是替身的，替身看到同一个路径。`direct` 的替身看到网关的客户端证书，Host 是规格里的 authority；`bridged` 的替身看到的是明文 HTTP，Host 是桥的 `host_header` |
| IN-04 | `direct`（`STRIP`）的替身记录里没有 `Authorization`。另送 `Cookie`、`X-Forwarded-For`、未登记的 `X-Not-Registered` 和不在它名单里的 `Idempotency-Key`，记下哪些到了替身。到达的只许是 `accept`、`content-type`、`traceparent`、Host 和两个身份头；名单之外的头到达就是一项不通过，不把名单放宽 |
| IN-05 | 两个后端登记路径上的 `HEAD`。替身看到的方法和路径 |
| IN-06 | 未登记的方法：`direct` 的 `POST`，`bridged` 的 `DELETE`。状态是 403、404 或 405，替身收到 0 次 |
| IN-07 | 深一段的 `/v1/shipments/123`，只在字符串上共用前缀的 `/v1/shipmentsX` 与 `/v1/itemsX`：403 或 404，替身收到 0 次 |
| IN-08 | 错受众、错签发者、过期、另一把密钥签名。每次都是 401，替身收到 0 次 |
| IN-09 | 调用方的 Host 不被看：另一个 Host 照样按前缀被送到 `direct` 的替身，替身看到的 Host 仍是规格里的 authority（原先是「另一个 Host 不被送出」，网关那一层的主机名绑定见 IN-33） |
| IN-10 | 两个替身的应答都带 `Location` 和 `Set-Cookie`。这两项都不到调用方 |
| IN-11 | 经 front 送两个 Host 头。nginx 答 400，正文是它自己的错误页。替身收到 0 次 |
| IN-12 | `docker compose stop` 再 `up -d`。place 和 confirm 都退出 0，两个后端各自再做一次 IN-03 |
| IN-13 | 钉住的名字恰好是 `stand-in.ingress.example:9443`、`backend-bridge.idp.test:9443`、`gateway-limiter.idp.test:9445` 和回读路由的回环地址。在网关的网络命名空间里新开连接：两个钉住的地址连得上；应用在自己网络上的地址、替身与桥的别的端口、`outsider`、指标端口被规则拒绝（`connect` 返回 113） |
| IN-14 | 网关、front、两个替身、桥、限流服务的日志和替身记录里没有 JWT，也没有私钥材料 |
| IN-15 | 标识符路径 `/v1/items/{id}`：200，替身看到同一个路径（含带查询串的） |
| IN-16 | 重叠的模板（`/v1/items/{id}`、`/v1/items/{id}/parts`）和模板旁的字面路径（`/v1/items/new`）：各由自己的路由处理，路由名取自网关的访问日志 |
| IN-17 | 登记了 `/v1/things/` 也登记了 `/v1/things`：各自只匹配自己。没有登记带斜杠的 `/v1/items/` 和 `/v1/shipments/` 不被送到后端 |
| IN-18 | `..`、`.`、编码的斜杠（大小写两种）、`%2e%2e`、`%2e`、`.%2e`、更深的路径、几种双斜杠、`%00`：400、403 或 404，替身收到 0 次。每一项的实际状态记在输出里 |
| IN-19 | 另一个后端受众的令牌，两个方向：401，替身收到 0 次 |
| IN-20 | 没有 `sub`、`sub` 为空、`sub` 以点开头的令牌，两个后端各自：403，替身收到 0 次 |
| IN-21 | `STRIP`：替身没有 `Authorization`。`PRESERVE`：替身的 `Authorization` 与调用方的逐字节相同（比较 SHA-256） |
| IN-22 | 替身的两个身份头等于令牌的 `sub` 与 `tenant_id`；调用方自己送的 `x-idp-verified-*`（几种大小写，同一个头送两次）一个也没到；没有 `tenant_id` 的令牌给 subject 头，不给 tenant 头，调用方送的 tenant 头也不到 |
| IN-23 | `forward_request_headers`：`idempotency-key` 到了列了它的 `bridged`，没有到 `direct` |
| IN-24 | 两个后端按前缀分开：只有一个后端登记的路径，放在另一个后端的前缀下、用另一个后端的有效令牌发，不被送出；放在自己的前缀下则被自己的替身收到 |
| IN-25 | 经 `PRESERVE` 后端的 `POST`（5 kB）和 `PUT`（10 kB），JSON 正文含非 ASCII：替身收到的正文与发出的逐字节相同，令牌也一起到 |
| IN-26 | 在池网络上的一次性容器里直连桥：不带客户端证书、用发布器的证书（同一个 CA，CN 不同）都被拒，替身收到 0 次。记下怎么被拒的 |
| IN-27 | 用网关的证书直连桥：按名字选 server，应用看到各自的 `host_header`；SNI 与 Host 是两个 server 的名字时的结果；不认识的名字 404；网关自己的请求（按源地址认）在桥的日志里 SNI 和 server 名都是 `bridged` 的那个名字 |
| IN-28 | 应用的名字在池网络上解析不了，它在自己网络上的地址从池网络连不上，桥只听自己的端口 |
| IN-29 | 应用容器停掉、另一个容器占了它的地址、再起它（地址变了）。桥没有重启，请求又被送到。记下状态序列和用了多久 |
| IN-30 | 前缀之后的路径逐字节到网关：读网关访问日志的 `http.path`（不带查询串，见 IN-49；带查询串的那几项，日志里是原文去掉 `?` 起的部分，查询串原样到没到由替身看到的路径核对）。`%41`、查询串前的路径、末尾斜杠，日志里都是调用方写的原文，能被路由匹配的 200 且替身看到同一个路径；`a%2Fb`、`..`、`%2e%2e`、`//`、`%252f` 日志里是原文的余下部分，答 IN-18 要求的状态，替身收到 0 次 |
| IN-31 | `/<keyA>/../<keyB>/<B 的路径>`：按原文的第一段归 A，网关日志里 Host 是 A 的 hostname、路径是 `/../<keyB>/…`；不论带 B 的令牌还是 A 的令牌都不被送出，替身收到 0 次。两个方向都做，记状态和日志里的路由与 Host |
| IN-32 | `/x/../<key>/…`、`//<key>/…`、`/./<key>/…`、没有末尾斜杠的 `/<key>`（带和不带查询串）、没有登记的 key、大写与混合大小写的 key、只在字符串上多出一截的 key、`/`：由 `front` 自己答 404（nginx 的错误页），网关访问日志里没有新的行，替身收到 0 次 |
| IN-33 | 调用方送一个后端的内部 hostname 当 Host、配另一个后端的前缀：按前缀送到前缀那个后端（替身看到那个后端的 authority 或 `host_header`，网关日志里的 Host 是 `front` 换的那个）；另一个后端自己的路径放在这个前缀下仍不被送出 |
| IN-34 | 绝对形式的请求行（`GET http://other.example/<key>/… HTTP/1.1`，以及写着 `direct` 的 hostname 的两种）：记状态、网关日志的 Host 与路径、替身记录。不许有请求到达 `direct` 的替身，网关日志里的 Host 不许是调用方在请求行里写的名字 |
| IN-35 | 套件的 JWKS 有三把密钥（令牌由其中一把签，IN-08 仍有一个不在 JWKS 里的密钥签的令牌被拒）。发布之后：`gateway-control reconcile` 报告池已确认（结局 `IN_SYNC`，退出码 0）；网关容器 `docker restart` 三次，每次重启都是一次新的加载，每次之后 reconcile 仍是 `IN_SYNC`；同一份快照再发布一次，结局 `ACTIVE`。记下每次加载后两条路由在 `/config_dump` 里列出的 kid 顺序（经回读口、发布器的证书读），以及整个运行里见过几种顺序；整个运行只见到一种顺序时用例照样按上面几项判定，并在备注里写明。它抓的是摘要对路由级 `jwtAuth` 的 keys 顺序敏感：2026-12-02 之前一份三把密钥的文件在第一次发布时就以 `RESTORED` 结束 |
| IN-36 | 按调用方的限额，两个后端各做一遍：一个主体连发五次，200、200、200、429、429；429 带 `Retry-After`（正整数）、头 `X-Idp-Reason: RATE_LIMITED` 和正文的 `reason_code`；被限的没有到替身；同一刻另一个主体是 200。限流服务的日志：三个 200 和两个 429，`refused_by` 是 `lim-caller`，后端是编进路由的那个 |
| IN-37 | 每个后端的总量：三个主体各两次用光 `bridged` 的 6 个；一个新主体在 `bridged` 上 429（`lim-total`），第一个主体再来也是 429，替身没有收到；同一个新主体在 `direct` 上是 200（那里自己的总量） |
| IN-38 | 补充：一个主体用光后第四次 429；等 3.3 秒（一个窗口）之后桶又满：200 ×3，然后 429 |
| IN-39 | 没有令牌、乱写的令牌、另一个后端受众的令牌（用的是同一个主体）：401，替身收到 0 次，限流服务**没有任何新的判定日志**（没被问）；之后这个主体的额度完整：200 ×3 再 429 |
| IN-40 | 令牌验得过但没有 `sub`：403，限流服务记了 8 行 403 `UNAUTHENTICATED`（没有主体），替身收到 0 次；之后同租户的有效主体仍得到完整的 4 个（`lim-nocharge` 没被扣） |
| IN-41 | 调用方自己送 `x-idp-backend`、`x-idp-route-id`、`x-idp-verified-subject`、`x-idp-verified-tenant`（几种大小写、同一个头两次），两个后端各做：限流服务的日志里是编进路由的后端和路由 id、令牌的主体和租户，没有调用方写的任何值，只有一次判定 |
| IN-42 | 访问日志里一个被服务的请求和一个被限流的请求，各一行：`subject_ref` 是令牌的 `sub`，`limit_decision_id` 等于限流服务日志里这个请求的决定 id；没有令牌的请求（401）这两项是空的 |
| IN-43 | 热重读：运行中用改名换掉限额文件，限流 2 个 → 5 个，限流服务记 `limits file loaded again`；换成一个坏文件（JSON 不完整）仍是上一份的 5 个，限流服务记 `limits file did not load; still using the last one that loaded`；换回原文件又是 2 个；限流服务和网关的容器没有重启（`StartedAt` 不变） |
| IN-44 | 出口规则钉住 `gateway-limiter.idp.test:9445`，地址就是限流服务的；在网关的网络命名空间里它的端口连得上，它的别的端口被规则拒绝（113） |
| IN-45 | 在池网络上的一次性容器里直连限流服务：不带客户端证书被拒（TLS 1.3 的 `certificate required`）；用发布器的证书（同一个 CA，别的身份）握手成功，限流服务答 401 并记下发布器的身份；用网关的证书是被服务的（没有主体头，403 `UNAUTHENTICATED`，没有扣）；三者都没有「放行」的判定 |
| IN-46 | `docker stop` 限流服务：带有效令牌的请求两个后端都是 503（记毫秒；约一秒是这一跳的超时），替身收到 0 次，没有令牌的仍是 401；`docker start` 之后记多久又是 200、地址变没变、钉住的地址是什么；若一直 503，就按文档做 `egress forget` 和看守的重启，把每一步记下来 |
| IN-47 | 限流服务换了地址：停下它，另一个容器占了它的旧地址，再起它（新地址）。钉住的还是旧地址，带有效令牌的请求一直 503，替身收到 0 次；`egress forget` 之后记还要不要停下 `front` 和网关再 `up -d`（看守的做法），以及多久恢复；钉住的地址变成新的 |
| IN-48 | 请求体上限按后端（`max_request_body`）：`direct`（1m）收 0.9 MiB，替身那边的长度与 SHA-256 与发出的相同，1.5 MiB 是 413（front 自己的页），替身收到 0 次；`bridged`（4m，经桥）收 3 MiB 原样，5 MiB 是 413。每个大小各发一次 `Content-Length` 的、一次分块的。上限看请求行原文的第一段：`/direct/../bridged/…` 带 2 MiB 用 `direct` 的 1m，是 413；`/bridged/../direct/…` 带 2 MiB 过了 front（`bridged` 的 4m），网关不认那个剩余路径，没有到替身；没登记的 key 带 5 MiB 是 404，不是 413 |
| IN-49 | 访问日志不带查询串：一个查询串里放着唯一标记（还有冒充令牌的 `access_token=<标记>.<标记>.<标记>`、`sign`、`phone`）的请求，200、401（没带令牌）、404（登记前缀下没登记的路径）和 429（同一个主体连发五个）各一行访问日志，每一行 `http.path` 是不带查询串的路径、状态对；替身仍看到带查询串的路径（那是应用的东西）。标记在网关日志里出现 0 次，在限流服务、front、桥的日志里也是 0 次。另外只记不判：一个带标记的 413 请求之后，front 的日志里标记出现几次（nginx 答 413 时在错误日志里写请求行） |
| IN-50 | 封禁在写应答返回之后的第一个请求就生效（ADR-0031 决策 5）。三种范围各做一遍：主体（两个后端都封）、租户（名下两个主体）、带后端的主体（只封 `bridged`）。每个被封的调用方有一个线程每 50 毫秒发一个请求，写应答返回的那一刻记下来：之前是 200，**开始时间晚于写应答的请求一个 200 也没有**，全是 403、`X-Idp-Reason: CALLER_BLOCKED`；另一个调用方（同一租户的另一个主体、另一个租户、同一个主体的另一个后端）整个过程都是 200。解封也一样：解封应答之后开始的请求都是 200 |
| IN-51 | 被封的请求不扣额度：封一个主体（专用租户，限额是 3 个/3 秒），连发 20 个：全是 403 `CALLER_BLOCKED`、带判定编号、没有 `Retry-After`、替身收到 0 次；限流服务记 20 行（403、`DENY`、`CALLER_BLOCKED`、`block_id`、没有 `refused_by`）；解封之后马上 200 ×3 再 429（20 个被拒的没有用掉额度） |
| IN-52 | 重启限流服务（`docker restart`）之后封禁还在：重启之后被封主体的第一个请求是 403，列表里同一个 id、理由、操作者；封禁文件是 0600 |
| IN-53 | 封禁文件读不成：运行中换成坏 JSON、换成别人可读的 0644 文件（内容合法），沿用上一份，被封的仍是 403，日志里有 `blocks file did not load; still using the last one that loaded`；启动时（坏 JSON、没有 `entries`、文件不在）限流服务不启动：容器退出、退出码不是 0、最后一行写着 blocks，这时有效令牌是 503（没有绕过的路）；换回好文件再起，服务恢复、封禁还在 |
| IN-54 | 别的身份调管理接口：网关的证书和发布器的证书（同一个 CA，别的身份）对每个读、写路径都是 401，没有证书握手失败；什么也没改（`changes.jsonl` 没有新行、封禁表与限额版本不变）；日志记下被拒的身份；控制台的证书调判定口（网关那一路）是 401；容器只发布了管理端口，绑 `127.0.0.1`，判定口没有发布 |
| IN-55 | 到期的表项失效：带 `expires_at`（3 秒后）的封禁，到期之前 403，到期之后 200（没有人解封），列表里仍在、标着 `expired`；`expires_at` 在过去的写请求是 400 |
| IN-56 | `upsert_rule`、`remove_rule` 不重启就生效：读口给出整张表（六条规则）、`version: suite-1`、`read_at`、`last_load_error` 为空、桶数；加一条规则（版本 `console-1`），写应答之后的请求就是新限额（200、200、429）；同 id 换数（`console-2`）、删（`console-3`）也是；文件里就是这个版本和原来的六条规则（0644，靠改名换入）；`changes.jsonl`（0600）每次写一行，有操作者、理由、前后（没有的是 null）、时间、`persisted`；限流服务与网关都没有重启 |
| IN-57 | 并发的 `upsert_rule` 带同一个 `expected_version`：两个并发是一个 200、一个 409，六个并发是一个 200、五个 409；409 写 `version_conflict` 和此刻的 `current_version`；表里只有赢家的规则，版本只前进一步 |
| IN-58 | 非法的拒绝，文件一个字节没变（内容、inode、修改时间都一样，也不是「写了同样的内容」）：数字越界、窗口超过一天、`burst` 超过 `max_requests`、不认识的维度、没有维度、`replaces` 指向不存在的规则、没有 `match` 的 `replaces`、维度不同的 `replaces`、取代自己、取代一条带 `match` 的规则（链）、删掉一条正被取代的共用规则（单条没错、整份不成立，422）都是 422，带 `invalid_rules` 与说明；规则里有不认识的字段、`match` 里写空串、没有理由、没有操作者、没有 `expected_version`、不是 JSON 是 400，文本类型是 415，过时的版本是 409（写出此刻的版本），删不存在的规则是 404；`changes.jsonl` 没有新行，目录里没有留下临时文件 |
| IN-59 | `replaces`：共用规则是每个（后端、主体）3 个，一个客户（租户）在 `bridged` 上用一条 `replaces` 它的规则得到 8 个（它名下每个主体各 8 个，429 是取代它的那条拒绝的）；同一个客户在 `direct` 上仍是 3 个（共用规则拒绝）；别的租户在两个后端都是 3 个；同一个主体名放在别的租户下仍是 3 个（取代跟着 `match`，不跟名字）；共用规则在被取代时删不掉（422）；先删取代它的再删共用的，表回到原来的六条 |
| IN-60 | `install.sh`：用本次编的二进制和仓库里的 `install/`、`compose/` 拼出装机包（不是 `make-bundle.sh`），在临时的 `ROOT` 上跑 `layout`：建好 `limiter/limits.json`、空的 0600 `blocks.json` 和 `grants.json`、限流服务的证书和操作员 CA 的公开证书 `pki/ops-ca.crt`（`site.env` 的 `OPS_CA_FILE`；池里不再有 `ops-console` 的证书和私钥），`.env` 有管理身份、端口、状态目录和 `GATEWAY_OPS_CA`；没变时再跑不碰生效的文件（inode 与时间不变）；`LIMITS_FILE` 变了、生效的文件没被控制台改过时照常换；`gateway-limiter check` 不过的 `LIMITS_FILE` 是退出码 2、什么也没换。然后在宿主机上用 `ROOT/limiter`、池的证书和 `mkpki.sh --ops-ca` 做的控制台证书起限流服务进程（`--admin-client-ca` 是操作员 CA），控制台的证书改一条规则（`console-1`）：`layout` 拒绝（退出码 3，提到 `console-1`、`limits-export`、`LAYOUT_FORCE_LIMITS=1`），生效的文件和 `LIMITS_FILE` 一个字节没动；`limits-export` 把生效的整份写回 `LIMITS_FILE`（保留它的 0640），再 `layout` 退出码 0、不碰生效的文件；第二次改过之后 `layout` 又拒绝，`LAYOUT_FORCE_LIMITS=1` 覆盖；没有 `LIMITS_FILE`、没有 `LIMITER_ADMIN_PORT`、规格没有 `pool.limiter` 都是退出码 2 并说明为什么 |
| IN-61 | `route_timeout` 超过 10 秒（ADR-0034 决定 1）：`bridged` 是 16 秒（front 等 17 秒、桥 22 秒）。应用睡 15.5 秒（比 front 以前写死的 10 秒和桥的 15 秒都久、比超时短）是 200，15.5 秒到；睡 30 秒，网关在 16 秒答自己的 `504`、正文 `request timeout`（不是 nginx 的页面），网关的访问行 `http.status` 是 504；`direct`（5 秒）睡 9 秒，5 秒的 `504`、记录有状态 |
| IN-62 | `response_location: PREFIX_PATH`（`direct`）：七种状态的路径形式得到 `/direct/<路径>`；五种合格的值（含根、查询串与片段与转义、4096 字节）；十七种被丢的形式（绝对地址含应用自己的名字、`//主机`、`/\主机`、相对写法、空值、空格、制表符、非 ASCII 两种、4097 字节……）状态不变、没有 `Location`；20000 字节 front 答 502；`0x01` 网关答 503；两个 `Location` 两种顺序；`Location` 里夹带 CR LF、`Set-Cookie` 和别的头 |
| IN-63 | 没选的 `bridged`（`STRIP`）：七种形式、两个头、3000 字节，调用方都没有 `Location`，状态不变 |
| IN-64 | `Set-Cookie` 在两个后端上、各种状态下（一个、三个，与 `Location` 同在）都到不了调用方 |
| IN-65 | 桥的第三个后端 `later`，它的应用在套件开始时不存在（名字解析不了）：桥照常起来、另一个后端照常答 200，`later` 答 502 或 503，日志里没有 `host not found in upstream`；之后起一个名字是 `later-app` 的应用容器，桥不重启、30 秒内经桥得到它的 200（`upstream` 里 `server … resolve`，ADR-0035） |
| IN-66 | `docker stop` 限流服务的容器（停止信号是 nginx 镜像里设的 SIGQUIT）：它以 0 退出，日志里说停下了、没有 goroutine 堆栈；再起来池照常服务 |
| IN-67 | 经桥有一个要 9 秒的请求在途时 `docker stop` 桥的容器：调用方得到 200，桥以 0 退出；再起来池照常服务（桥的停止时限见 `mkbridge.py`） |
| IN-68 | 规格写了 `caller_errors: "JSON"`（ADR-0038）：没有令牌、乱写的令牌、过期的、别的后端的受众、没有 `sub`、没登记的路径和方法，各是自己的 `error.code`；应答的 `Content-Type` 是 `application/json`，`WWW-Authenticate` 照规矩写；正文、`X-Request-Id` 和网关日志里是同一个编号，不是调用方自己送的那个。`HEAD` 没有正文。429 的正文里限流服务以前的三项还在 |
| IN-69 | 应用自己答的 400、401、403、404、429、500、503、504（`text/plain`，长得像网关写的）：正文一个字节不变，不加 `WWW-Authenticate`，网关做的记号到不了调用方，编号到得了 |
| IN-70 | 放行的请求：编号还给调用方，也在网关日志里；正文不动；没列名的 `X-Request-Id` 不送给应用 |
| IN-71 | 接口权限（ADR-0045）：没有表项的照常；表项里只有同一条路由的 `POST` 时，它的 20 个 `GET` 全是 403 `ROUTE_NOT_ALLOWED`、替身收到 0 次、不扣额度，同一个租户的别的调用方照常；加上 `GET` 之后下一个请求就过；旧版本的写是 409；去掉之后表是空的，文件 0600。2026-12-25 在开发机上跑过，整套 71/71 cases, 564/564 checks, wall 283.1s |
| IN-72 | 不保存正文的路径（ADR-0046）：`POST /direct/v1/uploads` 的正文一个字节不少地到了应用，网关日志里有两边的大小和 `body_rule="unrecorded"`，正文里放的标记一次也没有；对照是 `bridged` 的 `POST`，同样的找法找得到。换写法的路径（`%75`、`//`、结尾斜杠）匹配不上路由，日志里也没有 |

## 对照

对照改的是这一次编译出来的文件，或者桥与 `front` 生成出来的配置，或者替身出示的证书。不改 `compose.yml`、编译器、`mkbridge.py` 和 `mkfront.py`。

| `--control` | 改了什么 | 应当不通过的用例 |
|---|---|---|
| `no-readback-route` | 去掉回读路由再发布 | IN-01。发布器读不到 `/config_dump`，确认不了（front 起不来，别的用例跟着不通过） |
| `backend-untrusted-ca` | `direct` 的替身出示另一套 CA 的证书 | IN-03 的 `direct` 部分：网关拒绝替身，503，替身收到 0 次（`bridged` 不受影响） |
| `loose-segment-class` | 正则里首字符的字符类允许点 | IN-18 的 `..` 与 `.` |
| `shared-audience` | 每条路由的 `jwtAuth` 同时认两个受众 | IN-19（IN-39 的「另一个后端受众的令牌」也跟着不通过） |
| `no-subject-rule` | 去掉每条业务路由的授权规则，**和**限流那一跳（`extAuthz`）。限流服务自己也拒绝没有（合格的）主体的请求（403 `UNAUTHENTICATED`），只去掉授权规则时这一道看不出来：这样试过一次，47/47 个用例全过。所以这个对照把两道都拿掉，没有限流那一跳时主体规则是唯一的一道 | IN-20（六项全不通过：三种坏主体在两个后端都成了 200），以及因为没有限流那一跳而不通过的那几个 |
| `bridge-no-client-check` | 桥的配置去掉 CN 核对 | IN-26 的发布器证书那一项：200，替身收到请求 |
| `no-limiter-hop` | 编出来的业务路由去掉 `extAuthz`（限流那一跳），再发布 | 限流用例：IN-36 到 IN-44（请求不受限、限流服务一行判定也没有记、访问日志没有决定 id）、IN-46、IN-47（停掉限流服务请求照样 200），以及 IN-13（出口规则没有钉它，因为配置里不再有它）。IN-45（直连限流服务）不受影响 |
| `limiter-fail-open` | 每条业务路由的 `failureMode` 由 `denyWithStatus: 503` 换成 `allow`（锁定的二进制用 `--validate-only` 接受的另一个值；它列出的是 `allow`、`deny`、`denyWithStatus`）：问不到限流服务，请求照样过去 | IN-46 的「503，替身没有收到」一项和 IN-47 的「钉着旧地址时 503」一项（请求被放行） |
| `front-default-body` | 生成的 `front` 去掉每个后端自己的 `client_max_body_size`，回到 nginx 的默认 1m（「上限没人选过」的原状） | IN-48 里三项：`bridged` 收 3 MiB 的两项（413），和 `/bridged/../direct/…` 带 2 MiB 那一项（默认 1m 把它拦在 front，网关的 404 看不到） |
| `bridge-default-body` | 生成的桥配置去掉每个 server 里的 `client_max_body_size 64m;`，回到 nginx 的默认 1m（桥压低 front 放行的上限） | IN-48 里 `bridged` 收 3 MiB 的两项（413，由桥答，不是 front 的页，替身收到 0 次） |
| `log-full-query` | 编出来的访问日志去掉 `remove: [http.path]` 和 `add` 里的 `http.path`，回到网关内置的、带完整查询串的字段 | IN-30 里带查询串的两项和 IN-49（标记在网关日志里出现，访问日志行的 `http.path` 带查询串） |
| `front-normalising` | 生成的 `front` 换成 `rewrite … break` 加不带 URI 的 `proxy_pass`、每个后端一个 `location /<key>/`（ADR-0027 否掉的那种去前缀写法）。只改本次运行生成的文件 | IN-30：编码的斜杠、`..`、`//` 到网关时已被 nginx 规范化，日志里的 `http.path` 不是原文 |
| `no-block-check` | 把限流服务里查封禁表的那一步拿掉（在 `WORK` 里的一份源码拷贝里，把 `Decide` 里那个条件改成永远不成立，再编；仓库里的文件不动） | 封禁用例：IN-50（三种范围各有 403 的检查）、IN-51（被封的请求是 200）、IN-52（重启之后）、IN-53（运行中沿用上一份）、IN-55（到期之前的 403）。别的用例不受影响 |
| `no-version-check` | 把管理接口里 `expected_version` 的比较拿掉（同样是源码拷贝里改一行） | IN-57（并发的 upsert 都是 200）、IN-58（过时的版本不再是 409，另一条被拒的写成了），以及 IN-56 之后表里多出的规则造成的后续检查 |
| `front-fixed-wait` | 生成的 `front` 去掉各后端自己的等待时间，回到写死的 10 秒 | IN-61 里 `bridged` 的 6 项（15.5 秒的 200 变成 front 的 504，30 秒的 504 在 10 秒、是 nginx 的页面、网关的记录没有状态） |
| `bridge-fixed-wait` | 生成的桥回到写死的 15 秒 | IN-61 里 5 项（15.5 秒的请求被桥在 15 秒答 504） |
| `bridge-short-grace` | 生成的桥叠加文件的 `stop_grace_period` 回到写死的 5 秒 | IN-67（在途的请求得不到 200，桥被杀掉、退出码不是 0） |
| `location-raw` | front 不挡也不校验 `Location`（去掉 `proxy_hide_header` 和 `add_header`） | IN-10、IN-62（绝对地址、`//主机` 原样到调用方，合格的路径也没有前缀） |
| `location-unchecked` | front 加前缀，但校验的正则换成什么都收 | IN-10、IN-62（绝对地址变成 `/direct` 加地址，相对写法、控制字符、非 ASCII 都被「修」成了东西） |
| `gateway-keeps-location` | 网关的移除名单只剩 `set-cookie`（所有后端） | IN-10、IN-63（没选的后端把应用的 `Location` 送出去） |
| `gateway-keeps-cookie` | 网关的移除名单只剩 `location` | IN-10、IN-62、IN-64（`Set-Cookie` 到了调用方） |
| `app-unmarked` | 网关不在应用的应答上做记号 | IN-69（应用自己写的错误被当成网关的，换掉了） |

## 结果（2026-12-02，未提交的工作树）

跑的是未提交的工作树（P1-b 的编译器改动、`hostname` 改名、桥、`mkfront.py`、本套件都还没有提交）。提交之后要从干净的工作区重跑，证据单独提交；`evidence/pool-standin.json` 是旧规格形状的，这一轮没有新的证据文件。这不是验收。

- 完整运行两次，每次 34/34 个用例、229/229 项检查，墙钟约 37 秒，之后没有剩下容器、网络和端口。
- 同日加 IN-35 和三把密钥的 JWKS、改了摘要（`internal/gatewayconfig/domain/digest.go` 的 `sortJWKSKeys` 也排路由级的 keys）之后，完整运行三次，每次 35/35 个用例、240/240 项检查，墙钟约 38 秒。IN-35：每次加载后各路由列出的顺序都不同（同一次加载里两条路由不同，重启之间也不同；一次运行里六种排列都见到过），reconcile 与再发布都通过，再发布的结局是 `ACTIVE`，reconcile 的结局是 `IN_SYNC`。把摘要的修改撤掉（在仓库的一份副本里，只撤 `digest.go`）再跑一次：第一次发布就是 `RESTORED`（IN-01 不通过），IN-35 的再发布也是 `RESTORED`、`/config_dump` 里没有业务路由，6/35 个用例通过。
- IN-29：重启后应用的地址变了，桥没有重启；第一个请求撞上旧地址答 504（5.0 秒），8.0 秒时又是 200。桥的 `resolver 127.0.0.11 valid=5s` 起了作用，窗口是几秒，不是零。（这是 ADR-0035 之前的数；之后桥用 `upstream` 里的 `server … resolve`，同一个解析器和有效期，见下面 ADR-0035 一节。）
- IN-26：不带证书是 400，发布器的证书是 403。IN-27：SNI 与 Host 是两个 server 的名字时，nginx 答 421。
- IN-30：前缀之后的路径在网关访问日志里逐字节是调用方写的原文：`%41` 是 `/v1/items/%41`，查询串里的 `%20`、`%2F`、`../..` 原样，末尾斜杠原样；`a%2Fb`、`..`、`%2e%2e`、`//`、`%252f` 都是 404（`route not found`，`http.path` 是原文），与 IN-18 一致。
- IN-31：`/direct/../bridged/v1/only-bridged` 在网关日志里是 Host `direct.ingress.example`、路径 `/../bridged/v1/only-bridged`、没有路由、404；`/bridged/../direct/…` 对称。带哪个令牌都一样，替身收到 0 次。
- IN-34：绝对形式的请求行，nginx 的 `$request_uri` 取的是 URI 里的路径部分：`GET http://other.example/bridged/v1/items` 与 `GET http://direct.ingress.example/bridged/v1/items` 都按前缀 `bridged` 被送到 `bridged` 的替身（网关日志的 Host 是 `bridged.ingress.example`，路径 `/v1/items`），请求行里写的主机名没有被用；`GET http://direct.ingress.example/v1/shipments`（没有前缀）是 `front` 自己的 404，网关没有日志行。
- 对照各跑一次，上表里写的用例不通过：`no-readback-route` 的 IN-01 与随之而来的一连串（4/34 个用例通过，只有 IN-14、IN-26、IN-28 与 IN-34 通过，墙钟约 300 秒）；`backend-untrusted-ca` 是 IN-03、04、05、09、10、12、21、22、23、24、33 里涉及 `direct` 的检查（23/34）；`loose-segment-class` 是 IN-18 与 IN-30 的 `..` 一项（32/34）；`shared-audience` 是 IN-19（33/34）；`no-subject-rule` 是 IN-20（33/34）；`bridge-no-client-check` 是 IN-26 的发布器证书那一项（33/34）。
- `front-normalising`（29/34）：IN-30 里 `%41`（到网关成了 `/v1/items/A`，200）、`a%2Fb`、`..`、`%2e%2e`、`//`（`/v1/items//1` 成了 `/v1/items/1`，200）到网关时日志里的 `http.path` 不是原文；另外 IN-17（`/v1/things//` 被并成 `/v1/things/`）、IN-18（两项 `//` 和一项 `%2f`）、IN-31（`/direct/../bridged/v1/only-bridged` 被折成 `/bridged/…`，网关日志里是 `bridged` 的 Host 和路由，带 `bridged` 的令牌 200、替身收到；带 `direct` 的令牌 401）、IN-32（`/x/../key/…`、`//key/…`、`/./key/…` 被折进 `/key/` 而被送出；没有末尾斜杠的 `/key` 不是 front 自己的 404 页）也不通过。

- **限流（同日，未提交的工作树，不是验收）。** 完整运行三次（第三次在对照的最后一处改动之后），每次 47/47 个用例、298/298 项检查，墙钟 90.2、87.7、82.8 秒，之后没有剩下容器、网络和端口（老的 35 个用例一个没动，只有 IN-13 的钉住集合多了限流服务那一个名字、IN-14 多查了限流服务的日志）。IN-36 到 IN-47 记下的东西：429 的 `Retry-After` 在按调用方的限额上是 1（每秒补一个），在每个后端的总量上是 10；限流服务的日志里每个判定一行（状态、原因、`refused_by`、后端、路由 id、主体、租户），没有令牌；访问日志行里的 `limit_decision_id` 与限流服务那一行的决定 id 一致，被限流的请求也是；IN-45：不带客户端证书是 TLS 1.3 的 `certificate required`，发布器的证书握手成功、限流服务答 401 并记下发布器的身份，网关的证书被服务（没有主体头，403，没有扣）。IN-46：`docker stop` 之后带有效令牌的请求两个后端都是 503，各约 1003 毫秒（这一跳的超时是 1 秒），替身收到 0 次，没有令牌的仍是 401；`docker start` 之后约 1.1 秒又是 200，地址没变，钉住的地址没变（两次运行都是）。IN-47：另一个容器占了它的旧地址、它换了新地址之后，请求一直 503（钉住的还是旧地址）；只做 `egress forget`，20 秒之后仍是 503；再停下 `front` 和网关、`up -d`（看守的做法）之后又是 200，从 `forget` 算起约 23 秒（两次运行 23.3、23.2 秒），钉住的地址变成新的。这是 `--tend-pinned gateway-limiter` 存在的理由。
- 对照各跑一次（限流之后的 47 个用例）：`no-readback-route` 5/47（IN-14、26、28、34、45 通过，墙钟约 556 秒）；`backend-untrusted-ca` 31/47（IN-03、04、05、09、10、12、21、22、23、24、33、35、36、37、41、46，都涉及 `direct`）；`loose-segment-class` 45/47（IN-18、IN-30）；`shared-audience` 45/47（IN-19、IN-39）；`no-subject-rule` 34/47（IN-20 六项全不通过，另有因为没有限流那一跳而不通过的 IN-13、36 到 44、46、47）；`bridge-no-client-check` 46/47（IN-26）；`front-normalising` 42/47（IN-17、18、30、31、32）；`no-limiter-hop` 35/47（IN-13、36 到 44、46、47）；`limiter-fail-open` 45/47（IN-46、IN-47）。上面没有提到的用例，每个对照下都通过。

- **请求体上限与日志里的查询串（2026-12-03，未提交的工作树，不是验收）。** 规格多了每个后端的必填 `max_request_body`，front 多了每个后端一个内部 location，桥的每个 server 写 `client_max_body_size 64m;`（不压低 front 放行的值），入口的访问日志去掉内置的 `http.path` 换成 `request.path`。完整运行三次，每次 49/49 个用例、320/320 项检查，墙钟 86.9、89.0、86.8 秒，之后没有剩下容器、网络和端口（改了 IN-49 里只记不判的那一项之后又跑一次，同样 49/49、320/320）。IN-30 只改了一处：带查询串的两项，日志里的 `http.path` 现在是去掉查询串的路径（查询串到没到后端仍由替身看到的路径核对）；`route_of` 改按解析后的字段比，因为日志里这个字段现在带引号。别的用例原样通过；`standin.py` 多记整个请求体的长度与 SHA-256，`body_b64` 只留前 64 KiB。
  - IN-48 记下：front 的 413 在 `Content-Length` 和分块两种写法下都在上限之内放行、之外拒绝，`bridged`（经桥）的 3 MiB 与 `direct` 的 0.9 MiB 到替身时长度与 SHA-256 相同；`/bridged/../direct/…` 带 2 MiB 过了 front，答 502（网关不匹配那个路径、不读请求体就答了，front 还在送请求体时上游已经关了连接），替身没有收到。
  - IN-49 记下：200、401、404、429 的访问日志行 `http.path` 都不带查询串，标记在网关、限流服务、front、桥的日志里 0 次；另记的那一项：一个 1.5 MiB 的 413 请求带着标记，之后 front 的日志里标记出现 1 次（nginx 答 413 时把请求行写进错误日志）。这一处没有改，也不在「网关日志」之内。
  - 对照各跑一次：`bridge-default-body` 48/49（IN-48 的 2 项：`bridged` 的 3 MiB，桥答 413）；`front-default-body` 48/49（IN-48 的 3 项）；`log-full-query` 47/49（IN-30 的 2 项，IN-49 的 5 项）；`bridge-no-client-check` 48/49（IN-26 的发布器证书那一项）；`front-normalising` 43/49（IN-17、18、30、31、32，另有 IN-48：没有按后端的上限，`bridged` 的 3 MiB 被默认的 1m 拒绝）。更早在 `direct` 4m、`bridged` 1m 的取值下跑过的 `no-limiter-hop` 是 36/49（原来的 IN-13、36 到 44、46、47，另有 IN-49 里没有限流就没有 429 的那两项），这一轮没有重跑。
  - 另一个范围：用锁定的 1.7.0 在回环上量的（不在套件里，一次性的程序，不是验收）：网关不限请求体也不缓冲（1、5、20、64 MiB、256 MiB 的 `Content-Length` 和分块都原样到后端，内存不涨），`accessLog.remove` 能去掉内置字段，`request.path` 是请求行里的路径原文、不含查询串；`debug` 和 `trace` 级别下网关自己把完整的 URI 写进日志（`request before normalization: Request { ... uri: ... }`），这一条配置去不掉。

- **封禁与限额的管理接口（2026-12-03，未提交的工作树，不是验收）。** ADR-0031 工作包 1、2。限流服务多了封禁表（`blocks.json`）、第二个监听（管理接口，只认 `spiffe://idp.xyz/ops-console`）、`changes.jsonl`、`gateway-limiter check`、规则的 `replaces`；`install.sh` 多了 `layout` 的拒绝规矩和 `limits-export`。套件多了 IN-50 到 IN-60 和两个对照。完整运行三次，每次 60/60 个用例、426/426 项检查，墙钟 177.0、172.7、168.7 秒，之后没有剩下容器、网络和端口（第一次运行时 IN-50 里「写应答之前几毫秒开始的请求」被算进了「封禁之前」，那一项判得不对，改成只比较明显在写应答之前与之后开始的请求；改完之后三次都是全过）。IN-50 记下：三种范围各发 18 个左右开始于写应答之后的请求，全是 403 `CALLER_BLOCKED`，没有一个 200。
  - 对照各跑一次（每个在 60 个用例里）：`no-block-check` 55/60：IN-50、51、52、53、55 不通过（正是封禁的用例），别的都过；`no-version-check` 57/60：IN-57（并发的 upsert 全是 200）、IN-58（过时的版本不再是 409，写进了不该写的）、IN-59（IN-58 留下的规则让后面的计数不对，是连带的）不通过；原来的十二个对照：`no-readback-route` 9/60（1016 秒），`backend-untrusted-ca` 41/60，`loose-segment-class` 58/60（IN-18、30），`shared-audience` 58/60（IN-19、39），`no-subject-rule` 39/60，`bridge-no-client-check` 59/60（IN-26），`front-normalising` 54/60（IN-17、18、30、31、32、48），`no-limiter-hop` 40/60，`limiter-fail-open` 50/60，`front-default-body` 59/60（IN-48），`log-full-query` 58/60（IN-30、49），`bridge-default-body` 59/60（IN-48）。原来那些对照各自该不通过的老用例，仍是原来列的那几个；多出来的不通过都是新用例，原因在对照改的东西里：`backend-untrusted-ca` 里 `direct` 不通，IN-50 与 IN-59 里用到 `direct` 的检查跟着不通过；`no-subject-rule`、`no-limiter-hop` 去掉了限流那一跳，封禁与限额用例没有东西可测；`limiter-fail-open` 里 IN-47 之后网关一直钉着限流服务的旧地址（失败即放行，所以没有 503，套件也就没有去做恢复的步骤），IN-49 以及之后的封禁、限额用例问不到限流服务，跟着不通过。
  - IN-60 用本次编的二进制在宿主机上起限流服务进程，证书是 `install.sh layout`（`mkpki.sh --ingress --limiter`）做出来的：控制台那张证书（操作员 CA 签的）调管理接口改一条规则成功，说明 `ops-console` 的身份与限流服务的 `--admin-identity` 对得上。
- **工作包 8（2026-12-03，未提交的工作树，不是验收）。** 套件的控制台证书改由第二张 CA（运维控制台客户端 CA）签，管理口用 `gateway-limiter-ops.yml` 只信它：IN-54 现在是操作员 CA 签的别的身份 401、池的 CA 签的任何证书（网关的、发布器的、写着控制台身份的）在握手被拒、操作员 CA 的证书上不了判定那一路；IN-56 多了 `GET /v1/ops/changes` 的检查（新的在前、原样、limit 校验、文件仍 0600）。完整运行一次 60/60 个用例、431/431 项检查，170.0 秒。

## 不覆盖

这不是验收。没有真实应用，没有真实签发者，没有压测。`front` 在路径里，宿主机的 nginx 不在。限流：不压测（所有的数都是小数字，只证明行为，不证明容量；限流服务多出这一跳的耗时没有量）；只有一个限流服务实例，桶在进程里（重启或换文件之后是满的），没有多个实例共享额度；后面没有真的应用，限额的数字是套件自己的，不是仓库所有者选的起始值（那一份在 `deploy/install/limits.example.json`，只由安装脚本的演练用过）；限流服务停掉之后恢复只在这一个套件的环境里量过（看守本身不在套件里，套件手工做了看守会做的两步）。`Location` 和 `Set-Cookie` 仍是一律去掉，没有按后端配置。桥只核对证书的 CN，不核对 SAN 里的 URI。应用原有的入口一处没动，也没有测它。宿主机上 `front` 前面的那个 nginx（公网名字、证书、它自己对路径的处理）不在套件里：套件里调用方直接打 `front`，Host 是我们自己定的一个名字。入口池不在 `compose.yml` 里。主机名不是产品常量。不跑黑盒套件、compose 套件、万邦套件或顺丰套件。不把任何正式门禁或验收用例标成已跑。JWKS 只有三把密钥、一个签发者，没有测密钥轮换（密钥集合在两次发布之间变化）。IN-35 里重启的是网关容器，不是整个池；整池的 `stop`/`up -d` 见 IN-12（那里 JWKS 同样是三把）。
