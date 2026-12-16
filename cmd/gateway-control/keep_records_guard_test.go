package main

import (
	"bytes"
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"go.idp.xyz/idp-gateway/internal/gatewayconfig/ports"
	"go.idp.xyz/idp-gateway/internal/platform/workloadtls/tlstest"
)

// 回滚不能让一个池没有请求记录（ADR-0033「没演练过的几条路」，F）：网关容器的日志驱动是 local 或 none 时，请求记录只经在跑的配置里的
// accessLog.otlp 到 gateway-logd；回到一条没有 otlp 的发布，驱动还是 local，从那以后什么都不记。看守的口和命令行是同一段应用层代码，
// 这里的用例照 keep_rollback_test.go 的写法：挡下的每一条都断言池和历史没有被碰过。

// withOTLP 给假池的 JSON 配置加一行缩进的 "otlp"（真配置是 YAML 里的 otlp: 块；domain.Snapshot.HasOTLP 两种写法都认）。
func withOTLP(config string) string {
	return strings.Replace(config, `{"config"`, "{\n  \"otlp\": {\"host\": \"172.17.0.1:4318\"},\n  \"config\"", 1)
}

// driverDocker 在看守的假 docker 外面答「网关容器的日志驱动是什么」：driver 为空时答不出（docker 报错）。
type driverDocker struct {
	mu     sync.Mutex
	driver string
	asked  int
}

func (d *driverDocker) set(driver string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.driver = driver
}

func (d *driverDocker) wrap(h *historyHarness) dockerRunner {
	return func(ctx context.Context, env []string, argv ...string) (string, error) {
		if argv[0] == "ps" && slices.Contains(argv, "label=com.docker.compose.service=agentgateway") {
			return strings.Repeat("a", 64) + "\n", nil
		}
		if argv[0] == "inspect" && len(argv) > 2 && strings.Contains(argv[2], "LogConfig.Type") {
			d.mu.Lock()
			defer d.mu.Unlock()
			d.asked++
			if d.driver == "" {
				return "Error: No such container\n", context.DeadlineExceeded
			}
			return d.driver + "\n", nil
		}
		return h.docker.run(ctx, env, argv...)
	}
}

// startGuardKeeper：1 是 first，2 是 second，现在在用的是 2。
func startGuardKeeper(t *testing.T, first, second, driver string) (*rollbackRig, *driverDocker) {
	t.Helper()
	d := &driverDocker{driver: driver}
	h := newHistoryHarness(t)
	h.pool.fragile = false
	if r := h.publishH(first); r.code != exitActive {
		t.Fatalf("发布第一份：%d %s%s", r.code, r.stdout, r.stderr)
	}
	if r := h.publishH(second); r.code != exitActive {
		t.Fatalf("发布第二份：%d %s%s", r.code, r.stdout, r.stderr)
	}
	h.pool.fragile = true
	h.compose()
	opsCA := tlstest.NewCA(t, "ops console client CA")
	rig := &rollbackRig{historyHarness: h, addr: freeAddress(t), opsCA: opsCA, peers: map[string]tlstest.Leaf{"ops": opsCA.Issue("ops", []string{opsConsoleID})}}
	h.wrap = func(real ports.History) ports.History { return controllable{History: real, rig: rig} }
	rig.k = h.keepOver(d.wrap(h), rig.opsFlags(true)...)
	return rig, d
}

func TestRollbackPortRefusesToStopTheChannelTheLogDriverDependsOn(t *testing.T) {
	for _, driver := range []string{"local", "none", "json-file", ""} {
		name := driver
		if driver == "" {
			name = "unreadable"
		}
		t.Run(name, func(t *testing.T) {
			r, _ := startGuardKeeper(t, two, withOTLP(three()), driver)
			before := r.state()
			a := r.post(rollbackBody(1, 2, "back to before the channel"))
			if a.status != http.StatusUnprocessableEntity || a.body["result"] != "rejected" || a.body["error"] != "would_lose_records" || a.body["pool_touched"] != false {
				t.Fatalf("%d %s", a.status, a.raw)
			}
			if driver == "" && !strings.Contains(a.raw, "could not be read") {
				t.Errorf("驱动读不到时应说读不到：%s", a.raw)
			}
			r.untouched(before, "会让池没有记录的回滚", true)
			if r.inPlace() != withOTLP(three()) {
				t.Fatal("池被改了")
			}
		})
	}
}

