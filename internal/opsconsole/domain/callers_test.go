package domain

import (
	"fmt"
	"strings"
	"testing"
)

func callerDoc(entries string) string {
	return `{"version":1,"generated_at":"2026-12-10T08:00:00Z","callers":[` + entries + `]}`
}

const okEntry = `{"subject":"c1","name":"Shop","tenant_name":"Shop Ltd","kind":"external"}`

func TestParseCallersAccepts(t *testing.T) {
	generated, list, err := ParseCallers([]byte(callerDoc(okEntry + `,{"subject":"c2","name":"中文名","tenant_name":"","kind":"internal"}`)))
	if err != nil || len(list) != 2 || generated.Year() != 2026 || list[1].Name != "中文名" {
		t.Fatalf("%v %v %v", generated, list, err)
	}
	if _, list, err = ParseCallers([]byte(callerDoc(""))); err != nil || list == nil || len(list) != 0 {
		t.Fatalf("an empty list is fine: %v %v", list, err)
	}
}

func TestParseCallersRejects(t *testing.T) {
	many := make([]string, MaxCallers+1)
	for i := range many {
		many[i] = fmt.Sprintf(`{"subject":"c%d","name":"n","tenant_name":"t","kind":"internal"}`, i)
	}
	cases := map[string]string{
		"空":          ``,
		"不是 JSON":    `{"version":`,
		"版本不对":       `{"version":2,"generated_at":"2026-12-10T08:00:00Z","callers":[]}`,
		"没有版本":       `{"generated_at":"2026-12-10T08:00:00Z","callers":[]}`,
		"没有生成时间":     `{"version":1,"callers":[]}`,
		"生成时间不是时间":   `{"version":1,"generated_at":"yesterday","callers":[]}`,
		"没有 callers": `{"version":1,"generated_at":"2026-12-10T08:00:00Z"}`,
		"多余的字段":      `{"version":1,"generated_at":"2026-12-10T08:00:00Z","callers":[],"x":1}`,
		"项里多余的字段":    callerDoc(`{"subject":"c1","name":"n","tenant_name":"t","kind":"internal","email":"a@b"}`),
		"文档后有东西":     callerDoc("") + ` {}`,
		"主体重复":       callerDoc(okEntry + `,` + okEntry),
		"主体为空":       callerDoc(`{"subject":"","name":"n","tenant_name":"t","kind":"internal"}`),
		"主体形状错":      callerDoc(`{"subject":"a b","name":"n","tenant_name":"t","kind":"internal"}`),
		"种类不认识":      callerDoc(`{"subject":"c1","name":"n","tenant_name":"t","kind":"partner"}`),
		"没有种类":       callerDoc(`{"subject":"c1","name":"n","tenant_name":"t"}`),
		"名字为空":       callerDoc(`{"subject":"c1","name":"","tenant_name":"t","kind":"internal"}`),
		"名字超长":       callerDoc(`{"subject":"c1","name":"` + strings.Repeat("a", MaxCallerText+1) + `","tenant_name":"t","kind":"internal"}`),
		"租户名超长":      callerDoc(`{"subject":"c1","name":"n","tenant_name":"` + strings.Repeat("a", MaxCallerText+1) + `","kind":"internal"}`),
		"名字有控制字符":    callerDoc(`{"subject":"c1","name":"a\nb","tenant_name":"t","kind":"internal"}`),
		"条数超限":       callerDoc(strings.Join(many, ",")),
	}
	for name, doc := range cases {
		if _, _, err := ParseCallers([]byte(doc)); err == nil {
			t.Errorf("%s：被接受了", name)
		}
	}
	// 刚好在上限上的名字与条数是好的。
	edge := callerDoc(`{"subject":"c1","name":"` + strings.Repeat("a", MaxCallerText) + `","tenant_name":"t","kind":"internal"}`)
	if _, _, err := ParseCallers([]byte(edge)); err != nil {
		t.Errorf("上限上的名字：%v", err)
	}
	if _, list, err := ParseCallers([]byte(callerDoc(strings.Join(many[:MaxCallers], ",")))); err != nil || len(list) != MaxCallers {
		t.Errorf("上限上的条数：%v", err)
	}
}
