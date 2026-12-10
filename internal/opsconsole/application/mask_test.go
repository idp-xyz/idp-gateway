package application

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// 假的值，每个都不同，所以「输出里有没有它的一段」查得出来。字段名与形状取自 tests/integration/wanbexpress/run.py 的 parcel_body、
// tests/integration/sfintl/run.py 的 order_body 和替身应用。
const wanbBody = `{"ReferenceId":"IDPGW-20261209-3fa9c1d27b64","SellingPlatformOrder":null,"ShippingAddress":{"Company":"Quibble Haulage Limited","Street1":"17 Wattle Crescent","Street2":"Flat 9B","Street3":null,"City":"Marlborough","Province":"Wiltshire","Country":"","CountryCode":"GB","Postcode":"SN8 4QP","Contacter":"Imogen Featherstone","Tel":"07700900123","Email":"imogen.f@zmail-one.test","TaxId":"GB827364519"},"WeightInKg":1.0,"ItemDetails":[{"GoodsId":"G-1","GoodsTitle":"Kettle","DeclaredNameEn":"Kettle","DeclaredNameCn":"水壶","Quantity":2,"SalesUrl":"http://shop.example/item/zz91qk"}],"TotalValue":{"Code":"USD","Value":10.0},"Notes":"leave with neighbour at 19 Wattle Row","ProductionOrSalesCompany":{"Name":"Zephyr Sundries","USCC":"91310000MA1K5X8R2T"},"TrackingNumber":""}`

const sfBody = `{"apiUsername":"idpgw-sandbox-7k2","customerOrderNo":"IDPGW-0042","platformCode":"IDPGW","parcelInfoList":[{"amount":1.1,"cName":"孕妇上衣","name":"Maternity Shirt","quantity":1}],"receiverInfo":{"address":"广东省深圳市宝安区新安街道测试路88号","company":"Tangerine Works Co","contact":"Wilhelmina Okafor","country":"US","email":"w.okafor@zmail-two.test","phoneNo":"4155550173","postCode":"94107","regionFirst":"California","regionSecond":"San Francisco","regionThird":"SoMa","telNo":"4155550174"},"senderInfo":{"address":"Zhengxin Industrial 3rd floor","company":"Quibble Ltd","contact":"tianmeng","country":"CN","phoneNo":"13800138000","postCode":"518009","regionFirst":"GuangDong"}}`

const echoBody = `{"method":"POST","filename":"label-0042.pdf","hostname":"edge-17.internal","telemetry":{"hotel":"Grand","spans":3},"productName":"Widget","customer":{"firstName":"Anselm","lastName":"Brightwater","mobile":13912345678,"emails":["a.b@mailhost.test","c.d@mailhost.test"],"address":{"line":"5 River Row","city":"Bath"}},"ok":true,"count":3}`

// secretsOf 是一个正文里命中规则的值（解码之后）。
var wanbSecrets = []string{"Quibble Haulage Limited", "17 Wattle Crescent", "Flat 9B", "Marlborough", "Wiltshire", "SN8 4QP", "Imogen Featherstone", "07700900123",
	"imogen.f", "GB827364519", "http://shop.example/item/zz91qk", "leave with neighbour at 19 Wattle Row", "Zephyr Sundries", "91310000MA1K5X8R2T"}
var sfSecrets = []string{"idpgw-sandbox-7k2", "Tangerine Works Co", "Wilhelmina Okafor", "w.okafor", "4155550173", "4155550174", "94107", "California", "San Francisco", "SoMa",
	"Zhengxin Industrial 3rd floor", "Quibble Ltd", "tianmeng", "13800138000", "518009", "GuangDong", "新安街道测试路88号", "深圳市宝安区"}
var echoSecrets = []string{"Anselm", "Brightwater", "13912345678", "a.b", "c.d", "5 River Row", "Bath"}

func unmark(s string) string {
	return strings.NewReplacer(string(MaskStart), "", string(MaskEnd), "").Replace(s)
}

// leaks：secret 的任何一段（长度 ≥ min）出现在输出里就算漏。
func leaks(out, secret string, min int) string {
	r := []rune(secret)
	for n := min; n <= len(r); n++ {
		for i := 0; i+n <= len(r); i++ {
			if strings.Contains(out, string(r[i:i+n])) {
				return string(r[i : i+n])
			}
		}
	}
	return ""
}

