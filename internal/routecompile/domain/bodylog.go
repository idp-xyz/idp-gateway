package domain

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// 请求与应答的头和正文进访问日志（ADR-0033 工作包 1）。这一个文件是「哪些头算凭证」「怎么缩短」「正文怎么截」的唯一出处：
// 出站两份手写配置（deploy/providers/*/agentgateway.yaml）与入口池的配置都由编译器写出这些字段，手写的那两份靠
// internal/routecompile/application 的 golden 测试与编译器的输出逐项相等，所以它们不会各写各的。
//
// 写出来的字段（每个请求；record_bodies 为 false 的池一个都不写）：
//
//	req_id           uuid()：这个请求在 <池>/<日>.bodies.jsonl 里的编号
//	req_h, resp_h    名字不像凭证的头，每行 `名字: 值`，行与行之间一个换行，全文最多 headerPlainChars 个字符
//	req_h_masked,
//	resp_h_masked    名字像凭证的头，每行 `名字: 缩短后的值`，全文最多 headerMaskedChars 个字符
//	req_body, resp_body            正文按文本，最多 bodyCharsNarrow 个字符（见 bodyTextExpr）
//	req_body_size, resp_body_size  正文的原始字节数
//
// 为什么头是「按行的文本」而不是网关能直接写出的 JSON 映射：映射没有总长度上限（头多、值长时一行能超过 docker syslog
// 驱动一行 16384 字节的限制，整行连元数据一起丢；ADR-0033 第 19、22 条），表达式里没有办法给映射限个数。
// 先 `.map` 成字符串列表、`.join` 再 `substring` 才有一个确定的上限。重复的头在网关的映射里是数组，这里用 ", " 连成一个值。
//
// 一行最坏多长，见 WorstCaseLineBytes 与 bodylog_test.go：按 1.7.0 逐个码点量过（tests/integration/bodies/run.py --suite expressions 的 cost-table 一项重量它），
// Rust 写日志字符串时的转义花多少字节：可打印 ASCII 与拉丁字母 1 到 2，常见的汉字与别的字母 3 到 4，
// 控制字符、组合记号、没分配的码点 5 到 10。所以正文按「这段文字里最贵的字符属于哪一类」分三档，档越贵截得越短：
// 每档的最坏字节数都不超过 4000。

// 凭证头名单。名字是网关映射里的写法（一律小写）。
var (
	// CredentialHeaderExact 是点名的头（ADR-0033 决策 4）。
	CredentialHeaderExact = []string{"authorization", "proxy-authorization", "cookie", "set-cookie", "x-forwarded-access-token"}
	// CredentialHeaderFragments：名字里含其中任何一段的头也是。
	CredentialHeaderFragments = []string{"auth", "token", "secret", "credential", "passw", "signature", "session", "key", "cookie"}
	// CredentialHeaderExempt 名字里含 key 却不是密钥的头：诊断要用它（ADR-0033 决策 4）。
	CredentialHeaderExempt = []string{"idempotency-key"}
	// CredentialSchemes 是缩短时露出来的通用方案词；承运商自己的方案词（规格的 credential_scheme，如 Hc-OweDeveloper、
	// Sf-OpenApi）由出站编译时加进来，所以入口的配置里没有承运商的字样。不在名单里的，整串当不透明值，不露任何前缀。
	CredentialSchemes = []string{"Bearer", "Basic"}
	// schemeRuleHeaders 是值按「方案词 + 凭证」缩短的头；别的凭证头整串当不透明值。
	schemeRuleHeaders = []string{"authorization", "proxy-authorization"}
)

// 截断的字符数。
const (
	bodyCharsNarrow = 2000 // 档 1：可打印 ASCII、换行、制表、拉丁字母。每字符最多 2 字节
	bodyCharsWide   = 1000 // 档 2：别的字母、数字、标点、符号（汉字、西里尔、emoji）。每字符最多 4 字节
	bodyCharsOther  = 400  // 档 3：其余（控制字符、组合记号、没分配的）。每字符最多 10 字节

	headerPlainChars  = 900
	headerMaskedChars = 600

	// BodyBytesMax 是一个正文字段在日志行里最多占多少字节（三档的最坏值，都是 4000）。
	BodyBytesMax = 4000
	// OtherFieldsBytesBudget 是一行里别的字段（时间、路由、端点、方法、路径、状态、错误、对账编号……）留出的字节数：
	// 16000 减去两个方向的头与正文的最坏值、req_id 和字段名。别的字段平时约 500 字节；路径、主机、错误是调用方或上游能写长的，
	// 这些现在没有上限（ADR-0033 第 22 条的限制：超出的行 logd 记 line_split）。
	OtherFieldsBytesBudget = 1700
	// HeaderBytesMax 是一个方向的两个头字段最多占多少字节：只收可打印 ASCII，每字符最多 2 字节（引号与反斜杠要转义）。
	HeaderBytesMax = 2 * (headerPlainChars + headerMaskedChars)
)

