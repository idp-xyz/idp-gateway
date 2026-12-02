package filestore

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/ingresslimit/domain"
)

const goodFile = `{
  "version": "v1",
  "rules": [
    {"id": "per-caller", "key_dimensions": ["backend", "subject"], "max_requests": 20, "window_seconds": 2, "burst": 20},
    {"id": "per-backend", "key_dimensions": ["backend"], "max_requests": 100, "window_seconds": 1},
    {"id": "vip", "key_dimensions": ["subject"], "max_requests": 5, "window_seconds": 1, "match": {"subject": "client-vip", "backend": "shipment"}}
  ]
}`

func write(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// replace 用写临时文件再改名的办法换掉 path，和部署里换文件的做法一样。
func replace(t *testing.T, path, content string) {
	t.Helper()
	tmp := path + ".new"
	if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
}

func TestLoadGoodFile(t *testing.T) {
	limits, err := Load(write(t, t.TempDir(), "limits.json", goodFile), nil)
	if err != nil {
		t.Fatal(err)
	}
	if limits.Len() != 3 || limits.Version() != "v1" {
		t.Fatalf("rules=%d version=%q", limits.Len(), limits.Version())
	}
	// match 读进去了：vip 规则只管 client-vip。
	table := limits.Current()
	vip := domain.Request{Backend: "shipment", Subject: "client-vip", Route: "shipment-get"}
	now := time.Unix(1_700_000_000, 0)
	for i := 0; i < 5; i++ {
		if !table.Allow(now, vip).Allowed {
			t.Fatalf("第 %d 次被拒", i+1)
		}
	}
	if v := table.Allow(now, vip); v.Allowed || v.RefusedBy != "vip" {
		t.Fatalf("%+v", v)
	}
}

func TestLoadRefusesBadFiles(t *testing.T) {
	dir := t.TempDir()
	rule := func(extra string) string {
		return `{"version":"v1","rules":[{"id":"a","key_dimensions":["backend"],"max_requests":1,"window_seconds":1` + extra + `}]}`
	}
	cases := map[string]string{
		"不是 JSON":          `{`,
		"没有版本":             `{"rules":[]}`,
		"空版本":              `{"version":"","rules":[]}`,
		"没有 rules":         `{"version":"v1"}`,
		"rules 是 null":     `{"version":"v1","rules":null}`,
		"顶层不认识的字段":         `{"version":"v1","rules":[],"notes":"x"}`,
		"规则里不认识的字段":        rule(`,"coordination":"LOCAL_APPROXIMATE"`),
		"match 里不认识的字段":    rule(`,"match":{"route":"x"}`),
		"match 值为空":        rule(`,"match":{"subject":""}`),
		"后面还有内容":           `{"version":"v1","rules":[]}{"version":"v2","rules":[]}`,
		"空 id":             `{"version":"v1","rules":[{"id":"","key_dimensions":["backend"],"max_requests":1,"window_seconds":1}]}`,
		"重复的 id":           `{"version":"v1","rules":[{"id":"a","key_dimensions":["backend"],"max_requests":1,"window_seconds":1},{"id":"a","key_dimensions":["backend"],"max_requests":1,"window_seconds":1}]}`,
		"没有维度":             `{"version":"v1","rules":[{"id":"a","key_dimensions":[],"max_requests":1,"window_seconds":1}]}`,
		"不认识的维度":           `{"version":"v1","rules":[{"id":"a","key_dimensions":["provider_account"],"max_requests":1,"window_seconds":1}]}`,
		"max_requests 为 0": `{"version":"v1","rules":[{"id":"a","key_dimensions":["backend"],"max_requests":0,"window_seconds":1}]}`,
		"burst 超限":         rule(`,"burst":2`),
	}
	for name, content := range cases {
		if _, err := Load(write(t, dir, "bad.json", content), nil); err == nil {
			t.Errorf("%s: 被接受了", name)
		}
	}
	if _, err := Load(filepath.Join(dir, "missing.json"), nil); err == nil {
		t.Error("文件不存在被接受了")
	}
	big := `{"version":"v1","rules":[],"x":"` + strings.Repeat("a", maxLimitsBytes) + `"}`
	if _, err := Load(write(t, dir, "big.json", big), nil); err == nil {
		t.Error("超大的文件被接受了")
	}
}

func TestReloadAndBrokenReplacement(t *testing.T) {
	dir := t.TempDir()
	path := write(t, dir, "limits.json", `{"version":"v1","rules":[{"id":"a","key_dimensions":["backend"],"max_requests":1,"window_seconds":3600}]}`)
	logs := &bytes.Buffer{}
	limits, err := Load(path, slog.New(slog.NewJSONHandler(logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_700_000_000, 0)
	req := domain.Request{Backend: "shipment", Subject: "client-a", Route: "shipment-get"}
	if !limits.Current().Allow(now, req).Allowed || limits.Current().Allow(now, req).Allowed {
		t.Fatal("v1 的额度不是 1")
	}
	// 没换文件：同一张表，桶不变。
	if limits.Current().Allow(now, req).Allowed {
		t.Fatal("没换文件却重读了")
	}

	// 换成坏文件：继续用 v1（桶还是空的），记一条错误，同一份坏文件只记一次。
	replace(t, path, `{"version":"v2","rules":[{"id":"a","key_dimensions":["nonsense"],"max_requests":1,"window_seconds":1}]}`)
	for i := 0; i < 3; i++ {
		if limits.Current().Allow(now, req).Allowed {
			t.Fatal("坏文件把桶重置了")
		}
	}
	if limits.Version() != "v1" || strings.Count(logs.String(), "did not load") != 1 {
		t.Fatalf("version=%q logs=%s", limits.Version(), logs)
	}

	// 换成好文件：新表，桶是满的，额度也是新的。
	replace(t, path, `{"version":"v3","rules":[{"id":"a","key_dimensions":["backend"],"max_requests":3,"window_seconds":3600}]}`)
	for i := 0; i < 3; i++ {
		if !limits.Current().Allow(now, req).Allowed {
			t.Fatalf("v3 第 %d 次被拒", i+1)
		}
	}
	if limits.Current().Allow(now, req).Allowed || limits.Version() != "v3" {
		t.Fatalf("version=%q", limits.Version())
	}

	// 文件不见了：继续用上一份。
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if limits.Current().Allow(now, req).Allowed || limits.Version() != "v3" {
		t.Fatal("文件不见之后没有沿用上一份")
	}
}