func TestDisplayForms(t *testing.T) {
	cases := []struct {
		c    class
		in   string
		want string
	}{
		{classPhone, "13800138000", "138****8000"}, {classPhone, "123456789", "123****6789"}, {classPhone, "12345678", "****"}, {classPhone, "", "****"},
		{classEmail, "alice@example.com", "a***@example.com"}, {classEmail, "a@example.com", "*@example.com"}, {classEmail, "nodomain", "****"}, {classEmail, "@x.com", "****"},
		{classPerson, "Zoe Zhang", "Z****"}, {classPerson, "张三", "张****"}, {classPerson, "Z", "****"},
		{classAddress, "广东省深圳市宝安区测试路88号", "广东省****"}, {classAddress, "新疆维吾尔自治区乌鲁木齐市", "新疆维吾尔自治区****"}, {classAddress, "928 MADISON ST", "****"},
		{classOther, "Example Trading Ltd", "E****d"}, {classOther, "abcdef", "a****f"}, {classOther, "abcde", "****"}, {classHidden, "12345678901", "****"},
	}
	for _, c := range cases {
		if got := display(c.c, c.in); got != c.want {
			t.Errorf("display(%d, %q) = %q, want %q", c.c, c.in, got, c.want)
		}
	}
}

func TestFieldNameRules(t *testing.T) {
	masked := []string{"Tel", "telNo", "tel_no", "phone", "phoneNo", "mobile", "mobile_number", "Email", "e_mail", "emailAddress", "address", "addressLine1", "ipAddress",
		"Contacter", "contact", "contactName", "company", "companyName", "ProductionOrSalesCompany", "postcode", "postCode", "zipCode", "idCard", "passportNo",
		"firstName", "last_name", "recipientName", "userName", "fullName"}
	for _, k := range masked {
		if generic(k) == classNone {
			t.Errorf("%q should be a personal-data field", k)
		}
	}
	// 排除的：普通字段不能被碰上
	ordinary := []string{"filename", "hostname", "ProductName", "DeclaredNameEn", "DeclaredNameCn", "cName", "operationName", "typeName", "telemetry", "hotel", "intel",
		"smartphone", "phoneType", "phoneVerified", "addressType", "addressId", "contactId", "contactPreference", "companyId", "mobileApp", "mailbox", "GoodsTitle", "name", "ReferenceId",
		"WeightInKg", "CountryCode", "Quantity", "status", "total", "stage", "title", "description", "username_hash_count"}
	for _, k := range ordinary {
		if c := generic(k); c != classNone {
			t.Errorf("%q is an ordinary field but is caught as class %d", k, c)
		}
	}
	// 点名的在祖先之下才算
	if classify("Street1", []string{"ShippingAddress"}) != classOther || classify("Street1", nil) != classNone {
		t.Error("Street1 is personal only under ShippingAddress")
	}
	if classify("regionFirst", []string{"receiverInfo"}) != classOther || classify("regionFirst", []string{"x"}) != classNone {
		t.Error("regionFirst is personal only under receiverInfo or senderInfo")
	}
	if classify("Notes", nil) == classNone || classify("SalesUrl", nil) == classNone || classify("apiUsername", nil) == classNone {
		t.Error("Notes, SalesUrl and apiUsername are personal wherever they are")
	}
	if classify("Country", []string{"ShippingAddress"}) != classNone || classify("country", []string{"receiverInfo"}) != classNone {
		t.Error("the country is shown")
	}
}