// 档的正则（Rust regex 语法）。T2 里减掉的四个码点是 1.7.0 的 Rust 认为是字母却不打印的朝鲜文填充符（逐码点量到：
// 各占 8 字节）；换了 agentgateway 版本要重量（见 tests/integration/bodies/run.py --suite expressions）。
const (
	tierNarrowRe = `^[\x20-\x7e\t\n\r\x{a1}-\x{ac}\x{ae}-\x{2ff}]*$`
	tierWideRe   = `^[[\p{L}\p{N}\p{P}\p{S}\x20\t\n\r]--[\x{115f}\x{1160}\x{3164}\x{ffa0}]]*$`
	asciiRe      = `^[\x20-\x7e]*$`
	jwtRe        = `^eyJ[A-Za-z0-9_-]+[.][A-Za-z0-9_-]+[.][A-Za-z0-9_-]*$`
)

// BodyLogging 是写这些字段要的编译时输入。
type BodyLogging struct {
	// CredentialHeaders 是承运商规格里的 credential_header（小写；空、authorization 不算额外）。
	CredentialHeaders []string
	// ExtraSchemes 是承运商的凭证方案词（规格的 credential_scheme 去掉结尾空格）；它加进白名单。
	ExtraSchemes []string
}

// bodyLoggingFor 取出一个出站规格的输入。
func bodyLoggingFor(p ProviderSpec) BodyLogging {
	var b BodyLogging
	if h := p.CredentialHeader; h != "" && h != "authorization" {
		b.CredentialHeaders = []string{h}
	}
	if s := strings.TrimSpace(p.CredentialScheme); s != "" {
		b.ExtraSchemes = []string{s}
	}
	return b
}

// recordBodies：池里没写 record_bodies 就是开（ADR-0033 决策 9，默认开）。
func recordBodies(v *bool) bool { return v == nil || *v }

