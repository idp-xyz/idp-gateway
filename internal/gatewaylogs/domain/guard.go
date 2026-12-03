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
