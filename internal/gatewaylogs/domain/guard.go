package domain

import (
	"regexp"
	"strings"
)

// Guard 数落盘前做的两样改动。它们是 ADR-0029 与 ADR-0031 的"再守一次"：上游（网关的 accessLog.remove、
// 各服务的日志只写那几个值）已经不该让这些东西到这里；到了这里，就不许进文件。
type Guard struct {
	// QueryCut：有几个路径值里的 "?" 和它之后的部分被切掉了。它不该不是 0：网关的 remove 配置丢了，才会有。
	QueryCut int
	// Redacted：有几处看着像令牌或私钥的内容被换成了占位。
	Redacted int
}

const (
	redactedJWT    = "[redacted:jwt]"
	redactedBearer = "[redacted:bearer]"
	redactedPEM    = "[redacted:pem]"
)

// 三种认得出来的东西，都是换掉，不是整行丢：丢整行，请求记录就少了一条，而其余字段本来没有问题。
//   - JWT：三段 base64url，头部以 eyJ 开头（{"）。网关的路径里可能有人把令牌贴了进去（量到：路径里的令牌原样出现在 404 的访问行里）。
//   - "Bearer " 后面跟着的一段：不透明的令牌认不出形状，只认前缀。
//   - -----BEGIN：PEM 块，从标记起到这个值的结尾都换掉。
//
// 认不出的：没有 "Bearer" 前缀的不透明令牌，Hc-OweDeveloper 那种自定义头的值。这些在 logd 收到的几个字段里本来也不出现，
// 守卫是兜底，不是证明。
var (
	jwtShape    = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]{4,}(?:\.[A-Za-z0-9_-]*)?`)
	bearerShape = regexp.MustCompile(`(?i)\bbearer[ \t]+[A-Za-z0-9._~+/=-]{8,}`)
)

// Text 守一个普通字符串值。
func (g *Guard) Text(s string) string {
	if s == "" {
		return s
	}
	if at := strings.Index(s, "-----BEGIN"); at >= 0 {
		g.Redacted++
		s = s[:at] + redactedPEM
	}
	if jwtShape.MatchString(s) {
		g.Redacted++
		s = jwtShape.ReplaceAllString(s, redactedJWT)
	}
	if bearerShape.MatchString(s) {
		g.Redacted++
		s = bearerShape.ReplaceAllString(s, redactedBearer)
	}
	return s
}

// Path 守一个路径值：先切掉 "?" 起的部分，再当普通字符串守。
// 切的是第一个 "?"：路径里被编码的 %3F 不是查询串，不动。
func (g *Guard) Path(s string) string {
	if at := strings.IndexByte(s, '?'); at >= 0 {
		g.QueryCut++
		s = s[:at]
	}
	return g.Text(s)
}

// ---- ADR-0033 决策 5：头与正文再扫一遍 ----
//
// 头和正文是别人写的，里面什么都可能有：调用方的令牌、承运商回显的 Authorization、被贴进正文的 JWT。网关在表达式里
// 已经把名字像凭证的头缩短了（第一层）；这里是第二层，认得出形状的才换，认不出的不碰，所以它不是证明。
// 与 Text 不同的两点：
//   - 头与正文里的 JWT 保留头和载荷、只把签名换成 ****（决策 5「只留头和载荷」；控制台要读 sub、tenant_id、jti）；
//     Text 管的是路径之类的短字段，整个 JWT 换成占位。
//   - 网关缩短过的值（`Bearer eyJ….eyJ….****`、`Hc-OweDeveloper ****3256 [len 49]`）原样放过，不当成泄漏。
//
// 一律是「换成占位并计数」，不拒绝整个值：丢掉整个正文，请求记录就少了一块，而其余的字没有问题。所以 body 的 why 码
// guard（契约里留着的）这一版 logd 不会写出来。
const (
	redactedCarrier = "[redacted:carrier]"
	redactedSigMark = "****"
)

var (
	// 承运商凭证的两种形状：方案词、空格、三段用分号隔开的 token 字符（不含引号、括号，免得吞掉 JSON 的收尾；万邦：账号;令牌;随机数；顺丰：appKey;访问令牌;AES 密钥）。
	carrierShape = regexp.MustCompile(`\b(?:Hc-OweDeveloper|Sf-OpenApi)[ \t]+[A-Za-z0-9._~+/=:-]+;[A-Za-z0-9._~+/=:-]+;[A-Za-z0-9._~+/=:-]+`)
	// 带签名的 JWT：头、载荷各 4 个以上字符，签名至少 8 个。已经缩短过的（签名是 ****）不匹配。
	jwtSigned = regexp.MustCompile(`(eyJ[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]{4,})\.[A-Za-z0-9_-]{8,}`)
)

// Body 守一段头值或正文。返回换过之后的文字。
func (g *Guard) Body(s string) string {
	if s == "" {
		return s
	}
	if at := strings.Index(s, "-----BEGIN"); at >= 0 {
		g.Redacted++
		s = s[:at] + redactedPEM
	}
	if carrierShape.MatchString(s) {
		g.Redacted++
		s = carrierShape.ReplaceAllStringFunc(s, func(m string) string {
			return m[:strings.IndexAny(m, " \t")] + " " + redactedCarrier
		})
	}
	if jwtSigned.MatchString(s) {
		g.Redacted++
		s = jwtSigned.ReplaceAllString(s, "${1}."+redactedSigMark)
	}
	// Bearer 后面的不透明令牌：后面紧跟 **** 的是网关缩短过的 JWT（签名没了），留着。
	if bearerShape.MatchString(s) {
		var out strings.Builder
		last, hit := 0, false
		for _, loc := range bearerShape.FindAllStringIndex(s, -1) {
			if strings.HasPrefix(s[loc[1]:], redactedSigMark) {
				continue
			}
			hit = true
			out.WriteString(s[last:loc[0]])
			out.WriteString(redactedBearer)
			last = loc[1]
		}
		if hit {
			g.Redacted++
			out.WriteString(s[last:])
			s = out.String()
		}
	}
	return s
}
