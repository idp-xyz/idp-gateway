# 入口：编译结果在单机池上，两个应用后端

这不是验收通过。设计是 [ADR-0027](../../../docs/adr/ADR-0027.md)（Proposed）；2026-11-23 的单后端测量记在 [ADR-0016](../../../docs/adr/ADR-0016.md) V1.3，那份证据（`evidence/pool-standin.json`）是旧规格形状的，下面 2026-12-02 的结果还没有新的证据文件。

`pool.py` 用 `gateway-control compile` 编一份入口规格，再用 `gateway-control publish` 发到 `deploy/compose/compose.yml`。那份 compose 文件不改。池里有两个应用后端：

- `direct`：`caller_token: STRIP`，替身是要网关客户端证书的 TLS 服务（`standin.py`），自己的证书。
- `bridged`：`caller_token: PRESERVE`，`forward_request_headers: ["idempotency-key"]`，替身是明文 HTTP（`standin.py --plain`），在套件自己建的一个 docker 网络里（`idp-gateway-ingress-test-app`，代表应用的网络），不在池的默认网络上。只有 `backend-bridge` 够得着它：桥由 [`deploy/install/install/mkbridge.py`](../../../deploy/install/install/mkbridge.py) 生成，叠加文件和 nginx 配置都在本次运行的临时目录里。桥的服务端证书由套件自己的 CA 签（套件已有签发的办法，CA 在内存里，不走 `mkpki.sh --server-leaf`），带桥的每个 `server_name` 作 DNS 名。桥有 `host_header`，应用看到的 Host 就是它。

