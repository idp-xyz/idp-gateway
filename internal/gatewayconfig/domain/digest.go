package domain

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
)

const (
	// settingsSection 是 /config_dump 里装启动设置的那一段。
	settingsSection = "config"
	// certificatePlaceholder 替换 /config_dump 里的证书正文。
	certificatePlaceholder = "<certificate>"
	certificateHeader      = "-----BEGIN CERTIFICATE-----"
)

// PublishedDigest 是网关的 /config_dump 里由发布的文件决定的那部分的摘要（ADR-0010 第 6 条）：
//
//   - 去掉顶层的 config 段。那是启动时定下的设置，里面有随运行环境变的值，由 StartupSettings 另外比；
//   - 证书正文换成占位。证书不在快照里，换证书不经过发布；
//   - 两处列表的元素按各自的规范形式排序，网关在那里列出一份 JWKS 里各把密钥的 kid。锁定的 1.7.0 每次加载这份
//     JWKS 列出的顺序都可能不同：policies[*].policy.traffic.jwtAuth.providers[*].keys（监听器级的 jwtAuth，
//     2026-11-19 在同一份有两把或三把密钥的文件上见到；同一个进程里重复取不变），以及
//     binds[*].listeners.<监听器名>.routes.<路由名>.inlinePolicies[*].jwtAuth.providers[*].keys（路由级的 jwtAuth，
//     2026-12-02 见到：入口编译器发的就是这种，一份三把密钥的文件，同一次加载里两条路由列出的顺序就不同）。
//     只有这两个列表这样处理，按它们在导出里的位置认；路由、规则等其它列表的顺序有意义，照原样；
//   - 访问日志的 remove 列表（policies[*].policy.frontend.accessLog.remove）按字符串排序。网关把它当集合存，每次加载列出的顺序都可能不同
//     （2026-12-10 在宿主机上见到：入口池的 [http.path, url.query]，同一份配置 14 次加载 9 次一个顺序、5 次另一个，发布因此两次 FAILED，
//     「网关报的摘要不是预期的」；只有一项的列表不受影响，出站池没事）。它是集合，顺序没有意义；
//   - 剩下的写成规范形式，取 SHA-256。
//
// 同一份快照由同一个版本的网关加载，在哪里加载、对象里的键以什么顺序输出、JWKS 里的密钥以什么顺序列出，
// 摘要都相同。没有这两个列表或它们只有一个元素的导出，摘要与加这一条之前相同。
//
// 规范形式与 Python 的 json.dumps(sort_keys=True, separators=(',', ':')) 逐字节相同，
// tests/integration 下的用例就是那样算的（先把上面那两个列表按元素的 json.dumps(sort_keys=True, separators=(',', ':')) 排序）：键按码点排序，没有多余的空白，字符串里 ASCII 可见字符
// 以外的一律写成 \uXXXX，整数照原样，带小数点或指数的数按 float64 的最短写法。
// 输入里有不成对的代理字符时两边不同，这里把它当成 U+FFFD。
func PublishedDigest(dump []byte) (string, error) {
	document, err := decodeObject(dump)
	if err != nil {
		return "", err
	}
	delete(document, settingsSection)
	published := withoutCertificates(document).(map[string]any) // 一份新的副本，下面的排序不动 document
	if err := sortJWKSKeys(published); err != nil {
		return "", err
	}
	sortAccessLogRemove(published)
	var canonical bytes.Buffer
	if err := writeCanonical(&canonical, published); err != nil {
		return "", err
	}
	sum := sha256.Sum256(canonical.Bytes())
	return hex.EncodeToString(sum[:]), nil
}

// Settings 是 /config_dump 的 config 段：网关启动时定下的设置。换配置文件不会让它们变，
// 要重启网关（tests/integration/compose 的 SH-06）。每一项的值是它的规范形式。
type Settings map[string]string

// StartupSettings 取出 /config_dump 的 config 段。没有这一段时返回空的 Settings。
func StartupSettings(dump []byte) (Settings, error) {
	document, err := decodeObject(dump)
	if err != nil {
		return nil, err
	}
	section, ok := document[settingsSection]
	if !ok {
		return Settings{}, nil
	}
	fields, ok := section.(map[string]any)
	if !ok {
		return nil, errors.New("gatewayconfig: the config section of the dump is not an object")
	}
	settings := make(Settings, len(fields))
	for name, value := range fields {
		var canonical bytes.Buffer
		if err := writeCanonical(&canonical, value); err != nil {
			return nil, err
		}
		settings[name] = canonical.String()
	}
	return settings, nil
}

