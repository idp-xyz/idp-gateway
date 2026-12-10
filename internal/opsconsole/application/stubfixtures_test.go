package application

import (
	"encoding/json"
	"os"
	"testing"
)

// 浏览器测试的替身（console/tests/stub）不自己遮个人信息：fixtures.json 里的 request_bodies 存着整份正文（whole）和操作员
// 默认得到的遮过的样子（cases）。后者必须就是真的遮罩给出的，不然替身教给页面的是编出来的形状。
// STUB_DUMP=<文件> 时不比较，把按真遮罩算出的结果写到文件里，gen_fixtures 据此写 fixtures.json。
func TestStubFixturesAreWhatTheMaskerGives(t *testing.T) {
	raw, err := os.ReadFile("../../../console/tests/stub/fixtures.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		RB struct {
			Cases map[string]struct {
				State string                     `json:"state"`
				Req   map[string]json.RawMessage `json:"req"`
				Resp  map[string]json.RawMessage `json:"resp"`
			} `json:"cases"`
			Whole map[string]string `json:"whole"`
		} `json:"request_bodies"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	type view struct {
		Body   string `json:"body"`
		Masked bool   `json:"masked"`
		Count  int    `json:"count"`
		Digit  bool   `json:"digit"`
	}
	dump := map[string]view{}
	for rid, c := range f.RB.Cases {
		if c.State != "ok" {
			continue
		}
		for name, side := range map[string]map[string]json.RawMessage{"req": c.Req, "resp": c.Resp} {
			whole, ok := f.RB.Whole[rid+":"+name]
			if !ok {
				continue
			}
			var headers map[string]any
			_ = json.Unmarshal(side["headers"], &headers)
			var truncated bool
			_ = json.Unmarshal(side["body_truncated"], &truncated)
			m := MaskBody(whole, contentTypeOf(headers), truncated)
			dump[rid+":"+name] = view{m.Text, m.Count > 0, m.Count, m.Hint()}
		}
	}
	if path := os.Getenv("STUB_DUMP"); path != "" {
		out, _ := json.Marshal(dump)
		if err := os.WriteFile(path, out, 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	for key, want := range dump {
		rid, name := key[:len(key)-len(key[lastColon(key):])], key[lastColon(key)+1:]
		side := f.RB.Cases[rid].Req
		if name == "resp" {
			side = f.RB.Cases[rid].Resp
		}
		var body string
		var masked bool
		var count int
		var digit bool
		_ = json.Unmarshal(side["body"], &body)
		_ = json.Unmarshal(side["body_masked"], &masked)
		_ = json.Unmarshal(side["masked_count"], &count)
		_ = json.Unmarshal(side["digit_hint"], &digit)
		if body != want.Body || masked != want.Masked || count != want.Count || digit != want.Digit {
			t.Errorf("%s: the stub's view is not the masker's (run STUB_DUMP and gen_fixtures again)\nstub:   %q\nmasker: %q", key, body, want.Body)
		}
	}
	if len(dump) < 8 {
		t.Errorf("only %d recorded bodies in the stub", len(dump))
	}
}

func lastColon(s string) int {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == ':' {
			return i
		}
	}
	return -1
}