func TestMaskCarrierBodies(t *testing.T) {
	for name, c := range map[string]struct {
		body    string
		secrets []string
		count   int
	}{
		"wanbexpress": {wanbBody, wanbSecrets, 15}, // Company Street1 Street2 City Province Postcode Contacter Tel Email TaxId SalesUrl Notes Name USCC + Street3 null 不算 → 见下
		"sfintl":      {sfBody, sfSecrets, 0},
		"stand-in":    {echoBody, echoSecrets, 0},
	} {
		m := MaskBody(c.body, "application/json", false)
		if m.Count == 0 {
			t.Fatalf("%s: nothing masked", name)
		}
		var v any
		if err := json.Unmarshal([]byte(unmark(m.Text)), &v); err != nil {
			t.Fatalf("%s: the masked body is not JSON: %v\n%s", name, err, m.Text)
		}
		for _, s := range c.secrets {
			if l := leaks(unmark(m.Text), s, 5); l != "" {
				t.Errorf("%s: %q leaks %q\n%s", name, s, l, m.Text)
			}
		}
		if !strings.Contains(m.Text, string(MaskStart)) {
			t.Errorf("%s: masked values are not marked", name)
		}
	}
	// 不该动的原样在：国家、数量、金额、商品名、ID、布尔
	m := MaskBody(wanbBody, "", false)
	for _, keep := range []string{`"CountryCode":"GB"`, `"WeightInKg":1.0`, `"GoodsTitle":"Kettle"`, `"DeclaredNameEn":"Kettle"`, `"ReferenceId":"IDPGW-20261209-3fa9c1d27b64"`, `"Quantity":2`, `"Value":10.0`, `"Street3":null`, `"Country":""`} {
		if !strings.Contains(m.Text, keep) {
			t.Errorf("wanbexpress: %s should be left as it is", keep)
		}
	}
	m = MaskBody(echoBody, "", false)
	for _, keep := range []string{`"filename":"label-0042.pdf"`, `"hostname":"edge-17.internal"`, `"telemetry":{"hotel":"Grand","spans":3}`, `"productName":"Widget"`, `"ok":true`, `"count":3`} {
		if !strings.Contains(m.Text, keep) {
			t.Errorf("stand-in: %s should be left as it is", keep)
		}
	}
	// 具体的显示
	m = MaskBody(sfBody, "", false)
	for _, want := range []string{"广东省****", "138****8000", "w***@zmail-two.test", "W****", "T****o", "415****0173"} {
		if !strings.Contains(unmark(m.Text), want) {
			t.Errorf("sfintl: expected %q in\n%s", want, unmark(m.Text))
		}
	}
}

func TestMaskOddTypes(t *testing.T) {
	// 数字的电话；数组；匹配的键下面的对象；null、布尔、空串不动也不计数
	m := MaskBody(`{"phone":13800138000,"postcode":94107,"emails":["a.b@mailhost.test"],"contact":{"name":"Ada","city":"Bath"},"mobile":null,"tel":"","email":true,"phones":["13912345678",13987654321]}`, "", false)
	out := unmark(m.Text)
	for _, want := range []string{`"phone":"138****8000"`, `"postcode":"****"`, `"emails":["a***@mailhost.test"]`, `"mobile":null`, `"tel":""`, `"email":true`, `"phones":["139****5678","139****4321"]`} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %s in %s", want, out)
		}
	}
	for _, gone := range []string{"Ada", "Bath"} {
		if strings.Contains(out, gone) {
			t.Errorf("%q under a matched key is still there: %s", gone, out)
		}
	}
	// 输入里自带的标记字符不能伪造一个「遮住」
	m = MaskBody("{\"note\":\"fake\"}", "", false)
	if strings.ContainsRune(m.Text, MaskStart) || m.Count != 0 {
		t.Errorf("a marker in the input survived: %q", m.Text)
	}
	// 转义：值里有引号和反斜杠，显示的头尾要写成合法的 JSON
	m = MaskBody(`{"company":"\"Acme\" \\ Ltd \"X\""}`, "", false)
	var v map[string]string
	if err := json.Unmarshal([]byte(unmark(m.Text)), &v); err != nil {
		t.Fatalf("escaping: %v: %s", err, m.Text)
	}
}

func TestMaskFormAndText(t *testing.T) {
	form := "warehouse=WH-3&contact_name=Wilhelmina+Okafor&receiver%5Bphone%5D=4155550173&email=w.okafor%40zmail-two.test&note=handle+with+care&qty=12"
	m := MaskBody(form, "application/x-www-form-urlencoded", false)
	out := unmark(m.Text)
	if m.Count != 3 {
		t.Fatalf("count %d: %s", m.Count, out)
	}
	for _, s := range []string{"Wilhelmina", "Okafor", "4155550173", "w.okafor"} {
		if strings.Contains(out, s) {
			t.Errorf("form leaks %q: %s", s, out)
		}
	}
	for _, keep := range []string{"warehouse=WH-3", "note=handle+with+care", "qty=12", "contact_name=W****", "receiver%5Bphone%5D=415****0173"} {
		if !strings.Contains(out, keep) {
			t.Errorf("form: expected %s in %s", keep, out)
		}
	}
	// 非 JSON、非表单：原样；8 位以上的数字串给提示，遮住的部分里的数字不算
	m = MaskBody("authorization failed, reference 20261209123456", "text/plain", false)
	if m.Text != "authorization failed, reference 20261209123456" || m.Count != 0 || !m.Digit {
		t.Errorf("text: %+v", m)
	}
	if m := MaskBody("authorization failed", "text/plain", false); m.Digit {
		t.Error("no digits, no hint")
	}
	if m := MaskBody(`{"tel":"13800138000","qty":12}`, "", false); m.Digit {
		t.Errorf("the digits are masked, there is nothing to warn about: %q", m.Text)
	}
	if m := MaskBody(`{"orderNo":"2026120912345678"}`, "", false); !m.Digit || m.Count != 0 {
		t.Errorf("an unmatched field with a long digit run should warn: %+v", m)
	}
}

