# 入口池真机检查

这不是验收通过。它是一个可以重复做的检查：对一个**已部署**的入口池，在宿主机上发有限的几十个请求，把网关实际的反应记进一份证据文件。脚本是 [`deploy/install/install/check_ingress.py`](../../../deploy/install/install/check_ingress.py)，只用 Python 标准库（RSA 签名调 `openssl`，HTTP/2 调 `curl`）。验收行取自 `tests/acceptance/` 下三张表（`acceptance_matrix.csv`、`operational-exercises.csv`、`protocol-compatibility.csv`）；哪些行适用于入口，来自一份对它们逐行判定的映射表（中间产物，不在仓库里）。这三张表与别的治理文件这里不改。

它回答的问题：套件（`tests/integration/ingress`）在开发机上对着替身看到的那些性质，**部署出来的这个池**同样有吗？前面有宿主机 nginx、有真的签发者、有真的证书、跑的是装机包里的二进制。

## 它不做什么

- 不注入故障：不 kill、不 stop、不 restart 任何容器，不断网。
- 不加压：除了第 4 项和第 10 项那两个 30 个并发请求的突发，两个请求之间至少隔 0.15 秒（第 10 项里第二个调用方那 5 个请求隔 0.1 秒，等于补充速率）；一次运行约两百个请求，不到一分钟。
- 不写 Gatekeeper：不建客户端、不撤销、不轮换密钥。令牌用已有的客户端凭证取。
- 不建第二个客户端：第二个调用方客户端已经有了，给了 `--second-credentials`（或 `--second-token-file`）才做第 10 项；不给就看不到两个调用方之间的事，只看得到"这个客户端拿别的受众的令牌被拒"。
- 不发布、不改池的任何文件；宿主机模式只做 `docker ps`、`docker logs`、`docker inspect`、`docker image inspect`，和对替身容器的一次 `docker exec <容器> cat <记录文件>`（脚本里有白名单，别的 docker 调用会直接断言失败）。

## 怎么跑

在宿主机上（要 `docker`、`openssl`、`curl`、`python3`）。凭证文件的形状同 `smoke_ingress.py` 读的那个：`{"client": {"client_id": ..., "client_secret": ...}}`，权限 0600，放在受限的目录里。证据文件放在池的受限目录里，不进仓库：里面有令牌的 sha256 前 12 位和调用方的 `sub`、`tenant_id`，没有令牌、密钥或凭证。

```bash
# 外部模式：只发请求，不碰宿主机
python3 check_ingress.py https://api.idp.xyz \
    --credentials /path/to/caller-client.json \
    --token-url https://gk.idp.xyz/oauth2/token --audience ingress-standin \
    --other-credentials /path/to/egress-client.json --other-audience idp-egress-gateway \
    --second-credentials /path/to/second-caller-client.json \
    --front http://127.0.0.1:28380 \
    --evidence /path/to/evidence/ingress-check-2026-12-03.json

# 宿主机模式：再读替身的记录、池容器的日志、docker inspect（只读）
python3 check_ingress.py https://api.idp.xyz \
    --credentials /path/to/caller-client.json \
    --token-url https://gk.idp.xyz/oauth2/token --audience ingress-standin \
    --other-credentials /path/to/egress-client.json --other-audience idp-egress-gateway \
    --second-credentials /path/to/second-caller-client.json \
    --front http://127.0.0.1:28380 \
    --host-mode --project idp-gateway-pool-ingress \
    --standin-container idp-gateway-ingress-standin --standin-records /state/records.jsonl \
    --bundle-dir /path/to/bundle \
    --evidence /path/to/evidence/ingress-check-host-2026-12-03.json
```

`--second-credentials` 的文件是 `deploy/install/gk/onboard_client.py` 写的平铺形状（`{"tenant_id", "client_id", "client_secret", "audiences", "token_url", "created_at"}`），与第一个调用方同一租户、同一受众，令牌取自同一个 `--token-url` 与 `--audience`；`--credentials` 两种形状都读。也可以给 `--second-token-file`（文件里只有一个令牌）。不给就跳过 C10。`--evidence` 独占创建，文件已存在就不写、也不跑。完整的参数在脚本开头和 `--help`。`--jwks-file` 不给时脚本取令牌 `iss` 下的 `/.well-known/jwks.json`（HS256 混淆那一项要公钥）。

