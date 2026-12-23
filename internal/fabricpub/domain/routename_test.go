package domain

import (
	"encoding/json"
	"os"
	"testing"
)

// 向量由 mkroutes.py 生成（tests/contracts/test_route_naming.py）：两边起名不许走样。
func TestRouteNamingGoldenVectors(t *testing.T) {
	raw, err := os.ReadFile("../../../contracts/fabric/route-naming.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Vectors []struct {
			Key, Path   string
			LogicalPath *string `json:"logical_path"`
			IntentID    string  `json:"intent_id"`
			RouteID     string  `json:"route_id"`
		} `json:"vectors"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil || len(doc.Vectors) < 80 {
		t.Fatal(len(doc.Vectors), err)
	}
	for _, v := range doc.Vectors {
		logical, ok := LogicalPath(v.Path)
		if v.LogicalPath == nil {
			if ok {
				t.Errorf("%q：mkroutes 表达不了，这里给出 %q", v.Path, logical)
			}
			continue
		}
		intent, route := RouteNames(v.Key, v.Path)
		if !ok || logical != *v.LogicalPath || intent != v.IntentID || route != v.RouteID {
			t.Errorf("%s %q：%v %q %q %q，想要 %q %q %q", v.Key, v.Path, ok, logical, intent, route, *v.LogicalPath, v.IntentID, v.RouteID)
		}
	}
}
