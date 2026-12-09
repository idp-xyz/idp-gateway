package domain

import (
	"reflect"
	"strings"
	"testing"
)

const routesYAML = `
config:
  adminAddr: '127.0.0.1:15000'
gateways:
  read-back:
    port: 8444
routes:
  - name: 'shipments-get'   # a comment
    gateways: ['pool']
    matches:
      - path:
          regex: '^/v1/shipments/[A-Za-z0-9_~-][A-Za-z0-9._~-]{0,127}/items$'
        method: 'GET'
    policies:
      timeout:
        requestTimeout: '5s'
    backends:
      - host: 'api.example:443'
  - name: 'odd'
    matches:
      - path:
          regex: '^/a(b|c)$'
        method: 'POST'
  - name: 'read-back'
    gateways:
      - 'read-back'
    matches:
      - path:
          exact: '/config_dump'
        method: 'GET'
`

func TestReadRoutesReadsWhatIsThereAndLeavesTheRestEmpty(t *testing.T) {
	routes, err := ReadRoutes([]byte(routesYAML))
	if err != nil {
		t.Fatal(err)
	}
	want := []SnapshotRoute{
		{Name: "odd", Method: "POST", PathMatch: PathRegex, Path: "^/a(b|c)$"},
		{Name: "shipments-get", Method: "GET", PathMatch: PathTemplate, Path: "/v1/shipments/{*}/items", Backend: "api.example:443", Timeout: "5s"},
	}
	if !reflect.DeepEqual(routes, want) {
		t.Fatalf("got %+v", routes)
	}
}

func TestReadRoutesRefusesWhatItCannotRead(t *testing.T) {
	for name, src := range map[string]string{
		"empty":         "",
		"not a mapping": "- a\n- b\n",
		"two same name": "routes:\n  - name: 'a'\n  - name: 'a'\n",
		"no name":       "routes:\n  - matches: []\n",
		"tab":           "routes:\n\t- name: 'a'\n",
		"flow mapping":  "routes:\n  - {name: a}\n",
	} {
		if _, err := ReadRoutes([]byte(src)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if routes, err := ReadRoutes([]byte("config:\n  a: 'b'\n")); err != nil || len(routes) != 0 {
		t.Errorf("no routes key: %v %v", routes, err)
	}
}

func TestDiffRoutesNamesTheFieldsThatChanged(t *testing.T) {
	base := SnapshotRoute{Name: "x", Method: "GET", PathMatch: PathPrefix, Path: "/a", Backend: "h:1", Timeout: "5s"}
	before := []SnapshotRoute{base, {Name: "gone", Method: "GET"}, {Name: "same", Method: "GET", Path: "/s"}}
	changed := base
	changed.Method, changed.Path, changed.Backend, changed.Timeout = "POST", "/b", "h:2", "6s"
	after := []SnapshotRoute{changed, {Name: "new", Method: "GET"}, {Name: "same", Method: "GET", Path: "/s"}}
	diff := DiffRoutes(before, after)
	if len(diff.Added) != 1 || diff.Added[0].Name != "new" || len(diff.Removed) != 1 || diff.Removed[0].Name != "gone" || len(diff.Changed) != 1 {
		t.Fatalf("%+v", diff)
	}
	if got := strings.Join(diff.Changed[0].Fields, ","); got != "method,path,backend,timeout" {
		t.Errorf("fields %s", got)
	}
	if same := DiffRoutes(before, before); len(same.Added)+len(same.Removed)+len(same.Changed) != 0 || same.Added == nil || same.Removed == nil || same.Changed == nil {
		t.Errorf("no difference must be empty lists, not null: %+v", same)
	}
}
