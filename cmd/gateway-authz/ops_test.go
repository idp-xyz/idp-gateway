package main

import (
	"context"
	"io"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/platform/workloadtls/tlstest"
)

const (
	opsID        = "spiffe://idp.xyz/ops-console"
	opsRevoke    = `{"account_id":"account-blue","revoked":true,"reason":"key leaked"}`
	opsBan       = `{"operation_id":"tracking.get","banned":true,"reason":"carrier incident"}`
	opsUnban     = `{"operation_id":"tracking.get","banned":false}`
	operationBan = "/v1/egress/operation-bans"
)

// opsHarness 在 harness 之上多一张操作员 CA 和一个操作员口。操作员 CA 与池的 CA 是两张：这是本批的要点，
// 两边互不信任。
type opsHarness struct {
	*harness
	opsCA   *tlstest.CA
	opsAddr string
	opsPeer map[string]tlstest.Leaf
}

// opsAddrIn 读服务启动时写的那一行里操作员口真正绑到的地址（--ops-listen 给 127.0.0.1:0，由系统分配）。
// 以前测试先挑一个空闲端口、关掉、再让服务去绑：机器忙的时候别的进程会在中间拿走它（address already in use）。
var opsAddrPattern = regexp.MustCompile(`"ops_addr":"([^"]+)"`)

func newOpsHarness(t *testing.T, alsoRevoker bool) *opsHarness {
	t.Helper()
	h := newHarness(t)
	opsCA := tlstest.NewCA(t, "ops console client CA")
	o := &opsHarness{harness: h, opsCA: opsCA, opsPeer: map[string]tlstest.Leaf{
		"ops":       opsCA.Issue("ops", []string{opsID}),
		"ops-other": opsCA.Issue("ops-other", []string{"spiffe://idp.xyz/someone-else"}),
		// 同一个操作员身份，由池的 CA 签：只能被操作员 CA 之外的东西做出来，操作员口不认。
		"ops-from-pool": h.ca.Issue("ops-from-pool", []string{opsID}),
		// 池里的撤销者，由池的 CA 签。
		"gateway-from-ops-ca": opsCA.Issue("gateway-from-ops-ca", []string{gatewayID}),
	}}
	file := writePrivate(t, filepath.Join(t.TempDir(), "revocations.json"), nothingRevoked)
	h.extra = append(h.extra, "--revocations", file, "--ops-listen", "localhost:0", "--ops-client-ca", opsCA.File(), "--ops-identity", opsID)
	if alsoRevoker {
		h.extra = append(h.extra, "--revoker-identity", revokerID)
	}
	h.start()
	o.readOpsAddr()
	return o
}

// readOpsAddr 取最近一次启动时操作员口绑到的地址（--ops-listen localhost:0：与 --listen 的字面不同，端口由系统在绑的那一刻分配）。
func (o *opsHarness) readOpsAddr() {
	o.t.Helper()
	all := opsAddrPattern.FindAllStringSubmatch(o.logs.String(), -1)
	if len(all) == 0 {
		o.t.Fatalf("the service did not say where its operator port is: %s", o.logs.String())
	}
	o.opsAddr = all[len(all)-1][1]
}

// opsDo 连操作员口。leaf 为空串不出示证书。peer 在 opsPeer 或 harness.peers 里找。
func (o *opsHarness) opsDo(peer, method, path, body string) (answer, error) {
	return o.send(o.opsAddr, o.opsCA, peer, method, path, body)
}

// mainDo 连主监听，但用的是操作员 CA 的证书。
func (o *opsHarness) mainDo(peer, method, path, body string) (answer, error) {
	return o.send(strings.TrimPrefix(o.url, "https://"), o.opsCA, peer, method, path, body)
}