func uniqueSorted(base, extra []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range append(append([]string(nil), base...), extra...) {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// CredentialNameRegexp 是「这个头名像凭证」的正则（Rust 语法，网关里 k.matches 用）。
func (b BodyLogging) CredentialNameRegexp() string {
	exact := uniqueSorted(CredentialHeaderExact, b.CredentialHeaders)
	sort.Strings(exact)
	quoted := make([]string, 0, len(exact))
	for _, name := range exact {
		quoted = append(quoted, regexp.QuoteMeta(name))
	}
	frag := make([]string, 0, len(CredentialHeaderFragments))
	for _, f := range CredentialHeaderFragments {
		frag = append(frag, regexp.QuoteMeta(f))
	}
	return "^(?:" + strings.Join(quoted, "|") + ")$|" + strings.Join(frag, "|")
}

// IsCredentialHeader 是上面那条规则在 Go 里的样子，给测试和别的 Go 代码用；网关里跑的是 CredentialNameRegexp。
func (b BodyLogging) IsCredentialHeader(name string) bool {
	name = strings.ToLower(name)
	for _, e := range CredentialHeaderExempt {
		if name == e {
			return false
		}
	}
	return regexp.MustCompile(b.CredentialNameRegexp()).MatchString(name)
}

// celString 把文本写成 CEL 的双引号字符串：只转义反斜杠和双引号（正则里的 \p \x 要原样到正则引擎）。
func celString(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	s = strings.ReplaceAll(s, "\n", `\n`)
	return `"` + s + `"`
}

func celList(items []string) string {
	q := make([]string, len(items))
	for i, s := range items {
		q[i] = celString(s)
	}
	return "[" + strings.Join(q, ", ") + "]"
}

// celCut 把字符串表达式 s 截到 n 个字符。
func celCut(s string, n int) string {
	ns := strconv.Itoa(n)
	return `[` + s + `].map(t, size(t) > ` + ns + ` ? t.substring(0, ` + ns + `) : t)[0]`
}

// opaque 是不透明值的缩短（ADR-0033 决策 4）：小于 16 个字符只给长度；16 到 31 露最后 2 个；32 以上露最后 4 个。
// c 是已经绑定的变量名。
func celOpaque(c string) string {
	n := `string(size(` + c + `))`
	return `(size(` + c + `) < 16 ? "[hidden, len " + ` + n + ` + "]" : ` +
		`size(` + c + `) < 32 ? "****" + ` + c + `.substring(size(` + c + `) - 2) + " [len " + ` + n + ` + "]" : ` +
		`"****" + ` + c + `.substring(size(` + c + `) - 4) + " [len " + ` + n + ` + "]")`
}

// celCredential：`方案词 凭证`，方案词在白名单里才露；凭证是 JWT 时头与载荷原样、签名换成 ****，别的按不透明值。
func (b BodyLogging) celCredential(v string) string {
	schemes := celList(uniqueSorted(CredentialSchemes, b.ExtraSchemes))
	cred := v + `.substring(` + v + `.indexOf(" ") + 1)`
	sch := v + `.split(" ")[0]`
	jwt := `[` + cred + `].map(c, c.matches(` + celString(jwtRe) + `) ? c.split(".")[0] + "." + c.split(".")[1] + ".****" : ` + celOpaque("c") + `)[0]`
	return `(` + v + `.indexOf(" ") > 0 && ` + sch + ` in ` + schemes + ` ? ` + sch + ` + " " + ` + jwt + ` : ` + celOpaque(v) + `)`
}

// celCookie：名字可见，每个值按不透明值缩短。
func celCookie(v string) string {
	return v + `.split("; ").map(p, p.indexOf("=") < 0 ? "[hidden]" : p.substring(0, p.indexOf("=")) + "=" + ` +
		`[p.substring(p.indexOf("=") + 1)].map(x, ` + celOpaque("x") + `)[0]).join("; ")`
}

// headerValue 是头 k 的值，重复的头（映射里是数组）连成一个。
func headerValue(m string) string {
	return `(type(` + m + `[k]) == list ? ` + m + `[k].join(", ") : ` + m + `[k])`
}

// PlainHeadersExpr 是名字不像凭证的头，m 是 request.headers 或 response.headers。
// 值里有可打印 ASCII 之外的字符的那一行整行不收（行数没有上限，但每行都得过这一关，总长另有 headerPlainChars 的顶）。
func (b BodyLogging) PlainHeadersExpr(m string) string {
	cred := `(k != ` + celString(CredentialHeaderExempt[0]) + ` && k.matches(` + celString(b.CredentialNameRegexp()) + `))`
	lines := m + `.filterKeys(k, !` + cred + `).map(k, k + ": " + ` + headerValue(m) + `).filter(x, x.matches(` + celString(asciiRe) + `)).join("\n")`
	return celCut(lines, headerPlainChars)
}

// MaskedHeadersExpr 是名字像凭证的头，值已缩短。
func (b BodyLogging) MaskedHeadersExpr(m string) string {
	cred := `(k != ` + celString(CredentialHeaderExempt[0]) + ` && k.matches(` + celString(b.CredentialNameRegexp()) + `))`
	schemeRule := celList(uniqueSorted(schemeRuleHeaders, b.CredentialHeaders))
	value := `(k in ` + schemeRule + ` ? ` + b.celCredential("v") + ` : ` +
		`k == "cookie" || k == "set-cookie" ? ` + celCookie("v") + ` : ` + celOpaque("v") + `)`
	lines := m + `.filterKeys(k, ` + cred + `).map(k, [` + headerValue(m) + `].map(v, k + ": " + ` + value + `)[0]).filter(x, x.matches(` + celString(asciiRe) + `)).join("\n")`
	return celCut(lines, headerMaskedChars)
}

// BodyTextExpr 是正文的文本：string(body) 在 1.7.0 里有损（无效字节成 U+FFFD，控制字符写成 \u{1}），
// 所以 logd 见到 U+FFFD 或控制字符就当二进制。截的长度看这段文字里有没有贵的字符，见文件头。
func BodyTextExpr(body string) string {
	cut := func(n int) string {
		ns := strconv.Itoa(n)
		return `(size(s) > ` + ns + ` ? s.substring(0, ` + ns + `) : s)`
	}
	return `[string(` + body + `)].map(s, [` + cut(bodyCharsNarrow) + `].map(a, a.matches(` + celString(tierNarrowRe) + `) ? a : ` +
		`[` + cut(bodyCharsWide) + `].map(b, b.matches(` + celString(tierWideRe) + `) ? b : ` + cut(bodyCharsOther) + `)[0])[0])[0]`
}

// bodyLogPairs 是要加进 accessLog.add 的字段，先后固定。
func bodyLogPairs(b BodyLogging) []ypair {
	return []ypair{
		yp("req_id", ys("uuid()")),
		yp("req_h", ys(b.PlainHeadersExpr("request.headers"))),
		yp("req_h_masked", ys(b.MaskedHeadersExpr("request.headers"))),
		yp("req_body", ys(BodyTextExpr("request.body"))),
		yp("req_body_size", ys("size(request.body)")),
		yp("resp_h", ys(b.PlainHeadersExpr("response.headers"))),
		yp("resp_h_masked", ys(b.MaskedHeadersExpr("response.headers"))),
		yp("resp_body", ys(BodyTextExpr("response.body"))),
		yp("resp_body_size", ys("size(response.body)")),
	}
}

// BodyLogFields 给测试与工具：每个字段名与它的 CEL 表达式。
func BodyLogFields(b BodyLogging) map[string]string {
	out := map[string]string{}
	for _, p := range bodyLogPairs(b) {
		out[p.key] = p.val.str
	}
	return out
}