// 被截的正文是这一版最容易把遮罩打穿的地方：网关把正文截到 2000 个字符，所以长的 JSON 是一段读不完的文字。
// 对每一个前缀长度（1 到全长）：命中字段的值，连续 5 个字符以上的任何一段都不许出现在遮过的输出里。
func TestEveryPrefixIsMasked(t *testing.T) {
	for name, c := range map[string]struct {
		body    string
		secrets []string
	}{"wanbexpress": {wanbBody, wanbSecrets}, "sfintl": {sfBody, sfSecrets}, "stand-in": {echoBody, echoSecrets}} {
		runes := []rune(c.body)
		for n := 1; n <= len(runes); n++ {
			prefix := string(runes[:n])
			out := unmark(MaskBody(prefix, "application/json", true).Text)
			for _, s := range c.secrets {
				// 这个前缀里这个值有没有完整的 5 个字符的一段，没有就不会漏，有才查
				if l := leaks(out, s, 5); l != "" {
					t.Fatalf("%s, cut at %d: %q leaks %q\n%s", name, n, s, l, out)
				}
			}
		}
	}
	form := "contact=Wilhelmina+Okafor&phone=4155550173&email=w.okafor%40zmail-two.test&company=Tangerine+Works+Co"
	for n := 1; n <= len(form); n++ {
		out := unmark(MaskBody(form[:n], "application/x-www-form-urlencoded", true).Text)
		for _, s := range []string{"Wilhelmina", "Okafor", "4155550173", "w.okafor", "Tangerine", "Works"} {
			if l := leaks(out, s, 5); l != "" {
				t.Fatalf("form cut at %d: %q leaks %q\n%s", n, s, l, out)
			}
		}
	}
}

// 被截的值：最后一个值读不到尽头，整个遮成 ****，不露头尾。
func TestCutValueIsFullyHidden(t *testing.T) {
	m := MaskBody(`{"tel":"138001380`, "", true)
	if unmark(m.Text) != `{"tel":"****` || m.Count != 1 {
		t.Errorf("%q %d", m.Text, m.Count)
	}
	m = MaskBody(`{"phone":1380013`, "", true)
	if !strings.Contains(unmark(m.Text), `"****"`) {
		t.Errorf("a cut number: %q", m.Text)
	}
	m = MaskBody("a=1&tel=1380013800", "", true)
	if unmark(m.Text) != "a=1&tel=****" {
		t.Errorf("a cut form pair: %q", m.Text)
	}
	m = MaskBody("a=1&tel=13800138000", "", false) // 没被截：最后一对是完整的
	if unmark(m.Text) != "a=1&tel=138****8000" {
		t.Errorf("a complete form: %q", m.Text)
	}
	// 键被截在中间：没有值，什么都不露
	if out := unmark(MaskBody(`{"Co`, "", true).Text); out != `{"Co` {
		t.Errorf("%q", out)
	}
}

// 提示只给没有规则命中的正文：遮了值的正文里有一串数字不提示。
func TestHintIsOnlyForBodiesNoRuleMatched(t *testing.T) {
	if m := MaskBody(`{"ReferenceId":"IDPGW-20261209-3fa9","tel":"13800138000"}`, "", false); !m.Digit || m.Hint() {
		t.Errorf("a masked body with a date in it: %+v", m)
	}
	if m := MaskBody(`{"orderNo":"2026120912345678"}`, "", false); !m.Hint() {
		t.Errorf("nothing matched, a long digit run: %+v", m)
	}
	if m := MaskBody("收件人：张三，电话 13800138000", "text/plain", false); !m.Hint() || m.Count != 0 {
		t.Errorf("plain text: %+v", m)
	}
	if m := MaskBody(`{"a":"b"}`, "", false); m.Hint() {
		t.Errorf("no digits: %+v", m)
	}
}

// ---- 工作包 4：大正文、分段 ----