// environmentDependent 是 config 段里随运行环境变、与快照无关的项。同一份快照在两个地方加载，
// 这几项可以不同：
//
//   - dns：解析器的配置取自容器的环境（compose 套件的 SH-01 和 Kubernetes 套件的 K8-01 都见到了）；
//   - numWorkerThreads：随 CPU 个数和限额变（Kubernetes 套件的上一版见到过）；
//   - drainDeadline：单机的池由容器定，见那里。
//
// 快照自己改了这几项时，这里看不出来。
var environmentDependent = map[string]bool{"dns": true, "numWorkerThreads": true, drainDeadline: true}

// drainDeadline 是停下时在途的请求最多再等多久。单机的池写在容器的环境变量里（deploy/compose/compose.yml 的
// CONNECTION_TERMINATION_DEADLINE），和容器的停止时限放在一起，它压过快照里写的；离线加载的那一个没有这个变量。
const drainDeadline = "terminationMaxDeadline"

// Differing 返回两份启动设置里不同的项，按名字排序；随运行环境变的项不算。
// 只在一边出现的项也算不同。
func (s Settings) Differing(other Settings) []string {
	var names []string
	for name, value := range s {
		if theirs, ok := other[name]; (!ok || theirs != value) && !environmentDependent[name] {
			names = append(names, name)
		}
	}
	for name := range other {
		if _, ok := s[name]; !ok && !environmentDependent[name] {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

// decodeObject 把一份 JSON 文档解成对象。数字保留原文，后面写规范形式时再定写法。
func decodeObject(raw []byte) (map[string]any, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var document any
	if err := decoder.Decode(&document); err != nil {
		return nil, fmt.Errorf("gatewayconfig: the dump is not JSON: %w", err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("gatewayconfig: the dump has content after the JSON document")
	}
	object, ok := document.(map[string]any)
	if !ok {
		return nil, errors.New("gatewayconfig: the dump is not a JSON object")
	}
	return object, nil
}

// sortJWKSKeys 把 JWKS 密钥列表（每个 provider 的 keys）的元素按各自的规范形式排序，原地改。有两处：
//
//   - policies[*].policy.traffic.jwtAuth.providers[*].keys：监听器级的 jwtAuth（出口的配置）；
//   - binds[*].listeners.<监听器名>.routes.<路由名>.inlinePolicies[*].jwtAuth.providers[*].keys：路由级的 jwtAuth
//     （入口编译器自 704f2ad 起这样发）。2026-12-02 在锁定的 1.7.0 上见到：一份三把密钥的文件，同一次加载里两条路由
//     列出的顺序就不同（kid-a,kid-b,kid-c 与 kid-c,kid-a,kid-b），每次加载又各不相同。
//
// 路径上有哪一层不是预期的类型，就不动（其它形状的导出照原样算）。inlinePolicies、路由与 providers 本身的顺序都不动。
func sortJWKSKeys(document map[string]any) error {
	policies, _ := document["policies"].([]any)
	for _, entry := range policies {
		policy, _ := entry.(map[string]any)
		policy, _ = policy["policy"].(map[string]any)
		traffic, _ := policy["traffic"].(map[string]any)
		if err := sortProviderKeys(traffic["jwtAuth"]); err != nil {
			return err
		}
	}
	binds, _ := document["binds"].([]any)
	for _, bind := range binds {
		bind, _ := bind.(map[string]any)
		listeners, _ := bind["listeners"].(map[string]any)
		for _, listener := range listeners {
			listener, _ := listener.(map[string]any)
			routes, _ := listener["routes"].(map[string]any)
			for _, route := range routes {
				route, _ := route.(map[string]any)
				inline, _ := route["inlinePolicies"].([]any)
				for _, item := range inline {
					item, _ := item.(map[string]any)
					if err := sortProviderKeys(item["jwtAuth"]); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

// sortAccessLogRemove 把 policies[*].policy.frontend.accessLog.remove（字符串集合）排序，原地改。不是预期的形状就不动。
func sortAccessLogRemove(document map[string]any) {
	policies, _ := document["policies"].([]any)
	for _, entry := range policies {
		policy, _ := entry.(map[string]any)
		policy, _ = policy["policy"].(map[string]any)
		frontend, _ := policy["frontend"].(map[string]any)
		accessLog, _ := frontend["accessLog"].(map[string]any)
		remove, ok := accessLog["remove"].([]any)
		if !ok {
			continue
		}
		names := make([]string, 0, len(remove))
		for _, item := range remove {
			name, isString := item.(string)
			if !isString {
				names = nil
				break
			}
			names = append(names, name)
		}
		if names == nil {
			continue
		}
		sort.Strings(names)
		sorted := make([]any, len(names))
		for i, name := range names {
			sorted[i] = name
		}
		accessLog["remove"] = sorted
	}
}

// sortProviderKeys 排一个 jwtAuth 对象里各 provider 的 keys。不是预期的类型就不动。
func sortProviderKeys(node any) error {
	jwtAuth, _ := node.(map[string]any)
	providers, _ := jwtAuth["providers"].([]any)
	for _, candidate := range providers {
		provider, _ := candidate.(map[string]any)
		keys, ok := provider["keys"].([]any)
		if !ok || len(keys) < 2 {
			continue
		}
		forms := make(map[int]string, len(keys))
		indexed := make([]int, len(keys))
		for i, key := range keys {
			var form bytes.Buffer
			if err := writeCanonical(&form, key); err != nil {
				return err
			}
			forms[i], indexed[i] = form.String(), i
		}
		sort.SliceStable(indexed, func(a, b int) bool { return forms[indexed[a]] < forms[indexed[b]] })
		sorted := make([]any, len(keys))
		for to, from := range indexed {
			sorted[to] = keys[from]
		}
		provider["keys"] = sorted
	}
	return nil
}

// withoutCertificates 把证书正文换成占位。只看值，不看键。
func withoutCertificates(node any) any {
	switch value := node.(type) {
	case map[string]any:
		replaced := make(map[string]any, len(value))
		for key, child := range value {
			replaced[key] = withoutCertificates(child)
		}
		return replaced
	case []any:
		replaced := make([]any, len(value))
		for i, child := range value {
			replaced[i] = withoutCertificates(child)
		}
		return replaced
	case string:
		if strings.HasPrefix(strings.TrimLeft(value, " \t\r\n"), certificateHeader) {
			return certificatePlaceholder
		}
	}
	return node
}

func writeCanonical(out *bytes.Buffer, node any) error {
	switch value := node.(type) {
	case nil:
		out.WriteString("null")
	case bool:
		out.WriteString(strconv.FormatBool(value))
	case json.Number:
		number, err := canonicalNumber(value.String())
		if err != nil {
			return err
		}
		out.WriteString(number)
	case string:
		writeCanonicalString(out, value)
	case []any:
		out.WriteByte('[')
		for i, child := range value {
			if i > 0 {
				out.WriteByte(',')
			}
			if err := writeCanonical(out, child); err != nil {
				return err
			}
		}
		out.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(value))
		for key := range value {
			keys = append(keys, key)
		}
		sort.Strings(keys) // 按 UTF-8 字节排序，与按码点排序是同一个顺序
		out.WriteByte('{')
		for i, key := range keys {
			if i > 0 {
				out.WriteByte(',')
			}
			writeCanonicalString(out, key)
			out.WriteByte(':')
			if err := writeCanonical(out, value[key]); err != nil {
				return err
			}
		}
		out.WriteByte('}')
	default:
		return fmt.Errorf("gatewayconfig: unexpected %T in a decoded JSON document", node)
	}
	return nil
}

// canonicalNumber 把 JSON 里一个数的原文换成规范写法。整数照原样（多大都不丢精度）；
// 带小数点或指数的按 float64 解释，写成能原样读回来的最短形式。
func canonicalNumber(literal string) (string, error) {
	if !strings.ContainsAny(literal, ".eE") {
		if literal == "-0" {
			return "0", nil
		}
		return literal, nil
	}
	value, err := strconv.ParseFloat(literal, 64)
	if err != nil {
		return "", fmt.Errorf("gatewayconfig: number %s in the dump: %w", literal, err)
	}
	scientific := strconv.FormatFloat(value, 'e', -1, 64) // d.ddde±XX
	exponent, err := strconv.Atoi(scientific[strings.IndexByte(scientific, 'e')+1:])
	if err != nil {
		return "", fmt.Errorf("gatewayconfig: number %s in the dump: %w", literal, err)
	}
	if exponent < -4 || exponent >= 16 {
		return scientific, nil
	}
	fixed := strconv.FormatFloat(value, 'f', -1, 64)
	if !strings.Contains(fixed, ".") {
		fixed += ".0"
	}
	return fixed, nil
}

func writeCanonicalString(out *bytes.Buffer, text string) {
	out.WriteByte('"')
	for _, r := range text {
		switch {
		case r == '"':
			out.WriteString(`\"`)
		case r == '\\':
			out.WriteString(`\\`)
		case r == '\n':
			out.WriteString(`\n`)
		case r == '\r':
			out.WriteString(`\r`)
		case r == '\t':
			out.WriteString(`\t`)
		case r == '\b':
			out.WriteString(`\b`)
		case r == '\f':
			out.WriteString(`\f`)
		case r >= 0x20 && r <= 0x7e:
			out.WriteRune(r)
		case r < 0x10000:
			fmt.Fprintf(out, `\u%04x`, r)
		default:
			high, low := utf16.EncodeRune(r)
			fmt.Fprintf(out, `\u%04x\u%04x`, high, low)
		}
	}
	out.WriteByte('"')
}