标准输出是一张短表，每项一行：编号、结论、标题和各结论的个数；证据文件里每一项有：对应的验收行、发了什么、期望什么、看到什么、结论。结论四种：`pass`（有一个正面的观察支持期望，不是"没看到错误"）、`fail`、`recorded`（没有固定期望，只记下看到的）、`skipped`（缺前置）。退出码 0 当且仅当没有 `fail`。

做的顺序：C3、C1、C2、C5、C6、C7、C4、C10、C8、C9。C3 的第一个请求同时是"替身的记录读得到、见得到我们自己的请求"的正面对照，之后凡说"没到替身"的，都以它为前提；对照不成就判 `fail`，不判 `pass`。C4 里那 30 个并发请求会把每个调用方的桶用空（每个调用方 20 个突发、每秒补 10 个），所以放在发令牌请求的最后，之后等 5 秒（`--cooldown`）再做 C10；C10 自己的突发（调用方 1 并发 30 个，调用方 2 同时每 0.1 秒一个共 5 个）之后也等同样的时间，两个突发互不占对方的桶，再做读日志的 C8、C9。

**一个会留痕的动作，默认不做。** `--query-token-probe` 让 C3 把真令牌放进 URL 的查询串发一次（`?access_token=`），为了看网关是否错把它当令牌收。网关的访问日志和宿主机 nginx 的访问日志（不在 docker 里，脚本读不到）都会连查询串一起记下这个令牌。在跑着的池上不要为了检查往日志里放一张有效的令牌；开发机上做过，网关答 401。

## 在真机上跑的（2026-12-03）

`evidence/host-2026-12-03.json`：宿主机模式，对着 `https://api.idp.xyz` 和池的 `front`，脚本是 `058c487` 的那一份，池跑的是 `1cc0ec5` 的包，默认参数（没有做 `--query-token-probe`）。八项 `pass`、C9 `recorded`，没有 `fail`。**这不是验收通过**，只说明这一次发了什么、看到了什么。证据里生产 Gatekeeper 的客户端 id 和租户 id 换成了占位符。

与开发机上不同的，或者只有真机才看得到的：

- 外来 authority 的绝对形式请求行（`GET http://evil.example/standin/v1/echo`）：开发机上是 200，真机上宿主机 nginx 答 404。
- 错误的 SNI：真机上握手失败（`TLSV1_UNRECOGNIZED_NAME`）。TLS 1.2 和 1.3 都握得上，ALPN 是 `h2`，证书是 Let's Encrypt 的，2027-03-02 到期（certbot 续）。
- 请求体：0.9 MiB 原样到了替身；1.5 MiB 和 3 MiB 都是 413，都由池的 `front` 答（它没有设 `client_max_body_size`，用的是 nginx 默认的 1m；宿主机 nginx 是 2m）。也就是说入口现在的请求体上限是 1 MiB，不是谁定的。
- 查询串进日志：另发了一个查询串里只有一个无害标记的请求（`?access_token=<标记>&sign=<标记>`，401）。网关的访问日志（`http.path`）和宿主机 nginx 的 `/var/log/nginx/access.log` 各记下了一行带完整查询串的；池的 `front` 不记访问日志。调用方放在查询串里的东西（令牌、签名、手机号）会这样留在两处日志里。

修了这两处之后（[ADR-0029](../../../docs/adr/ADR-0029.md)，池换到 `d74c6d1` 的包）同日又跑了一次：`evidence/host-2026-12-03b.json`，没有失败项；1.5 MiB 仍由 `front` 答 413，因为替身的 `max_request_body` 写的就是 `1m`。查询串里的标记不再进网关的日志，宿主机 nginx 的 `access.log` 里仍有。

同日，所有者同意之后对生产 Gatekeeper 写了几次（建 `ingress-check-caller-2` 并保留，建再删 `ingress-check-revoke-tmp`），用仓库外的一次性程序看了两个调用方、后端的合计和吊销：`evidence/gk-writes-2026-12-03-*.json`；随后带上第二个调用方又跑了一次本检查：`evidence/host-2026-12-03c.json`，没有失败项。结果写在 [ADR-0029](../../../docs/adr/ADR-0029.md)「要写 Gatekeeper 的那几行」。吊销之后，已经签发的令牌还被接受到它过期后 60 秒左右。

## 验收行与检查的对应

行 id 是 `acceptance_matrix.csv` 的；别的两张表的行写成 `文件名:id`。"部分"指只覆盖这一行里与入口有关的那一半。

