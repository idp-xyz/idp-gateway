package filestore_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/gatewaylogs/adapters/filestore"
	"go.idp.xyz/idp-gateway/internal/gatewaylogs/domain"
)

const (
	idA = "11111111-aaaa-4bbb-8ccc-000000000001"
	idB = "22222222-aaaa-4bbb-8ccc-000000000002"
)

var ts = time.Date(2026, 12, 10, 12, 30, 0, 123000000, time.UTC)

func bodiesLine(id string, mutate func(m map[string]any)) string {
	m := map[string]any{
		"v": 1, "req_id": id, "ts": ts.Format(time.RFC3339Nano),
		"req": map[string]any{"headers_state": "recorded", "headers": map[string]any{"content-type": "application/json", "x-multi": []string{"a", "b"}},
			"masked": []map[string]string{{"name": "authorization", "value": "Bearer ****abcd [len 40]"}}, "body_state": "recorded", "body": `{"a":"中文"}`, "body_size": 14, "body_truncated": false},
		"resp": map[string]any{"headers_state": "not_recorded", "body_state": "not_recorded", "why": "compressed", "body_size": 900},
	}
	if mutate != nil {
		mutate(m)
	}
	raw, _ := json.Marshal(m)
	return string(raw)
}

func writeBodies(t *testing.T, day string, lines ...string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "wan"), 0o755); err != nil {
		t.Fatal(err)
	}
	if day != "" {
		if err := os.WriteFile(filepath.Join(dir, "wan", day+".bodies.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestFindBodiesFound(t *testing.T) {
	dir := writeBodies(t, "2026-12-10", bodiesLine(idA, nil), bodiesLine(idB, func(m map[string]any) { m["resp"] = map[string]any{"headers_state": "recorded", "body_state": "empty"} }))
	got, err := filestore.FindBodies(context.Background(), dir, "wan", ts, idB)
	if err != nil || got.ReqID != idB || got.Resp.BodyState != "empty" {
		t.Fatalf("%+v %v", got, err)
	}
	got, err = filestore.FindBodies(context.Background(), dir, "wan", ts, idA)
	if err != nil || got.Req.Body != `{"a":"中文"}` || got.Req.Masked[0].Value != "Bearer ****abcd [len 40]" || got.Req.Headers["x-multi"].([]string)[1] != "b" {
		t.Fatalf("%+v %v", got, err)
	}
	if got.Resp.Why != "compressed" || got.Resp.BodySize == nil || *got.Resp.BodySize != 900 {
		t.Fatalf("resp: %+v", got.Resp)
	}
}

func TestFindBodiesNotThere(t *testing.T) {
	ctx := context.Background()
	if _, err := filestore.FindBodies(ctx, writeBodies(t, ""), "wan", ts, idA); !errors.Is(err, filestore.ErrBodiesFileMissing) {
		t.Fatalf("no file: %v", err)
	}
	dir := writeBodies(t, "2026-12-10", bodiesLine(idA, nil))
	if _, err := filestore.FindBodies(ctx, dir, "wan", ts, idB); !errors.Is(err, filestore.ErrBodiesNotFound) {
		t.Fatalf("not in the file: %v", err)
	}
	// 另一天的文件不算
	if _, err := filestore.FindBodies(ctx, dir, "wan", ts.AddDate(0, 0, -5), idA); !errors.Is(err, filestore.ErrBodiesFileMissing) {
		t.Fatalf("another day: %v", err)
	}
	// 池名与 req_id 进路径与预筛：不合格的直接拒绝
	for _, bad := range []string{"", "../x", "a b", `a"b`} {
		if _, err := filestore.FindBodies(ctx, dir, "wan", ts, bad); err == nil || errors.Is(err, filestore.ErrBodiesNotFound) {
			t.Fatalf("req_id %q: %v", bad, err)
		}
	}
	if _, err := filestore.FindBodies(ctx, dir, "../wan", ts, idA); err == nil {
		t.Fatal("a pool with a slash was accepted")
	}
}

// 零点前后：行在 logd 收到的那一天的文件里，可能是 ts 的后一天（收到得晚）或前一天（钟）。
func TestFindBodiesAcrossMidnight(t *testing.T) {
	late := time.Date(2026, 12, 10, 23, 59, 59, 900000000, time.UTC)
	dir := writeBodies(t, "2026-12-11", bodiesLine(idA, func(m map[string]any) { m["ts"] = late.Format(time.RFC3339Nano) }))
	if got, err := filestore.FindBodies(context.Background(), dir, "wan", late, idA); err != nil || got.ReqID != idA {
		t.Fatalf("next day: %+v %v", got, err)
	}
	early := time.Date(2026, 12, 11, 0, 0, 0, 100000000, time.UTC)
	dir = writeBodies(t, "2026-12-10", bodiesLine(idA, nil))
	if got, err := filestore.FindBodies(context.Background(), dir, "wan", early, idA); err != nil || got.ReqID != idA {
		t.Fatalf("previous day: %+v %v", got, err)
	}
}

func TestFindBodiesDamagedAndHuge(t *testing.T) {
	ctx := context.Background()
	// 别的行写坏了不碍事；这一行写坏了是读不了
	dir := writeBodies(t, "2026-12-10", "{not json", bodiesLine(idB, nil), `{"v":1,"req_id":"`+idA+`","unexpected":true}`)
	if got, err := filestore.FindBodies(ctx, dir, "wan", ts, idB); err != nil || got.ReqID != idB {
		t.Fatalf("a damaged line before: %+v %v", got, err)
	}
	if _, err := filestore.FindBodies(ctx, dir, "wan", ts, idA); !errors.Is(err, filestore.ErrBodiesUnreadable) {
		t.Fatalf("a line with an unknown field: %v", err)
	}
	// 字段的值不对
	for name, mutate := range map[string]func(m map[string]any){
		"version":  func(m map[string]any) { m["v"] = 2 },
		"state":    func(m map[string]any) { m["req"].(map[string]any)["body_state"] = "maybe" },
		"header":   func(m map[string]any) { m["req"].(map[string]any)["headers"] = map[string]any{"x": 5} },
		"negative": func(m map[string]any) { m["resp"].(map[string]any)["body_size"] = -1 },
	} {
		dir := writeBodies(t, "2026-12-10", bodiesLine(idA, mutate))
		if _, err := filestore.FindBodies(ctx, dir, "wan", ts, idA); !errors.Is(err, filestore.ErrBodiesUnreadable) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	// 一行太长：它之前和之后的行照常找得到；它自己是读不了；内存里不留它
	huge := bodiesLine(idA, func(m map[string]any) {
		m["req"].(map[string]any)["body"] = strings.Repeat("x", filestore.MaxBodiesLine+10)
	})
	dir = writeBodies(t, "2026-12-10", bodiesLine(idB, nil), huge, bodiesLine("33333333-aaaa-4bbb-8ccc-000000000003", nil))
	if _, err := filestore.FindBodies(ctx, dir, "wan", ts, idA); !errors.Is(err, filestore.ErrBodiesUnreadable) {
		t.Fatalf("the huge line: %v", err)
	}
	for _, id := range []string{idB, "33333333-aaaa-4bbb-8ccc-000000000003"} {
		if got, err := filestore.FindBodies(ctx, dir, "wan", ts, id); err != nil || got.ReqID != id {
			t.Fatalf("around the huge line: %+v %v", got, err)
		}
	}
	// 一个不认识的 why 读成 unknown；最后一行没有换行（写到一半）不碍事
	dir = writeBodies(t, "2026-12-10", bodiesLine(idA, func(m map[string]any) { m["resp"].(map[string]any)["why"] = "something_new" }))
	f, _ := os.OpenFile(filepath.Join(dir, "wan", "2026-12-10.bodies.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	_, _ = f.WriteString(`{"v":1,"req_id":"` + idB + `","ts":"2026`)
	_ = f.Close()
	got, err := filestore.FindBodies(ctx, dir, "wan", ts, idA)
	if err != nil || got.Resp.Why != domain.WhyUnknown {
		t.Fatalf("unknown why: %+v %v", got, err)
	}
	if _, err := filestore.FindBodies(ctx, dir, "wan", ts, idB); !errors.Is(err, filestore.ErrBodiesNotFound) {
		t.Fatalf("a half written last line: %v", err)
	}
	// 文件读不了
	if os.Geteuid() != 0 {
		_ = os.Chmod(filepath.Join(dir, "wan", "2026-12-10.bodies.jsonl"), 0)
		if _, err := filestore.FindBodies(ctx, dir, "wan", ts, idA); !errors.Is(err, filestore.ErrBodiesUnreadable) {
			t.Fatalf("no permission: %v", err)
		}
	}
	// ctx 取消
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	lines := make([]string, 5000)
	for i := range lines {
		lines[i] = bodiesLine("44444444-aaaa-4bbb-8ccc-000000000004", nil)
	}
	dir = writeBodies(t, "2026-12-10", lines...)
	if _, err := filestore.FindBodies(cctx, dir, "wan", ts, idA); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
}

// 老的元数据行没有 req_id：读它们不出错，写回去也不多出一个键。
func TestEntryReqID(t *testing.T) {
	var old domain.Entry
	if err := json.Unmarshal([]byte(`{"ts":"2026-12-10T12:00:00Z","pool":"wan","source":"agentgateway","event":"request","status":200}`), &old); err != nil || old.ReqID != "" {
		t.Fatalf("%+v %v", old, err)
	}
	raw, _ := json.Marshal(old)
	if strings.Contains(string(raw), "req_id") {
		t.Fatalf("an entry without a req_id has one: %s", raw)
	}
	var cur domain.Entry
	_ = json.Unmarshal([]byte(`{"ts":"2026-12-10T12:00:00Z","pool":"wan","source":"agentgateway","event":"request","req_id":"`+idA+`"}`), &cur)
	if cur.ReqID != idA {
		t.Fatalf("req_id: %+v", cur)
	}
}

// not_read：网关在读请求正文之前就答复了，body_size 是 content-length 说的。
func TestFindBodiesNotRead(t *testing.T) {
	dir := writeBodies(t, "2026-12-10", bodiesLine(idA, func(m map[string]any) {
		m["req"] = map[string]any{"headers_state": "recorded", "body_state": "not_recorded", "why": "not_read", "body_size": 249}
	}))
	got, err := filestore.FindBodies(context.Background(), dir, "wan", ts, idA)
	if err != nil || got.Req.Why != domain.WhyNotRead || got.Req.BodySize == nil || *got.Req.BodySize != 249 {
		t.Fatalf("%+v %v", got.Req, err)
	}
}