func (o *opsHarness) send(addr string, _ *tlstest.CA, peer, method, path, body string) (answer, error) {
	var leaf *tlstest.Leaf
	if peer != "" {
		l, ok := o.opsPeer[peer]
		if !ok {
			l, ok = o.peers[peer]
		}
		if !ok {
			o.t.Fatalf("没有名为 %q 的证书", peer)
		}
		leaf = &l
	}
	// 服务端的证书是池的 CA 签的（两个监听共用同一张服务端证书）。
	transport := &http.Transport{TLSClientConfig: tlstest.ClientConfig(o.ca, serverName, leaf)}
	defer transport.CloseIdleConnections()
	request, err := http.NewRequest(method, "https://"+addr+path, strings.NewReader(body))
	if err != nil {
		o.t.Fatal(err)
	}
	response, err := (&http.Client{Transport: transport, Timeout: 10 * time.Second}).Do(request)
	if err != nil {
		return answer{}, err
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	return answer{status: response.StatusCode, header: response.Header, body: string(raw)}, err
}

func (o *opsHarness) mustOps(peer, method, path, body string) answer {
	o.t.Helper()
	a, err := o.opsDo(peer, method, path, body)
	if err != nil {
		o.t.Fatalf("%s %s 以 %q 连操作员口：%v", method, path, peer, err)
	}
	return a
}

// 操作员口：撤销、恢复、读表、封禁、解封，都生效在同一张表上，主监听的判定下一个请求就看得到。
func TestOpsListenerRevokesRestoresBansAndUnbans(t *testing.T) {
	o := newOpsHarness(t, false)
	if a := o.blue(); a.status != http.StatusOK {
		t.Fatalf("撤销之前：%d %s", a.status, a.body)
	}
	revoked := o.mustOps("ops", http.MethodPost, revocationsPath, opsRevoke)
	if body := revoked.json(t); revoked.status != http.StatusOK || body["revoked"] != true || body["changed"] != true || body["revocation_epoch"] != float64(1) {
		t.Fatalf("撤销：%d %s", revoked.status, revoked.body)
	}
	if a := o.blue(); a.status != http.StatusForbidden || a.json(t)["reason_code"] != "ACCOUNT_REVOKED" {
		t.Fatalf("撤销之后的判定：%d %s", a.status, a.body)
	}
	table := o.mustOps("ops", http.MethodGet, revocationsPath, "")
	rows, _ := table.json(t)["revoked_accounts"].([]any)
	if table.status != http.StatusOK || len(rows) != 1 {
		t.Fatalf("撤销表：%d %s", table.status, table.body)
	}
	if row := rows[0].(map[string]any); row["revoked_by"] != opsID || row["reason"] != "key leaked" {
		t.Fatalf("撤销表的那一行（操作者是证书里的身份，原因照写）：%v", row)
	}
	if a := o.mustOps("ops", http.MethodPost, revocationsPath, restoreBlue); a.status != http.StatusOK || a.json(t)["revoked"] != false {
		t.Fatalf("恢复：%d %s", a.status, a.body)
	}
	if a := o.blue(); a.status != http.StatusOK {
		t.Fatalf("恢复之后的判定：%d %s", a.status, a.body)
	}

	banned := o.mustOps("ops", http.MethodPost, operationBan, opsBan)
	if body := banned.json(t); banned.status != http.StatusOK || body["banned"] != true || body["changed"] != true {
		t.Fatalf("封禁：%d %s", banned.status, banned.body)
	}
	if a := o.blue(); a.status != http.StatusForbidden {
		t.Fatalf("封禁之后的判定：%d %s", a.status, a.body)
	}
	list := o.mustOps("ops", http.MethodGet, operationBan, "")
	bans, _ := list.json(t)["banned_operations"].([]any)
	if list.status != http.StatusOK || len(bans) != 1 {
		t.Fatalf("封禁表：%d %s", list.status, list.body)
	}
	if row := bans[0].(map[string]any); row["operation_id"] != "tracking.get" || row["banned_by"] != opsID || row["reason"] != "carrier incident" {
		t.Fatalf("封禁表的那一行：%v", row)
	}
	if a := o.mustOps("ops", http.MethodPost, operationBan, opsUnban); a.status != http.StatusOK || a.json(t)["banned"] != false {
		t.Fatalf("解封：%d %s", a.status, a.body)
	}
	if a := o.blue(); a.status != http.StatusOK {
		t.Fatalf("解封之后的判定：%d %s", a.status, a.body)
	}
}

// 写要原因，与撤销者口一样：撤销与封禁没有原因是 400，什么也不变。
func TestOpsListenerWritesNeedAReason(t *testing.T) {
	o := newOpsHarness(t, false)
	for path, body := range map[string]string{
		revocationsPath: `{"account_id":"account-blue","revoked":true}`,
		operationBan:    `{"operation_id":"tracking.get","banned":true,"reason":"  "}`,
	} {
		if a := o.mustOps("ops", http.MethodPost, path, body); a.status != http.StatusBadRequest {
			t.Errorf("%s 没有原因：%d %s", path, a.status, a.body)
		}
	}
	if a := o.blue(); a.status != http.StatusOK {
		t.Fatalf("被拒绝的写改变了判定：%d", a.status)
	}
}

// 谁进得了操作员口：只有操作员 CA 签的、身份是操作员的证书。
func TestOpsListenerTrustsOnlyTheOpsCAAndOnlyTheOpsIdentity(t *testing.T) {
	o := newOpsHarness(t, true)
	// 操作员 CA 签的别的身份：握手过了，应用层 401，什么也不变。
	for _, request := range [][3]string{{http.MethodPost, revocationsPath, opsRevoke}, {http.MethodGet, revocationsPath, ""},
		{http.MethodPost, operationBan, opsBan}, {http.MethodGet, operationBan, ""}} {
		for _, peer := range []string{"ops-other", "gateway-from-ops-ca"} {
			if a := o.mustOps(peer, request[0], request[1], request[2]); a.status != http.StatusUnauthorized || strings.Contains(a.body, "account-blue") {
				t.Errorf("%s %s 以 %s：%d %s", request[0], request[1], peer, a.status, a.body)
			}
		}
	}
	// 同一个操作员身份由池的 CA 签、池里的撤销者、网关：操作员口不信池的 CA，没有 HTTP 交换。
	for _, peer := range []string{"ops-from-pool", "revoker", "gateway", "broker", "rogue-revoker", ""} {
		if a, err := o.opsDo(peer, http.MethodPost, revocationsPath, opsRevoke); err == nil {
			t.Errorf("证书 %q 在操作员口得到了 HTTP 响应：%d %s", peer, a.status, a.body)
		}
	}
	// 操作员口上没有别的路径：判定、凭证、版本、健康都是 404（这个监听没有它们），哪怕证书是对的。
	for _, path := range []string{extAuthzPath, decisionPath, "/v1/egress/policy-version", "/healthz", "/metrics", "/"} {
		if a := o.mustOps("ops", http.MethodGet, path, ""); a.status != http.StatusNotFound {
			t.Errorf("操作员口上的 %s：%d %s", path, a.status, a.body)
		}
	}
	if a := o.mustOps("ops", http.MethodPost, extAuthzPath, ""); a.status != http.StatusNotFound || a.carriesCredential() {
		t.Errorf("操作员口上的 ExtAuthZ：%d", a.status)
	}
	if a := o.blue(); a.status != http.StatusOK {
		t.Fatalf("被拒绝的请求改变了判定：%d", a.status)
	}
}

// 操作员 CA 签的证书上不了主监听，哪怕身份是网关、撤销者或操作员：主监听是网关的 ExtAuthZ 那一路，只信池的 CA。
func TestAnOpsCACertificateIsRefusedOnTheMainListener(t *testing.T) {
	o := newOpsHarness(t, true)
	for _, peer := range []string{"ops", "ops-other", "gateway-from-ops-ca"} {
		for _, path := range []string{extAuthzPath, revocationsPath, operationBan, decisionPath, "/healthz"} {
			if a, err := o.mainDo(peer, http.MethodGet, path, ""); err == nil {
				t.Errorf("操作员 CA 的证书 %q 在主监听得到了 HTTP 响应：%s %d", peer, path, a.status)
			}
		}
	}
	// 主监听的撤销者口原样可用（装好的池不用它，兼容而留）。
	if a := o.must(call{peer: "revoker", method: http.MethodGet, path: revocationsPath}); a.status != http.StatusOK {
		t.Fatalf("主监听的撤销者口：%d %s", a.status, a.body)
	}
	// 操作员的身份在主监听上，即便由池的 CA 签也只是 401：撤销者口认的是 --revoker-identity，不是操作员。
	if a, err := o.send(strings.TrimPrefix(o.url, "https://"), nil, "ops-from-pool", http.MethodGet, revocationsPath, ""); err != nil || a.status != http.StatusUnauthorized {
		t.Errorf("主监听上池 CA 签的操作员身份：%d %v", a.status, err)
	}
	if a := o.blue(); a.status != http.StatusOK {
		t.Fatalf("判定被改变：%d", a.status)
	}
}

// 重启之后操作员口改的东西还在。
func TestOpsChangesSurviveARestart(t *testing.T) {
	o := newOpsHarness(t, false)
	o.mustOps("ops", http.MethodPost, revocationsPath, opsRevoke)
	if err := o.stop(); err != nil {
		t.Fatal(err)
	}
	o.start()
	o.readOpsAddr()
	if a := o.blue(); a.status != http.StatusForbidden {
		t.Fatalf("重启之后：%d %s", a.status, a.body)
	}
}

// 没有三个操作员参数时没有这个监听；参数的组合要自洽。
func TestOpsFlagsAreCheckedTogether(t *testing.T) {
	h := newHarness(t)
	ops := tlstest.NewCA(t, "ops")
	rev := writePrivate(t, filepath.Join(t.TempDir(), "revocations.json"), nothingRevoked)
	base := h.args("127.0.0.1:0")
	cases := map[string]struct {
		extra []string
		want  string
	}{
		"只给监听":      {[]string{"--ops-listen", "127.0.0.1:1", "--revocations", rev}, "go together"},
		"缺撤销文件":     {[]string{"--ops-listen", "127.0.0.1:1", "--ops-client-ca", ops.File(), "--ops-identity", opsID}, "--revocations"},
		"操作员就是网关":   {[]string{"--revocations", rev, "--ops-listen", "127.0.0.1:1", "--ops-client-ca", ops.File(), "--ops-identity", gatewayID}, "must differ"},
		"操作员就是撤销者":  {[]string{"--revocations", rev, "--revoker-identity", revokerID, "--ops-listen", "127.0.0.1:1", "--ops-client-ca", ops.File(), "--ops-identity", revokerID}, "must differ"},
		"发布者就是操作员":  {[]string{"--revocations", rev, "--ops-listen", "127.0.0.1:1", "--ops-client-ca", ops.File(), "--ops-identity", opsID, "--publisher-identity", opsID}, "must differ"},
		"两个监听同一个地址": {[]string{"--revocations", rev, "--ops-listen", "127.0.0.1:0", "--ops-client-ca", ops.File(), "--ops-identity", opsID}, "must differ from --listen"},
	}
	for name, c := range cases {
		_, err := parse(append(append([]string{}, base...), c.extra...), io.Discard)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s：%v，要有 %q", name, err, c.want)
		}
	}
	// 只给操作员口、不给撤销者：合法（装好的池就是这样）。
	if _, err := parse(append(append([]string{}, base...), "--revocations", rev, "--ops-listen", "127.0.0.1:1", "--ops-client-ca", ops.File(), "--ops-identity", opsID), io.Discard); err != nil {
		t.Errorf("只有操作员口被拒绝：%v", err)
	}
	// 空值的参数与没给一样：compose 的 ${VAR-} 在没有开关时展开成空串。
	if _, err := parse(append(append([]string{}, base...), "--revocations=", "--revoker-identity=", "--ops-listen=", "--ops-client-ca=", "--ops-identity="), io.Discard); err != nil {
		t.Errorf("空值的参数被拒绝：%v", err)
	}
	// 启动：操作员 CA 文件不存在就不启动。
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := run(ctx, append(append([]string{}, base...), "--revocations", rev, "--ops-listen", "localhost:0", "--ops-client-ca", filepath.Join(t.TempDir(), "nope.crt"), "--ops-identity", opsID), io.Discard, nil)
	if err == nil {
		t.Error("操作员 CA 不存在，服务却启动了")
	}
}