| 验收行 | 检查 | 这一检查对入口显示什么 |
|---|---|---|
| GW-AT-001 | C1 | 带有效令牌：没登记的前缀（`/nosuch`、大小写不同、`/standinx`）、没有末尾斜杠的 `/standin`、`/`、登记前缀下没登记的路径，都是 4xx；宿主机模式下替身没有收到 |
| GW-AT-003 | C3 | 没有令牌、乱写、`alg: none`（真的 `kid`/`iss`/`aud`）、用 JWKS 公钥当 HMAC 密钥的 HS256（四种字节写法）、用完即弃的密钥签的 RS256（真的和不认识的 `kid`）、改了一个负载字符的真令牌，都是 401，替身没有收到 |
| GW-AT-004（部分） | C3、C10 | 受众这一半：另一个受众的真令牌 401（C3）。同一租户两个客户端：令牌的 `sub` 不同、`tenant_id` 相同，各自的请求到替身时带的是各自的 `sub`（C10）。租户之间的隔离看不到（只有一个租户） |
| GW-ST-006、GW-NAT-001（部分） | C10 | 第二个调用方与第一个调用方的 `sub` 不同；宿主机模式下替身收到的 `x-idp-verified-subject` 各是各自的；调用方 1 突发被限流时调用方 2 照常 200。跨租户那一半看不到 |
| GW-NAT-013（按调用方那一半）、GW-AT-019、GW-AT-035 | C10 | 同 C4，再加：调用方 1 突发的同时调用方 2 的 5 个请求全是 200（桶按调用方分开）；宿主机模式下限流服务在这个窗口里的 DENY 行主体都是调用方 1、`refused_by` 是 `per-caller` |
| GW-AT-005 | C1 | 登记路径上没登记的方法（DELETE、PUT、PATCH、OPTIONS、POST、HEAD 按路由而定）4xx、没有到替身；TRACE 是 nginx 的 405，见下面"对表的更正" |
| GW-AT-007（部分） | C8 | 这次运行用过的每一个令牌（真的、伪造的、另一个受众的）、我们放进 Cookie 和 `X-Api-Key` 的值、`-----BEGIN`，在 front、网关、限流服务、桥、替身的日志里出现 0 次；"配置和规格文件里没有秘密"不在这里 |
| GW-AT-008、GW-ST-001 | C7 | `caller_token: STRIP` 下替身的记录里没有 `authorization`（记录里本来就只留它的 sha256，所以"有"也看得出来） |
| GW-AT-009（部分） | C5、C6 | POST 64 KiB 随机字节，替身收到的正文 sha256 与发出的相同；分块 POST 收到的字节数对（网关把它换成了 Content-Length）。PUT 与 PATCH 没有登记的路由，没发 |
| GW-AT-011（部分） | C5 | 0.9、1.5、3 MiB 的状态码；宿主机模式下还读 front 的日志，分清是 front 的 1 MiB 限制还是公网 nginx 的 2 MiB 先拒绝。慢后端、超时、连接数的上限看不到 |
| GW-AT-017（部分）、GW-NAT-007（部分） | C8 | 网关访问日志里 C7 那个请求的一行：`subject_ref` 是令牌的 `sub`、`limit_decision_id` 与限流服务日志里的决定号相同。追踪（trace）与指标不看 |
| GW-AT-019、GW-AT-035、GW-NAT-013（只有"按调用方"这一半） | C4 | 30 个并发请求里有 429，每个 429 带 `Retry-After` 不小于 1 和 `X-Idp-Reason: RATE_LIMITED`，宿主机模式下替身收到的恰好是那些 200。"每个后端合计"这一半要一百个以上调用方，不在这里 |
| GW-AT-022、GW-ST-020、GW-AT-032（部分） | C7 | 调用方自己送的 `X-Idp-Verified-Subject`、`-Tenant`、`X-Idp-Backend`、`X-Idp-Route-Id`、Cookie、`X-Api-Key`：替身收到的 subject 和 tenant 就是令牌的声明，没有任何伪造值，没有 Cookie 与 API key；限流服务的日志行里后端、路由 id、主体、租户是对的 |
| GW-AT-025、GW-AT-043（部分） | C4 | 公网 nginx 的 404、网关的 404（`route not found`）、401（`authentication failed`）、限流服务的 429（JSON 正文、决定号）各自的状态、`content-type`、正文前 80 个字符和四个头。没有 502、504，也没有 403 |
| GW-AT-028 | C3 | 用自己的密钥、写真的 `iss` 和 `kid` 签的令牌 401 |
| GW-AT-029 | C1、C3 | 登记路径上没登记的方法 4xx；另一个受众的令牌 401 |
| GW-AT-038（部分）、GW-NAT-019（部分） | C5、C6 | HTTP/1.1 和 HTTP/2（curl）的请求，分块请求体，1 MiB 以上的请求体怎么答。gRPC、流、trailer 不在 |
| GW-AT-045（部分）、GW-NAT-010（部分） | C9 | 四个池容器的镜像 id 和摘要，以及装机包 `SOURCE` 的第一行；只记录，是否等于锁定的摘要由读的人对 |
| GW-AT-046（部分） | C1 | `/config_dump`、`/standin/config_dump`、`/admin`、`/ready`、`/metrics`、`/stats/prometheus`、`/standin/../config_dump`、`/healthz` 都是 404，没有一个落到网关的管理口 |
| GW-AT-048 | C1、C2 | `/`、管理口样子的路径、双斜杠、`/./`、`%2e%2e` 都在 front 或网关处被拒，没有到替身 |
| GW-NAT-011（部分） | C9 | 池容器接了哪些网络、有没有发布端口、是不是特权、只读根、丢了哪些能力；和出站池比较留给读的人 |
| GW-ST-015 | C7、C8 | 请求带 Authorization、Cookie、`X-Api-Key`；之后在各容器日志里找它们的值，0 次 |
| GW-ST-017 | C2 | `%2F`、`%2e%2e`（大小写）、`//`、`%252f`、`/./`、`%00`、原始的 NUL 字节、空格、制表符、反斜杠、孤立的 `%`、原始非 ASCII 字节、两个 Host 头、绝对形式的请求行；全是 4xx，没有到替身；各自是哪一层答的记在证据里 |
| protocol-compatibility.csv:HTTP/1.1 | C6 | GET、HEAD、分块 POST 都是 200 |
| protocol-compatibility.csv:HTTP/2 | C6 | curl 的 `--http2` GET 和 POST，记 `http_version` 与状态码（期望 `2 200`） |
| protocol-compatibility.csv:Large JSON | C5 | 同 GW-AT-011（用随机字节，不是 JSON；入口对正文不解析） |
| protocol-compatibility.csv:Binary/PDF（部分） | C5 | 请求一侧：随机字节逐字节到达。应答的 MIME 看不到（替身只答固定文本） |
| protocol-compatibility.csv:Path normalization | C2 | 同 GW-ST-017，加上带重复参数、`%2F` 的查询串原样到替身 |
| protocol-compatibility.csv:TLS/mTLS（部分） | C6 | 公网证书：核对过的握手、协议版本、主体、到期时间；错的 SNI 得到什么；只给 TLS 1.2、只给 TLS 1.3；只给 TLS 1.1 是否被拒。证书的轮换看不到 |