// 各段接起来就是遮过的整份；每一段里遮住的值是完整的（起始与结束标记成对）、字符是完整的；任何一段里都没有命中字段的原值。
// 对三种真形状的正文、每一个 limit（1 到全长）和中文正文都跑。
func TestPartsOfTheMaskedBodyAddUpAndNeverCutAValueOrACharacter(t *testing.T) {
	cn := `{"receiverInfo":{"contact":"张三丰","phoneNo":"13800138000","address":"广东省深圳市宝安区新安街道测试路88号","company":"测试公司"},"备注":"这是一段中文，不命中任何规则"}`
	for name, c := range map[string]struct {
		body    string
		secrets []string
	}{"wanbexpress": {wanbBody, wanbSecrets}, "sfintl": {sfBody, sfSecrets}, "stand-in": {echoBody, echoSecrets}, "chinese": {cn, []string{"张三丰", "13800138000", "新安街道测试路88号", "测试公司"}}} {
		whole := MaskBody(c.body, "application/json", false).Text
		for limit := 1; limit <= len(whole)+1; limit++ {
			var got strings.Builder
			for off, steps := 0, 0; off >= 0; steps++ {
				if steps > len(whole)+2 {
					t.Fatalf("%s limit %d: the parts do not move forward", name, limit)
				}
				part, next := cutPart(whole, off, limit)
				if !utf8.ValidString(part) {
					t.Fatalf("%s limit %d: a part cuts a character: %q", name, limit, part)
				}
				if strings.Count(part, string(MaskStart)) != strings.Count(part, string(MaskEnd)) {
					t.Fatalf("%s limit %d: a part cuts a masked value: %q", name, limit, part)
				}
				for _, s := range c.secrets {
					if l := leaks(unmark(part), s, 5); l != "" {
						t.Fatalf("%s limit %d: a part leaks %q", name, limit, l)
					}
				}
				got.WriteString(part)
				off = next
			}
			if got.String() != whole {
				t.Fatalf("%s limit %d: the parts do not add up to the whole", name, limit)
			}
		}
	}
}

// 最坏的输入，2 MiB：嵌套两三百万层、深而窄的对象、一个键下一整个 2 MiB 的值、满是转义的字符串、几十万个键、几十万对表单。
// 扫描是线性的：每种输入都在几秒之内，并且 2 MiB 的时间不超过 256 KiB 的 40 倍（平方的话是 64 倍以上）。
func TestMaskIsLinearOnTheWorstInputs(t *testing.T) {
	const big, small = 2 << 20, 256 << 10
	inputs := map[string]func(n int) string{
		"nested arrays":          func(n int) string { return strings.Repeat("[", n) },
		"nested objects":         func(n int) string { return strings.Repeat(`{"a":`, n/5) },
		"nested under a name":    func(n int) string { return strings.Repeat(`{"contact":[`, n/12) },
		"one huge matched value": func(n int) string { return `{"Notes":"` + strings.Repeat("x", n) + `"}` },
		"escapes":                func(n int) string { return `{"company":"` + strings.Repeat(`\\u00e9\n\"`, n/10) + `"}` },
		"many keys":              func(n int) string { return "{" + strings.Repeat(`"k":1,`, n/6) + `"z":1}` },
		"many matched keys":      func(n int) string { return "[" + strings.Repeat(`{"phone":"13800138000"},`, n/24) + "{}]" },
		"deep and wide": func(n int) string {
			return strings.Repeat(`{"a":{"b":{"c":{"d":{"e":{"f":{"g":{"h":1,"contact":"x"}}}}}}}},`, n/60)
		},
		"a form of many pairs":    func(n int) string { return strings.Repeat("a=1&", n/4) + "tel=13800138000" },
		"a form with long values": func(n int) string { return "email=" + strings.Repeat("a%40", n/4) },
		"private-use characters":  func(n int) string { return `{"a":"` + strings.Repeat("", n/6) + `"}` },
		"digits":                  func(n int) string { return strings.Repeat("1", n) },
	}
	timeOf := func(in string) time.Duration {
		best := time.Hour
		for i := 0; i < 3; i++ {
			t0 := time.Now()
			MaskBody(in, "", false)
			if d := time.Since(t0); d < best {
				best = d
			}
		}
		return best
	}
	for name, gen := range inputs {
		tb, ts := timeOf(gen(big)), timeOf(gen(small))
		t.Logf("%-26s 2 MiB %8s   256 KiB %8s", name, tb.Round(time.Millisecond), ts.Round(100*time.Microsecond))
		if tb > 3*time.Second {
			t.Errorf("%s: %s for 2 MiB", name, tb)
		}
		if ts > 0 && tb > 40*ts+50*time.Millisecond {
			t.Errorf("%s: 2 MiB took %s, 256 KiB took %s: not linear", name, tb, ts)
		}
	}
}