调用方只打 `front`，不打网关自己的业务端口。没有 `gateway-authz`，没有 ExtAuthZ，没有承运商凭证。`pool.yml` 最后一个叠加，只多出替身和一个 `outsider`；它还把桥的 nginx.conf 那个卷换成运行目录里的文件（生成的叠加文件里写的是 `./backend-bridge.nginx.conf`，在这里会落到 `deploy/compose/`）。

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
```

要 docker、`/usr/local/go/bin/go`、锁定的 agentgateway 1.7.0 二进制，以及仓库的 `.venv`（PyJWT、cryptography、PyYAML）。`--evidence` 把这一次运行记到 `evidence/pool-standin.json`，与万邦、顺丰的池套件同一个做法：先提交代码，从干净的工作区跑，证据单独提交，文件里的 `commit` 指向被测的那份代码。它不能和 `--control` 一起用：对照不是这份配置的证据。

本机端口只占 `27651`（front）、`27652`（回读口）、`27653`（发布器的临时容器）。`27654` 留着不用。都绑 `127.0.0.1`。和黑盒、compose、万邦、顺丰的池不能同时跑。

compose 项目名是 `idp-gateway-ingress-test`。结束时不论成败都 `docker compose down -v`，再删自己的容器、两个网络（池的和应用的）和临时目录。证书、密钥和令牌每次现做，不进仓库，也不进证据文件。替身记录里的 `Authorization` 只留 SHA-256，所以 `PRESERVE` 后端的记录里没有令牌，逐字节的比较靠哈希。

规格里的主机名、签发者、受众是 `.example` 或 `.test`。`listen_port` 是 8081，`readback_port` 是 8443，这是 `compose.yml` 和 `front.nginx.conf` 用的端口。`direct` 的上游名字是 `stand-in.ingress.example`，在 compose 网络上是替身的别名。`bridged` 的 `upstream_host` 是 `backend-bridge.idp.test:9443`，那是桥服务在池网络上的别名（编译器只收带点的名字，服务名 `backend-bridge` 写不进规格，见 `mkbridge.py` 的 `gateway_name`）；`upstream_sni` 是桥的 `server_name`。网关把这个名字同时用作 SNI 和 Host，桥按它选 server。出口规则只放行发布文件里写了的地址，替身从这条规则出去，不绕开。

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
| IN-09 | 另一个 Host。状态是 403 或 404，替身收到 0 次 |
| IN-10 | 两个替身的应答都带 `Location` 和 `Set-Cookie`。这两项都不到调用方 |
| IN-11 | 经 front 送两个 Host 头。nginx 答 400，正文是它自己的错误页。替身收到 0 次 |
| IN-12 | `docker compose stop` 再 `up -d`。place 和 confirm 都退出 0，两个后端各自再做一次 IN-03 |
| IN-13 | 钉住的名字恰好是 `stand-in.ingress.example:9443`、`backend-bridge.idp.test:9443` 和回读路由的回环地址。在网关的网络命名空间里新开连接：两个钉住的地址连得上；应用在自己网络上的地址、替身与桥的别的端口、`outsider`、指标端口被规则拒绝（`connect` 返回 113） |
| IN-14 | 网关、front、两个替身、桥的日志和替身记录里没有 JWT，也没有私钥材料 |
| IN-15 | 标识符路径 `/v1/items/{id}`：200，替身看到同一个路径（含带查询串的） |
| IN-16 | 重叠的模板（`/v1/items/{id}`、`/v1/items/{id}/parts`）和模板旁的字面路径（`/v1/items/new`）：各由自己的路由处理，路由名取自网关的访问日志 |
| IN-17 | 登记了 `/v1/things/` 也登记了 `/v1/things`：各自只匹配自己。没有登记带斜杠的 `/v1/items/` 和 `/v1/shipments/` 不被送到后端 |
| IN-18 | `..`、`.`、编码的斜杠（大小写两种）、`%2e%2e`、`%2e`、`.%2e`、更深的路径、几种双斜杠、`%00`：400、403 或 404，替身收到 0 次。每一项的实际状态记在输出里 |
| IN-19 | 另一个后端受众的令牌，两个方向：401，替身收到 0 次 |
| IN-20 | 没有 `sub`、`sub` 为空、`sub` 以点开头的令牌，两个后端各自：403，替身收到 0 次 |
| IN-21 | `STRIP`：替身没有 `Authorization`。`PRESERVE`：替身的 `Authorization` 与调用方的逐字节相同（比较 SHA-256） |
| IN-22 | 替身的两个身份头等于令牌的 `sub` 与 `tenant_id`；调用方自己送的 `x-idp-verified-*`（几种大小写，同一个头送两次）一个也没到；没有 `tenant_id` 的令牌给 subject 头，不给 tenant 头，调用方送的 tenant 头也不到 |
| IN-23 | `forward_request_headers`：`idempotency-key` 到了列了它的 `bridged`，没有到 `direct` |
| IN-24 | 两个后端按主机名分开：只有一个后端登记的路径，用另一个后端的 Host 和那个后端的有效令牌发，不被送出；用自己的 Host 则被自己的替身收到 |
| IN-25 | 经 `PRESERVE` 后端的 `POST`（5 kB）和 `PUT`（10 kB），JSON 正文含非 ASCII：替身收到的正文与发出的逐字节相同，令牌也一起到 |
| IN-26 | 在池网络上的一次性容器里直连桥：不带客户端证书、用发布器的证书（同一个 CA，CN 不同）都被拒，替身收到 0 次。记下怎么被拒的 |
| IN-27 | 用网关的证书直连桥：按名字选 server，应用看到各自的 `host_header`；SNI 与 Host 是两个 server 的名字时的结果；不认识的名字 404；网关自己的请求（按源地址认）在桥的日志里 SNI 和 server 名都是 `bridged` 的那个名字 |
| IN-28 | 应用的名字在池网络上解析不了，它在自己网络上的地址从池网络连不上，桥只听自己的端口 |
| IN-29 | 应用容器停掉、另一个容器占了它的地址、再起它（地址变了）。桥没有重启，请求又被送到。记下状态序列和用了多久 |

## 对照

对照改的是这一次编译出来的文件，或者桥生成出来的配置，或者替身出示的证书。不改 `compose.yml`、编译器和 `mkbridge.py`。

| `--control` | 改了什么 | 应当不通过的用例 |
|---|---|---|
| `no-readback-route` | 去掉回读路由再发布 | IN-01。发布器读不到 `/config_dump`，确认不了（front 起不来，别的用例跟着不通过） |
| `backend-untrusted-ca` | `direct` 的替身出示另一套 CA 的证书 | IN-03 的 `direct` 部分：网关拒绝替身，503，替身收到 0 次（`bridged` 不受影响） |
| `loose-segment-class` | 正则里首字符的字符类允许点 | IN-18 的 `..` 与 `.` |
| `shared-audience` | 每条路由的 `jwtAuth` 同时认两个受众 | IN-19 |
| `no-subject-rule` | 去掉每条业务路由的授权规则 | IN-20 |
| `bridge-no-client-check` | 桥的配置去掉 CN 核对 | IN-26 的发布器证书那一项：200，替身收到请求 |

## 结果（2026-12-02，未提交的工作树）

跑的是未提交的工作树（P1-b 的编译器改动、桥、本套件都还没有提交）。提交之后要从干净的工作区重跑，证据单独提交。

- 完整运行两次，每次 29/29 个用例、165/165 项检查，墙钟约 30 秒，之后没有剩下容器、网络和端口。
- IN-29：重启后应用的地址变了（`192.168.48.2` 到 `192.168.48.4`），桥没有重启。重启前先经桥打一个请求，让桥里的解析结果是新鲜的。随后第一个请求撞上旧地址，答 504，大约 5 秒时；0.5 到 3 秒之后又是 200，从停掉应用起算 5.6 秒与 8.1 秒各一次。桥的 `resolver 127.0.0.11 valid=5s` 起了作用，窗口是几秒，不是零。
- IN-26：不带证书是 400，发布器的证书是 403，TLS 1.3。IN-27：SNI 与 Host 是两个 server 的名字时，nginx 答 421。
- IN-18：`..`、`.` 与编码形式都是 404（网关路由没有匹配），`%00` 是 400；`loose-segment-class` 对照下 `..` 与 `.` 是 200，替身看到 `/v1/items/..`。
- 对照各跑一次，上表里写的用例不通过：`no-readback-route` 是 IN-01，另有一连串用例随 front 起不来而不通过，只有 IN-14、IN-26、IN-28 通过；`backend-untrusted-ca` 的 IN-03 `direct` 是 503，另外 IN-04、IN-05、IN-10、IN-12、IN-21 至 IN-24 里涉及 `direct` 的检查跟着不通过；其余四个对照各只有一个用例不通过：IN-18（12/14）、IN-19（0/2）、IN-20（0/6）、IN-26（1/3）。

## 不覆盖

这不是验收。没有真实应用，没有真实签发者，没有压测。`front` 在路径里，宿主机的 nginx 不在。没有限流。`Location` 和 `Set-Cookie` 仍是一律去掉，没有按后端配置。桥只核对证书的 CN，不核对 SAN 里的 URI。应用原有的入口一处没动，也没有测它。每个后端一个公开主机名，没有测同一个名字上的多个应用。入口池不在 `compose.yml` 里。主机名不是产品常量。不跑黑盒套件、compose 套件、万邦套件或顺丰套件。不把任何正式门禁或验收用例标成已跑。