C3 里另有三项没有固定期望，只记：两个 `Authorization` 头（有效在前、乱写在前）、小写的 `bearer`。C2 里另有两项只记：绝对形式的请求行带外来的主机名和登记过的路径、请求行里带 `#`。

## 本次检查没有覆盖的行

只列映射表里说"适用于入口"（`yes` 或 `partly`）、而这个检查没有看的；一行一条。

**要写 Gatekeeper（每次都要仓库所有者同意）**
- GW-AT-004、GW-ST-006、GW-NAT-001 的跨租户那一半：要第二个租户。同一租户的第二个客户端已有（2026-12-03 仓库所有者定的），这些行里两个调用方的那一半由 C10 看。
- GW-AT-018（签发者换密钥）、GW-AT-026、GW-ST-026、GW-NAT-018、GW-AT-047（撤销那一半）：要撤销或轮换。
- GW-AT-019、GW-AT-035、GW-NAT-013（每个后端合计；按调用方那一半 C4 与 C10 已看）：要一百个以上的调用方，或临时调低限额文件。

**要在在跑的池上注入故障（或发一份坏配置）**
- GW-ST-008、GW-ST-010、GW-NAT-006、PDP_UNAVAILABLE、QUOTA_COORDINATOR_DOWN、GW-AT-047（限流服务那一半）：杀掉限流服务。2026-12-02 在真机上做过一次（见 `deploy/install/README.md`）。
- GW-AT-016、GATEWAY_INSTANCE_DOWN：停 `front` 或网关，同时看出站池。
- GW-ST-007、GW-NAT-006（JWKS 那一半）：停 JWKS 同步。
- GW-AT-015、GW-ST-012、GW-ST-016、GW-AT-039（负面那一半）、GW-AT-040、GW-NAT-015、CONFIG_PARTIAL_APPLY、GW-ST-024、GW-AT-045（降级演练）：要发一份坏的或旧的配置。
- 要一个不是替身的后端（慢的、断连的、答 429 或 502 的、会流式答的）：GW-AT-012、GW-ST-011、GW-AT-037、GW-AT-011（超时那一半）、GW-AT-043（502、504 那一半）、PROVIDER_429、PROVIDER_504_UNKNOWN、protocol-compatibility.csv:SSE、protocol-compatibility.csv:Binary/PDF（应答那一半）。