func TestRollbackPortAllowsWhatKeepsTheChannel(t *testing.T) {
	cases := []struct {
		name          string
		first, second string
		driver        string
	}{
		{"驱动是 syslog：标准输出的行去 logd", two, withOTLP(three()), "syslog"},
		{"目标自己有 otlp", withOTLP(two), withOTLP(three()), "local"},
		{"在跑的配置本来就没有 otlp（没有什么可丢的）", two, three(), "local"},
		{"没有 otlp 的池，驱动读不到也不去问", two, three(), ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, d := startGuardKeeper(t, c.first, c.second, c.driver)
			a := r.post(rollbackBody(1, 2, "keeps the channel"))
			if a.status != 200 || a.body["result"] != "done" || r.inPlace() != c.first {
				t.Fatalf("%d %s", a.status, a.raw)
			}
			if c.first == two && c.second == three() && d.asked != 0 {
				t.Errorf("用不着驱动的回滚去问了 docker %d 次", d.asked)
			}
		})
	}
}

func TestReleaseListMarksTheReleasesTheGuardWouldRefuse(t *testing.T) {
	r, d := startGuardKeeper(t, two, withOTLP(three()), "local")
	list := r.mustGet("/v1/ops/releases")
	rows, _ := list.body["releases"].([]any)
	if list.status != 200 || len(rows) != 2 || list.body["log_driver"] != "local" {
		t.Fatalf("%d %s", list.status, list.raw)
	}
	for _, row := range rows {
		m := row.(map[string]any)
		want := m["number"] == float64(1)
		if m["would_lose_records"] != want {
			t.Errorf("发布 %v 的 would_lose_records 应是 %v：%s", m["number"], want, list.raw)
		}
	}
	// 驱动是 syslog：一条都不标。
	d.set("syslog")
	list = r.mustGet("/v1/ops/releases")
	if strings.Contains(list.raw, `"would_lose_records":true`) || list.body["log_driver"] != "syslog" {
		t.Errorf("syslog 驱动不该标：%s", list.raw)
	}
	// 读不到驱动：标上（与回滚口一样，看不见的时候不放行），log_driver 是空串。
	d.set("")
	list = r.mustGet("/v1/ops/releases")
	if !strings.Contains(list.raw, `"would_lose_records":true`) || list.body["log_driver"] != "" {
		t.Errorf("读不到驱动时应标：%s", list.raw)
	}
}

func TestRollbackCommandLineNamesTheFlagThatOverridesTheGuard(t *testing.T) {
	d := &driverDocker{driver: "local"}
	h := newHistoryHarness(t)
	h.pool.fragile = false
	h.publishH(two)
	h.publishH(withOTLP(three()))
	run := func(extra ...string) result {
		args := h.rollbackArgs(1, extra...)
		var stdout, stderr bytes.Buffer
		code := runCLI(context.Background(), args, &stdout, &stderr, d.wrap(h))
		return result{code: code, stdout: stdout.String(), stderr: stderr.String()}
	}
	// 没给项目名：驱动读不到，挡下。
	r := run()
	if r.code != exitNotDone || !strings.Contains(r.stdout, "no accessLog.otlp") {
		t.Fatalf("%d %s%s", r.code, r.stdout, r.stderr)
	}
	// 给了项目名、驱动是 local：挡下。
	if r := run("--compose-project", "idp-gateway-pool"); r.code != exitNotDone {
		t.Fatalf("%d %s%s", r.code, r.stdout, r.stderr)
	}
	// 驱动是 syslog：做。
	d.set("syslog")
	if r := run("--compose-project", "idp-gateway-pool"); r.code != exitActive {
		t.Fatalf("%d %s%s", r.code, r.stdout, r.stderr)
	}
	// 再回去，驱动是 local，明说 --allow-losing-records：做，并且说了一声。
	h.publishH(withOTLP(three()))
	d.set("local")
	r = run("--compose-project", "idp-gateway-pool", "--allow-losing-records")
	if r.code != exitActive || !strings.Contains(r.stderr+r.stdout, "records no requests") {
		t.Fatalf("%d %s%s", r.code, r.stdout, r.stderr)
	}
}

// runCLI 是 run 的别名，让上面的用例读起来是「命令行」。
func runCLI(ctx context.Context, args []string, stdout, stderr *bytes.Buffer, docker dockerRunner) int {
	return run(ctx, args, stdout, stderr, docker)
}
