package domain

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

// testdata/config_dump.json 是锁定的 agentgateway 1.7.0 镜像加载 tests/integration/compose 的一份
// 快照（路由 a、b）之后，经回读口读到的 /config_dump 原文。下面两个值是那套用例的
// published_digest（Python）对同一份原文算出来的：不计证书正文的，和计入证书正文的。
const (
	realDumpDigest                 = "d963105500f5d47848eae32fb9fee12652d5522e8d2ea2368f2247f3d85c4121"
	realDumpDigestWithCertificates = "80ff61229c79a6c3d642814c3ceec295a44b43be342956acb3bfbfddcfcc0019"
)

func realDump(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile("testdata/config_dump.json")
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// replaced 把 raw 里的 old 换成 new，并确认确实换了 want 处：换不到东西的测试什么也没测。
func replaced(t *testing.T, raw []byte, old, new string, want int) []byte {
	t.Helper()
	if got := bytes.Count(raw, []byte(old)); got != want {
		t.Fatalf("原文里有 %d 处 %q，预期 %d 处", got, old, want)
	}
	return bytes.ReplaceAll(raw, []byte(old), []byte(new))
}

func digest(t *testing.T, dump []byte) string {
	t.Helper()
	got, err := PublishedDigest(dump)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func canonical(t *testing.T, source string) string {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(source))
	decoder.UseNumber()
	var node any
	if err := decoder.Decode(&node); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := writeCanonical(&out, node); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// 右边一列是 Python 的 json.dumps(json.loads(左边), sort_keys=True, separators=(',', ':')) 的输出。
func TestCanonicalFormIsThePythonOne(t *testing.T) {
	for name, c := range map[string]struct{ source, want string }{
		"键排序，没有空白": {
			`{"b":1,"a":[true,false,null],"c":{"y":"x","x":"y"}}`,
			`{"a":[true,false,null],"b":1,"c":{"x":"y","y":"x"}}`,
		},
		"空的对象、数组和字符串": {
			`  { "a" : [ ] , "b" : { } , "c" : "" }  `,
			`{"a":[],"b":{},"c":""}`,
		},
		"数": {
			`[0, -0, 1, -1, 1.0, 1.50, 1e3, 1E3, 1e16, 1e15, 0.0001, 0.00001, 1.2345e-7, 123456789012345678901234567890, -0.0, 0e0, 2.5e-5, 1e22, 1.7976931348623157e308, 5e-324, 0.1, 100.0, 1E+2, 12e-1, 9007199254740993, 0.30000000000000004, 123456789.123456789, 1e-4, 9999999999999998.0, 99999999999999980.0]`,
			`[0,0,1,-1,1.0,1.5,1000.0,1000.0,1e+16,1000000000000000.0,0.0001,1e-05,1.2345e-07,123456789012345678901234567890,-0.0,0.0,2.5e-05,1e+22,1.7976931348623157e+308,5e-324,0.1,100.0,100.0,1.2,9007199254740993,0.30000000000000004,123456789.12345679,0.0001,9999999999999998.0,9.999999999999998e+16]`,
		},
		"字符串的转义": {
			`"a\"b\\c\/d\n\r\t\b\f\u0001\u001f \u007f\u00e9\u4e2d\ud83d\ude00<>&\u2028~"`,
			`"a\"b\\c/d\n\r\t\b\f\u0001\u001f \u007f\u00e9\u4e2d\ud83d\ude00<>&\u2028~"`,
		},
		"键按码点排序": {
			`{"\u00e9":1,"z":2,"a":3,"\u4e2d":4,"A":5,"\ud83d\ude00":6,"":7,"a b":8,"a\u0000":9}`,
			`{"":7,"A":5,"a":3,"a\u0000":9,"a b":8,"z":2,"\u00e9":1,"\u4e2d":4,"\ud83d\ude00":6}`,
		},
	} {
		if got := canonical(t, c.source); got != c.want {
			t.Errorf("%s:\n得到 %s\n应为 %s", name, got, c.want)
		}
	}
}

func TestPublishedDigestOfARealDumpIsTheOneTheSuitesCompute(t *testing.T) {
	raw := realDump(t)
	if got := digest(t, raw); got != realDumpDigest {
		t.Fatalf("得到 %s，Python 算的是 %s", got, realDumpDigest)
	}

	// 证书正文留着时，规范形式也与 Python 的逐字节相同：这份原文里有带换行的长字符串。
	document, err := decodeObject(raw)
	if err != nil {
		t.Fatal(err)
	}
	delete(document, settingsSection)
	var out bytes.Buffer
	if err := writeCanonical(&out, document); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(out.Bytes())
	if got := hex.EncodeToString(sum[:]); got != realDumpDigestWithCertificates {
		t.Fatalf("计入证书正文：得到 %s，Python 算的是 %s", got, realDumpDigestWithCertificates)
	}
}

func TestPublishedDigestIgnoresWhatDoesNotComeFromTheSnapshot(t *testing.T) {
	raw := realDump(t)

	// 换一种写法：键的顺序和空白都变了。
	var generic any
	if err := json.Unmarshal(raw, &generic); err != nil {
		t.Fatal(err)
	}
	compact, err := json.Marshal(generic)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(compact, raw) {
		t.Fatal("重新写出来的和原文一样，这一项什么也没测")
	}
	if got := digest(t, compact); got != realDumpDigest {
		t.Errorf("换了键的顺序和空白，摘要变了：%s", got)
	}

	// 启动设置：随环境变的和不随环境变的，都不在摘要里。
	settings := replaced(t, raw, `"terminationMaxDeadline": "45s"`, `"terminationMaxDeadline": "46s"`, 1)
	settings = replaced(t, settings, `"numWorkerThreads": 20`, `"numWorkerThreads": 4`, 1)
	settings = replaced(t, settings, `"ip": "10.255.255.254"`, `"ip": "127.0.0.11"`, 1)
	if got := digest(t, settings); got != realDumpDigest {
		t.Errorf("只改了 config 段，摘要变了：%s", got)
	}

	// 证书正文：另一套证书，摘要不变。
	certificates := replaced(t, raw, `-----BEGIN CERTIFICATE-----\nMIIB`, `-----BEGIN CERTIFICATE-----\nXXXX`, 2)
	if got := digest(t, certificates); got != realDumpDigest {
		t.Errorf("只换了证书正文，摘要变了：%s", got)
	}
}

func TestCertificatesAreRecognisedByTheirHeader(t *testing.T) {
	dump := func(root string) []byte {
		encoded, err := json.Marshal(map[string]any{"policies": []any{map[string]any{"root": root, "name": "p"}}})
		if err != nil {
			t.Fatal(err)
		}
		return encoded
	}
	reference := digest(t, dump("-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n"))
	for name, c := range map[string]struct {
		root string
		same bool
	}{
		"另一张证书":        {"-----BEGIN CERTIFICATE-----\nBBBB\n-----END CERTIFICATE-----\n", true},
		"前面有空白的证书":     {"\n \t\r-----BEGIN CERTIFICATE-----\nCCCC\n-----END CERTIFICATE-----\n", true},
		"两张证书接在一起":     {"-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n-----BEGIN CERTIFICATE-----\nDDDD\n-----END CERTIFICATE-----\n", true},
		"证书头不在开头":      {"see -----BEGIN CERTIFICATE-----\nAAAA", false},
		"一个文件名":        {"tls/ca.crt", false},
		"占位本身之外的别的字符串": {"<certificate> ", false},
	} {
		if got := digest(t, dump(c.root)); (got == reference) != c.same {
			t.Errorf("%s：与参照相同=%t，应为 %t", name, got == reference, c.same)
		}
	}
}

func TestPublishedDigestSeesEverythingThatDoes(t *testing.T) {
	raw := realDump(t)
	for name, changed := range map[string][]byte{
		"一条路由的主机名":   replaced(t, raw, `"b.test"`, `"c.test"`, 1),
		"一条路由的后端":    replaced(t, raw, `"inlineBackend": "echo:8000"`, `"inlineBackend": "echo:8001"`, 1),
		"回读口放行谁":     replaced(t, raw, `spiffe://idp.test/gateway-control/publisher`, `spiffe://idp.test/apps/parcel-service`, 1),
		"验证对端证书用的名字": replaced(t, raw, `"hostname": "gatekeeper.idp.test"`, `"hostname": "other.idp.test"`, 1),
		"网关的版本":      replaced(t, raw, `"version": "1.7.0"`, `"version": "1.7.1"`, 1),
		"多出一个顶层的段":   replaced(t, raw, `"workloads": [],`, `"workloads": [], "extra": {},`, 1),
		// 不是证书的长字符串不会被当成证书换掉。
		"以别的 PEM 头开始的字符串": replaced(t, raw, `-----BEGIN CERTIFICATE-----\nMIIBi`, `-----BEGIN PUBLIC KEY-----\nMIIBi`, 1),
	} {
		if got := digest(t, changed); got == realDumpDigest {
			t.Errorf("%s 变了，摘要没有变", name)
		}
	}
}

func TestPublishedDigestRefusesWhatIsNotADump(t *testing.T) {
	for name, dump := range map[string]string{
		"空的":          ``,
		"不是 JSON":     `routes: []`,
		"是数组":         `[]`,
		"是字符串":        `"dump"`,
		"后面还有东西":      `{"routes":{}} {"routes":{}}`,
		"后面有不成文的东西":   `{"routes":{}} trailing`,
		"截断的":         `{"routes":{"a":`,
		"大到装不下的数":     `{"routes":{"weight":1e999}}`,
		"config 段也截断": `{"config":{"a":1`,
	} {
		if got, err := PublishedDigest([]byte(dump)); err == nil {
			t.Errorf("%s：算出了摘要 %s", name, got)
		}
	}
	// 对照：最小的合法输入。
	if _, err := PublishedDigest([]byte(`{}`)); err != nil {
		t.Fatal(err)
	}
}

func TestStartupSettingsOfARealDump(t *testing.T) {
	raw := realDump(t)
	settings, err := StartupSettings(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(settings) != 31 || settings["terminationMaxDeadline"] != `"45s"` || settings["storage"] != `{"mode":"readOnly"}` {
		t.Fatalf("%d 项；terminationMaxDeadline=%s storage=%s", len(settings), settings["terminationMaxDeadline"], settings["storage"])
	}
	if differing := settings.Differing(settings); len(differing) != 0 {
		t.Fatalf("和自己比出了不同：%v", differing)
	}

	// 只差随环境变的几项：同一份快照在另一个地方加载就是这样。
	elsewhere := replaced(t, raw, `"numWorkerThreads": 20`, `"numWorkerThreads": 4`, 1)
	elsewhere = replaced(t, elsewhere, `"ip": "10.255.255.254"`, `"ip": "127.0.0.11"`, 1)
	elsewhere = replaced(t, elsewhere, `"terminationMaxDeadline": "45s"`, `"terminationMaxDeadline": "5s"`, 1)
	other, err := StartupSettings(elsewhere)
	if err != nil {
		t.Fatal(err)
	}
	if settings["dns"] == other["dns"] || settings["numWorkerThreads"] == other["numWorkerThreads"] || settings[drainDeadline] == other[drainDeadline] {
		t.Fatal("这几项没有改到，下面的断言什么也没测")
	}
	if differing := settings.Differing(other); len(differing) != 0 {
		t.Errorf("随环境变的项被算成了不同：%v", differing)
	}

	// 快照改了启动设置。
	tuned, err := StartupSettings(replaced(t, elsewhere, `"terminationMinDeadline": "0s"`, `"terminationMinDeadline": "1s"`, 1))
	if err != nil {
		t.Fatal(err)
	}
	if differing := settings.Differing(tuned); !reflect.DeepEqual(differing, []string{"terminationMinDeadline"}) {
		t.Errorf("得到 %v", differing)
	}
	if differing := tuned.Differing(settings); !reflect.DeepEqual(differing, []string{"terminationMinDeadline"}) {
		t.Errorf("反过来比得到 %v", differing)
	}
}

func TestSettingsDiffering(t *testing.T) {
	a := Settings{"adminAddr": `"127.0.0.1:15000"`, "storage": `{"mode":"readOnly"}`, "dns": `1`, "onlyHere": `true`}
	b := Settings{"adminAddr": `"0.0.0.0:15000"`, "storage": `{"mode":"readOnly"}`, "dns": `2`, "onlyThere": `true`, "numWorkerThreads": `4`}
	want := []string{"adminAddr", "onlyHere", "onlyThere"}
	if got := a.Differing(b); !reflect.DeepEqual(got, want) {
		t.Errorf("得到 %v，应为 %v", got, want)
	}
	if got := b.Differing(a); !reflect.DeepEqual(got, want) {
		t.Errorf("反过来比得到 %v，应为 %v", got, want)
	}
	if got := (Settings{}).Differing(nil); len(got) != 0 {
		t.Errorf("两份空的比出了 %v", got)
	}
}

func TestStartupSettingsOfOtherInputs(t *testing.T) {
	if settings, err := StartupSettings([]byte(`{"routes":{}}`)); err != nil || len(settings) != 0 {
		t.Errorf("没有 config 段：%v, %v", settings, err)
	}
	// 值用规范形式比：写法不同、内容相同的不算不同。
	a, err := StartupSettings([]byte(`{"config":{"limits":{"b":1.0,"a":[1,2]}}}`))
	if err != nil {
		t.Fatal(err)
	}
	b, err := StartupSettings([]byte(`{"config": {"limits": {"a": [1, 2], "b": 1.00}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if differing := a.Differing(b); len(differing) != 0 {
		t.Errorf("只是写法不同：%v", differing)
	}
	for name, dump := range map[string]string{
		"不是 JSON":        `config: {}`,
		"config 不是对象":    `{"config":[]}`,
		"config 里有装不下的数": `{"config":{"a":1e999}}`,
	} {
		if settings, err := StartupSettings([]byte(dump)); err == nil {
			t.Errorf("%s：得到了 %v", name, settings)
		}
	}
}

// 网关列出一份 JWKS 的各把密钥的顺序每次加载都可能不同（锁定的 1.7.0，2026-11-19 见到），所以摘要与
// policies[*].policy.traffic.jwtAuth.providers[*].keys 里元素的顺序无关；只有这一个列表如此。
func jwksDump(keys string, routes string) []byte {
	return []byte(`{"policies":[{"key":"gateway/t/0","policy":{"traffic":{"phase":"gateway","jwtAuth":{"mode":"strict",` +
		`"providers":[{"issuer":"i"` + keys + `}]}}}}],"binds":[{"routes":` + routes + `}]}`)
}

func TestPublishedDigestIsIndependentOfTheOrderOfTheJWKSKeys(t *testing.T) {
	const routes = `["a","b"]`
	two := digest(t, jwksDump(`,"keys":["k1","k2"]`, routes))
	three := digest(t, jwksDump(`,"keys":["k1","k2","k3"]`, routes))
	for name, keys := range map[string]string{
		"两把，换了顺序":  `,"keys":["k2","k1"]`,
		"三把，另一种顺序": `,"keys":["k3","k1","k2"]`,
		"三把，再一种顺序": `,"keys":["k2","k3","k1"]`,
	} {
		want := two
		if strings.Contains(keys, "k3") {
			want = three
		}
		if got := digest(t, jwksDump(keys, routes)); got != want {
			t.Errorf("%s：摘要变了", name)
		}
	}
	if two == three {
		t.Error("多了一把密钥，摘要没有变")
	}
	for name, keys := range map[string]string{
		"换了一把":  `,"keys":["k1","k9"]`,
		"少了一把":  `,"keys":["k1"]`,
		"多了一把":  `,"keys":["k1","k2","k2"]`,
		"另一个名字": `,"keys":["k1","K2"]`,
	} {
		if got := digest(t, jwksDump(keys, routes)); got == two {
			t.Errorf("%s：摘要没有变", name)
		}
	}
}

func TestOnlyTheJWKSKeyListIsOrderInsensitive(t *testing.T) {
	keys := `,"keys":["k1","k2"]`
	if digest(t, jwksDump(keys, `["a","b"]`)) == digest(t, jwksDump(keys, `["b","a"]`)) {
		t.Error("路由的顺序换了，摘要没有变")
	}
	// 别处同名的 keys 也不排序：不在 policies[*].policy.traffic.jwtAuth.providers[*] 这条路径上。
	other := func(keys string) []byte {
		return []byte(`{"policies":[{"policy":{"traffic":{"other":{"providers":[{"keys":` + keys + `}]}}}}]}`)
	}
	if digest(t, other(`["k1","k2"]`)) == digest(t, other(`["k2","k1"]`)) {
		t.Error("路径之外的 keys 列表的顺序换了，摘要没有变")
	}
	// 一个 provider 里的 keys 换顺序，不影响别的 provider；providers 本身的顺序有意义。
	pair := func(first, second string) []byte {
		return []byte(`{"policies":[{"policy":{"traffic":{"jwtAuth":{"providers":[{"issuer":"x","keys":` + first + `},{"issuer":"y","keys":` + second + `}]}}}}]}`)
	}
	if digest(t, pair(`["a","b"]`, `["c","d"]`)) != digest(t, pair(`["b","a"]`, `["d","c"]`)) {
		t.Error("每个 provider 的 keys 应各自排序")
	}
	if digest(t, pair(`["a","b"]`, `["c","d"]`)) == digest(t, pair(`["c","d"]`, `["a","b"]`)) {
		t.Error("两个 provider 的顺序换了，摘要没有变")
	}
}

// 没有这个列表、或只有一个元素时，摘要与加排序之前逐字节相同。下面三个值是修之前的代码对同样的原文算出来的
// （2026-11-19），已经在用的池的记录因此不受影响；两把已是升序的，也与之前相同。
func TestPublishedDigestIsUnchangedWhereTheSortDoesNothing(t *testing.T) {
	const routes = `["a","b"]`
	for name, c := range map[string]struct{ keys, want string }{
		"没有 keys":  {``, "049fbd27a980db249301ebce7b62dada57099ed3c07bfcd2d0e463e1194eaddd"},
		"一把":       {`,"keys":["k1"]`, "c21ae1259d514379b37b28e058b18cbae3d1a11c60386ecdf69ecd188d19d3fe"},
		"两把，已经是升序": {`,"keys":["k1","k2"]`, "8632016949035bdd07e779b4be4dc13033088658db9a9c3a22fb5646eb5e2b18"},
	} {
		if got := digest(t, jwksDump(c.keys, routes)); got != c.want {
			t.Errorf("%s：得到 %s，修之前是 %s", name, got, c.want)
		}
	}
	// 修之前的代码对降序的两把给出的是另一个值；修之后与升序的相同。
	const beforeDescending = "7613490f6f51146cc92109902744e36b7a9c0b5dc751c60ddc91b823786d1412"
	got := digest(t, jwksDump(`,"keys":["k2","k1"]`, routes))
	if got == beforeDescending || got != "8632016949035bdd07e779b4be4dc13033088658db9a9c3a22fb5646eb5e2b18" {
		t.Errorf("降序的两把：得到 %s", got)
	}
}

// 路由级的 jwtAuth（入口编译器发的）在导出里的位置：
// binds[*].listeners.<监听器名>.routes.<路由名>.inlinePolicies[*].jwtAuth.providers[*].keys。
// 2026-12-02 在锁定的 1.7.0 上见到同一次加载里两条路由列出的顺序不同。listeners 与 routes 是按名字的对象，
// binds 与 inlinePolicies 是列表。
func inlineDump(first, second string) []byte {
	route := func(name, keys string) string {
		return `"` + name + `":{"name":"` + name + `","inlinePolicies":[{"transformation":{}},` +
			`{"jwtAuth":{"mode":"strict","providers":[{"issuer":"i","keys":` + keys + `}]}}]}`
	}
	return []byte(`{"binds":[{"listeners":{"gateway/l":{"routes":{` + route("r1", first) + `,` + route("r2", second) + `}}}}]}`)
}

func TestPublishedDigestIsIndependentOfTheOrderOfTheRouteLevelJWKSKeys(t *testing.T) {
	want := digest(t, inlineDump(`["kid-a","kid-b","kid-c"]`, `["kid-a","kid-b","kid-c"]`))
	// 2026-12-02 实测的两种顺序落在两条路由上。
	for name, c := range map[string][2]string{
		"实测的两条路由":  {`["kid-a","kid-b","kid-c"]`, `["kid-c","kid-a","kid-b"]`},
		"两条都换了":    {`["kid-c","kid-b","kid-a"]`, `["kid-b","kid-c","kid-a"]`},
		"反过来的两条路由": {`["kid-c","kid-a","kid-b"]`, `["kid-a","kid-b","kid-c"]`},
	} {
		if got := digest(t, inlineDump(c[0], c[1])); got != want {
			t.Errorf("%s：摘要变了", name)
		}
	}
	for name, c := range map[string][2]string{
		"换了一个 kid":  {`["kid-a","kid-b","kid-x"]`, `["kid-a","kid-b","kid-c"]`},
		"少了一个 kid":  {`["kid-a","kid-b"]`, `["kid-a","kid-b","kid-c"]`},
		"另一条换了 kid": {`["kid-a","kid-b","kid-c"]`, `["kid-a","kid-b","kid-y"]`},
	} {
		if got := digest(t, inlineDump(c[0], c[1])); got == want {
			t.Errorf("%s：摘要没有变", name)
		}
	}
}

func TestPublishedDigestRouteLevelSortLeavesEverythingElseInOrder(t *testing.T) {
	// 一个元素的列表原样。
	if digest(t, inlineDump(`["k1"]`, `["k1"]`)) == digest(t, inlineDump(`["k2"]`, `["k1"]`)) {
		t.Error("一个元素的 keys 被动了")
	}
	// 排序只动 keys：路由的顺序、inlinePolicies 的顺序、providers 的顺序都有意义。
	policy := func(issuer string) string {
		return `{"jwtAuth":{"providers":[{"issuer":"` + issuer + `","keys":["b","a"]}]}}`
	}
	withInline := func(items ...string) []byte {
		return []byte(`{"binds":[{"listeners":{"l":{"routes":{"r":{"inlinePolicies":[` + strings.Join(items, ",") + `]}}}}}]}`)
	}
	if digest(t, withInline(`{"x":1}`, policy("p"))) == digest(t, withInline(policy("p"), `{"x":1}`)) {
		t.Error("inlinePolicies 的顺序换了，摘要没有变")
	}
	providers := func(first, second string) []byte {
		return []byte(`{"binds":[{"listeners":{"l":{"routes":{"r":{"inlinePolicies":[{"jwtAuth":{"providers":[` +
			`{"issuer":"x","keys":` + first + `},{"issuer":"y","keys":` + second + `}]}}]}}}}}]}`)
	}
	if digest(t, providers(`["a","b"]`, `["c","d"]`)) != digest(t, providers(`["b","a"]`, `["d","c"]`)) {
		t.Error("每个 provider 的 keys 应各自排序")
	}
	if digest(t, providers(`["a","b"]`, `["c","d"]`)) == digest(t, providers(`["c","d"]`, `["a","b"]`)) {
		t.Error("providers 的顺序换了，摘要没有变")
	}
	// 路由是按名字的对象，顺序无从谈起（JSON 对象的键序规范形式里已排）；列表形式的 routes 不在这条路径上，keys 不排序。
	asList := func(keys string) []byte {
		return []byte(`{"binds":[{"listeners":{"l":{"routes":[{"inlinePolicies":[{"jwtAuth":{"providers":[{"keys":` + keys + `}]}}]}]}}}]}`)
	}
	if digest(t, asList(`["a","b"]`)) == digest(t, asList(`["b","a"]`)) {
		t.Error("routes 不是对象时，keys 不应被排序")
	}
	// 路径之外的同名 keys 不排序。
	other := func(keys string) []byte {
		return []byte(`{"binds":[{"listeners":{"l":{"routes":{"r":{"inlinePolicies":[{"other":{"providers":[{"keys":` + keys + `}]}}]}}}}}]}`)
	}
	if digest(t, other(`["a","b"]`)) == digest(t, other(`["b","a"]`)) {
		t.Error("路径之外的 keys 列表被排序了")
	}
}

func TestPublishedDigestRouteLevelSortIgnoresUnexpectedShapes(t *testing.T) {
	for name, dump := range map[string]string{
		"binds 不是列表":            `{"binds":{"x":1}}`,
		"bind 不是对象":             `{"binds":["x",null,3]}`,
		"listeners 是列表":         `{"binds":[{"listeners":[1]}]}`,
		"listener 不是对象":         `{"binds":[{"listeners":{"l":"x"}}]}`,
		"routes 是字符串":           `{"binds":[{"listeners":{"l":{"routes":"x"}}}]}`,
		"route 不是对象":            `{"binds":[{"listeners":{"l":{"routes":{"r":[1]}}}}]}`,
		"inlinePolicies 是对象":    `{"binds":[{"listeners":{"l":{"routes":{"r":{"inlinePolicies":{"jwtAuth":1}}}}}}]}`,
		"inlinePolicies 元素不是对象": `{"binds":[{"listeners":{"l":{"routes":{"r":{"inlinePolicies":[1,null]}}}}}]}`,
		"jwtAuth 是字符串":          `{"binds":[{"listeners":{"l":{"routes":{"r":{"inlinePolicies":[{"jwtAuth":"x"}]}}}}}]}`,
		"providers 是对象":         `{"binds":[{"listeners":{"l":{"routes":{"r":{"inlinePolicies":[{"jwtAuth":{"providers":{}}}]}}}}}]}`,
		"provider 不是对象":         `{"binds":[{"listeners":{"l":{"routes":{"r":{"inlinePolicies":[{"jwtAuth":{"providers":["x"]}}]}}}}}]}`,
		"keys 是字符串":             `{"binds":[{"listeners":{"l":{"routes":{"r":{"inlinePolicies":[{"jwtAuth":{"providers":[{"keys":"b,a"}]}}]}}}}}]}`,
	} {
		first := digest(t, []byte(dump))
		if first == "" || first != digest(t, []byte(dump)) {
			t.Errorf("%s：摘要不稳定", name)
		}
	}
	// 类型不对的 keys 原样进摘要：换内容就变。
	keys := func(text string) []byte {
		return []byte(`{"binds":[{"listeners":{"l":{"routes":{"r":{"inlinePolicies":[{"jwtAuth":{"providers":[{"keys":` + text + `}]}}]}}}}}]}`)
	}
	if digest(t, keys(`"b,a"`)) == digest(t, keys(`"a,b"`)) {
		t.Error("keys 不是列表时不应被动")
	}
}

func TestPublishedDigestSortsBothJWKSKeyPositionsInOneDump(t *testing.T) {
	dump := func(listenerKeys, routeKeys string) []byte {
		return []byte(`{"policies":[{"policy":{"traffic":{"jwtAuth":{"providers":[{"issuer":"i","keys":` + listenerKeys + `}]}}}}],` +
			`"binds":[{"listeners":{"l":{"routes":{"r":{"inlinePolicies":[{"jwtAuth":{"providers":[{"issuer":"i","keys":` + routeKeys + `}]}}]}}}}}]}`)
	}
	want := digest(t, dump(`["a","b","c"]`, `["a","b","c"]`))
	if got := digest(t, dump(`["c","a","b"]`, `["b","c","a"]`)); got != want {
		t.Error("两处同时换了顺序，摘要变了")
	}
	if got := digest(t, dump(`["a","b","c"]`, `["a","b","d"]`)); got == want {
		t.Error("路由级的 kid 变了，摘要没有变")
	}
	if got := digest(t, dump(`["a","b","d"]`, `["a","b","c"]`)); got == want {
		t.Error("监听器级的 kid 变了，摘要没有变")
	}
}

// 网关把 accessLog.remove 当集合，每次加载列出的顺序都可能不同（2026-12-10 宿主机上入口池的 OTLP 配置因此发布失败两次）。
func TestPublishedDigestDoesNotDependOnTheOrderOfTheAccessLogRemoveList(t *testing.T) {
	dump := func(remove string) []byte {
		return []byte(`{"config":{},"policies":[{"policy":{"frontend":{"accessLog":{"remove":` + remove + `,"add":{"k":"v"}}}}}]}`)
	}
	a, err := PublishedDigest(dump(`["http.path","url.query"]`))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := PublishedDigest(dump(`["url.query","http.path"]`))
	if a != b {
		t.Fatalf("order changed the digest: %s %s", a, b)
	}
	// 内容变了仍然看得见；不是字符串的列表不动。
	if c, _ := PublishedDigest(dump(`["http.path"]`)); c == a {
		t.Fatal("a different set must give a different digest")
	}
	x, _ := PublishedDigest(dump(`[1,"a"]`))
	y, _ := PublishedDigest(dump(`["a",1]`))
	if x == y {
		t.Fatal("a list that is not all strings is left as it is")
	}
}