**只读，但不是这个检查的读法**
- GW-AT-014、GW-NAT-004、GW-AT-041：`gateway-control reconcile` 对回读口，是另一个工具，要发布器的客户端证书。
- GW-AT-021、GW-ST-018：要在池的网络上起一个一次性容器去连限流服务；GW-AT-023、GW-NAT-005：要在网关的网络命名空间里执行命令。这两样都不止是读，没有放进来。

**要加压**
- GW-ST-025、GW-NAT-002、GW-NAT-008、GW-AT-036、GW-NAT-016：延迟分位数、容量、慢客户端、资源预算。机器与出站池共用。

**要 Fabric**
- GW-AT-024、GW-AT-027：入口路由经 Fabric 发布还没有做（第三期）。

**要第二个区域或副本**
- REGION_FAILURE、GW-ST-022，GW-AT-040 与 GW-AT-041 的多副本那一半：只有一台机器、一个网关、一个限流服务。

**静态，不是请求能看的**
- GW-NAT-009（端口不引用代理专有类型）、GW-AT-031（每类各自的 schema）：看代码和契约。
- GW-NAT-010（签名、SBOM、漏洞扫描；C9 只记摘要）、GW-NAT-012（审计留存与辖区）：供应链与合同的决定。
- GW-AT-049、GW-NAT-003：没有 SLO，没有指标，没东西可核。

## 对表的更正

整理时对着本机的演练（一个本机的 nginx 加一个与真机同形的池）看到，那份映射表有几处与实际不同：

- GW-AT-005 的 `real_host_how` 写"TRACE 在登记路径上 -> 404"。实际是 nginx 答 405（front 和公网的 nginx 都是，请求到不了网关）；DELETE、PUT、PATCH、OPTIONS 才是网关的 404 `route not found`。
- GW-AT-009 的 `real_host_how` 写"POST/PUT 带 JSON 正文"。部署的路由里只有集合路径登记了 POST，模板路径只登记 GET，没有 PUT：只能发 POST。
- protocol-compatibility.csv:Large JSON 的 `real_host_how` 写"1.5 MB 和 3 MB 预期 413"。分层说：1.5 MiB 在公网 nginx 的 2 MiB 之内，被 front 的 1 MiB 默认值拒绝（`mkfront.py` 没有设 `client_max_body_size`）；3 MiB 在公网 nginx 就被拒。两层的 413 页面一模一样，只有 front 的 error 日志里的 `client intended to send too large body` 能分开，所以这一项靠宿主机模式。0.9 MiB 是 200。
- GW-AT-025 的 `missing` 写"网关 401/404 的正文不带…"。实际：401 是 `authentication failed`（text/plain）、404 是 `route not found`；两者都没有 `x-idp-reason` 与 `x-idp-decision-id`；只有限流服务答的 429（和 403）带它们。
- GW-AT-007 的 `real_host_how` 把"grep 令牌"当作一件事。令牌放在 URL 查询串里时，网关的访问日志会连查询串一起记下（`http.path` 含 `?access_token=…`，级别 `error`）；这是客户端放错位置造成的，但日志里确实有令牌。C8 把它单列为一项 `recorded`，不混进"别处 0 次"的计数。
- GW-ST-017 的 `real_host_how` 列了绝对形式、双 Host 之类却没说期望。两个 `Authorization` 头被 nginx 当重复头直接 400；两个 Host 头也是 400；绝对形式带外来主机名、登记过的路径，nginx 照常转，网关只看路径，是 200（这一项记录，不判）。请求行里的 `#` 之后被 nginx 截掉，不是路径的一部分，也是 200。
