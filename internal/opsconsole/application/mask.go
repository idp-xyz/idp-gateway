package application

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode/utf8"
)

// 正文里个人信息的遮罩（ADR-0033 决策 6、7）：控制台后端在读的时候套用，存的是整份。
//
// 遮住的值写成 MaskStart + 显示的样子 + MaskEnd 夹起来的一段（私用区的两个字符，输入里本来有的先换成 U+FFFD，所以伪造不了），
// 页面据此把遮住的值标出来，与正文里真有的 **** 区别开。
//
// 正文被网关截到 2000 个字符，长一点的 JSON 就是一段读不完的文字。所以这里的扫描器不是先解析再遮：它顺着字符走，键、值、容器一个一个认，
// 文字在哪里结束都行（字符串中间、键中间、数字中间）。值读到文字尽头还没结束的，真正的样子不知道，一律整个遮成 ****，
// 不按显示规则露头尾（露出来的尾巴是被截断之后的尾巴，不是真正的尾巴，会多露一个字符）。
const (
	MaskStart = ''
	MaskEnd   = ''
	hidden    = "****"
)

// Masked 是遮过的一段正文。
type Masked struct {
	Text  string
	Count int  // 遮了几个值
	Digit bool // 没遮的部分里有 8 位以上的数字串
}

// Hint：决策 7 的提示「这里可能有没遮住的个人信息」只给没有任何规则命中的正文（或不是 JSON、表单的正文）里有 8 位以上数字串的情形。
// 已经遮了值的正文里有一串数字（订单号、日期）是常事，提示了没有用。
func (m Masked) Hint() bool { return m.Digit && m.Count == 0 }

var digitRun = regexp.MustCompile(`[0-9]{8,}`)

// MaskBody 遮一段正文。contentType 是这一侧的 content-type 头（可以空）；truncated 是网关说这段正文被截过。
// 先认形状：{ 或 [ 开头是 JSON（完整与否都按 JSON 扫），表单（声明了 urlencoded，或者像 k=v&k=v），其余是文字，原样。
func MaskBody(text, contentType string, truncated bool) Masked {
	text = strings.NewReplacer(string(MaskStart), "�", string(MaskEnd), "�").Replace(text)
	var m Masked
	switch trimmed := strings.TrimSpace(text); {
	case strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "["):
		m = maskJSON(text)
	case looksLikeForm(trimmed, contentType, truncated):
		m = maskForm(text, truncated)
	default:
		m = Masked{Text: text}
	}
	m.Digit = digitRun.MatchString(stripMasked(m.Text))
	return m
}

// stripMasked 去掉夹起来的部分（换成空格），剩下的是没遮的文字。
func stripMasked(s string) string {
	var b strings.Builder
	in := false
	for _, r := range s {
		switch {
		case r == MaskStart:
			in = true
			b.WriteByte(' ')
		case r == MaskEnd:
			in = false
		case !in:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// ---- 显示的样子 ----

// display：一个命中的值按它那一类显示成什么。s 是解码之后的文字。
//
//	电话：长度 ≥ 9 留头 3 位和尾 4 位（138****8000）；更短整个 ****。
//	邮箱：@ 前面有 2 个以上字符：第 1 个字符、***、@ 和域名（a***@example.com）；只有 1 个字符：*@域名；没有 @ 或 @ 在最前：整个 ****。
//	姓名：长度 ≥ 2：第 1 个字符加 ****（Z****）；1 个字符整个 ****。
//	地址：以「省」「自治区」「特别行政区」结尾的头一段（不超过 12 个字符）加 ****（广东省****）；没有这一级整个 ****。
//	别的：长度 ≥ 6：头尾各 1 个字符，中间 ****（E****d）；更短整个 ****。
//	长度按字符（rune）算；中间的 **** 总是 4 个星号，不透露长度。
func display(c class, s string) string {
	r := []rune(s)
	n := len(r)
	switch c {
	case classPhone:
		if n >= 9 {
			return string(r[:3]) + hidden + string(r[n-4:])
		}
	case classEmail:
		at := strings.LastIndex(s, "@")
		if at > 0 {
			if utf8.RuneCountInString(s[:at]) == 1 {
				return "*" + s[at:]
			}
			first, _ := utf8.DecodeRuneInString(s)
			return string(first) + "***" + s[at:]
		}
	case classPerson:
		if n >= 2 {
			return string(r[0]) + hidden
		}
	case classAddress:
		for _, marker := range []string{"特别行政区", "自治区", "省"} {
			if at := strings.Index(s, marker); at >= 0 {
				if head := s[:at+len(marker)]; utf8.RuneCountInString(head) <= 12 {
					return head + hidden
				}
			}
		}
	case classHidden:
	default:
		if n >= 6 {
			return string(r[0]) + hidden + string(r[n-1])
		}
	}
	return hidden
}

func wrap(shown string) string { return string(MaskStart) + shown + string(MaskEnd) }

// ---- JSON ----

// maxMaskDepth：嵌套超过这么深的值（正常的正文到不了；两三百万层的 [[[[… 是在打这个扫描器）一律遮住，也不再往路径里加东西，
// 所以每个值的处理与嵌套深度无关，整个扫描是线性的（最坏的路径复制是 maxMaskDepth 层，不是正文的长度）。
const maxMaskDepth = 64

type frame struct {
	obj      bool
	masked   bool     // 这个容器里的值都遮
	cls      class    // 容器里的值没有自己的类时用这一类
	lower    []string // 外层的键（小写），从外到里；超过 maxMaskDepth 就不再增长
	key      string   // 对象里当前的键
	hasKey   bool
	expecKey bool
}

func maskJSON(text string) Masked {
	var out strings.Builder
	out.Grow(len(text) + len(text)/8)
	var stack []*frame
	count := 0
	n := len(text)
	// 当前位置的值要不要遮、按哪一类；container 为真是值是个容器。返回的 lower 是容器里的值的祖先（只有容器要）
	ctx := func(container bool) (bool, class, []string) {
		if len(stack) == 0 {
			return false, classNone, nil
		}
		f := stack[len(stack)-1]
		if len(stack) >= maxMaskDepth {
			return true, classOther, f.lower // 太深：整个遮，路径不再长
		}
		if !f.obj {
			return f.masked, f.cls, f.lower
		}
		if !f.hasKey {
			return false, classNone, f.lower
		}
		lk := strings.ToLower(f.key)
		var lower []string
		if container {
			lower = append(append(make([]string, 0, len(f.lower)+1), f.lower...), lk)
			if _, named := namedUnder[lk]; named {
				return f.masked, f.cls, lower // 点名的容器（ShippingAddress、receiverInfo）：只遮它列出的字段，不整个遮
			}
		}
		if c := classifyLower(f.key, lk, f.lower); c != classNone {
			return true, c, lower
		}
		return f.masked, f.cls, lower
	}
	i := 0
	for i < n {
		ch := text[i]
		switch {
		case ch == '{' || ch == '[':
			masked, cls, lower := ctx(true)
			stack = append(stack, &frame{obj: ch == '{', masked: masked, cls: cls, lower: lower, expecKey: ch == '{'})
			out.WriteByte(ch)
			i++
		case ch == '}' || ch == ']':
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
			out.WriteByte(ch)
			i++
		case ch == ',':
			if len(stack) > 0 && stack[len(stack)-1].obj {
				f := stack[len(stack)-1]
				f.expecKey, f.hasKey = true, false
			}
			out.WriteByte(ch)
			i++
		case ch == '"':
			end, closed := stringEnd(text, i)
			raw := text[i:end]
			if len(stack) > 0 && stack[len(stack)-1].obj && stack[len(stack)-1].expecKey {
				f := stack[len(stack)-1]
				f.key, f.hasKey, f.expecKey = decodeJSONString(raw), closed, false
				out.WriteString(raw)
			} else if masked, cls, _ := ctx(false); masked {
				inner := ""
				if closed {
					inner = decodeJSONString(raw)
				}
				switch {
				case closed && inner == "":
					out.WriteString(raw) // 空串没有什么可遮的
				case !closed:
					out.WriteString(`"` + wrap(hidden)) // 读到尽头也没结束：真样子不知道，整个遮；引号不补，文字本来就是被截的
					count++
				default:
					out.WriteString(`"` + wrap(jsonText(display(cls, inner))) + `"`)
					count++
				}
			} else {
				out.WriteString(raw)
			}
			i = end
		case ch == ':' || ch == ' ' || ch == '\n' || ch == '\r' || ch == '\t':
			out.WriteByte(ch)
			i++
		default:
			j := i
			for j < n && !strings.ContainsRune(",:]} \n\r\t\"", rune(text[j])) {
				j++
			}
			tok := text[i:j]
			masked, cls, _ := ctx(false)
			if masked && tok != "true" && tok != "false" && tok != "null" {
				shown := hidden
				if j < n { // 数字读到文字尽头不算读完：可能被截在中间
					shown = display(numberClass(cls), tok)
				}
				out.WriteString(`"` + wrap(shown) + `"`)
				count++
			} else {
				out.WriteString(tok)
			}
			i = j
		}
	}
	return Masked{Text: out.String(), Count: count}
}

// 数字的值：电话号码按电话显示，别的数字（邮编、证件号写成数字时）整个遮。
func numberClass(c class) class {
	if c == classPhone {
		return classPhone
	}
	return classHidden
}

// stringEnd 是以 text[i]=='"' 开头的字符串在哪里结束（含收尾的引号）；没有收尾的引号 closed 为假，end 是文字尽头。
func stringEnd(text string, i int) (end int, closed bool) {
	for j := i + 1; j < len(text); j++ {
		switch text[j] {
		case '\\':
			j++
		case '"':
			return j + 1, true
		}
	}
	return len(text), false
}

// decodeJSONString 解开 "…" 里的转义；写坏的转义原样留着。
func decodeJSONString(raw string) string {
	body := strings.TrimPrefix(raw, `"`)
	body = strings.TrimSuffix(body, `"`)
	if !strings.Contains(body, `\`) {
		return body
	}
	var s string
	if json.Unmarshal([]byte(`"`+body+`"`), &s) == nil {
		return s
	}
	return body
}

// jsonText 把显示的样子写成能放进 JSON 字符串里的文字（不带引号，不转义 < > &）。
func jsonText(s string) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	out := strings.TrimSpace(b.String())
	return out[1 : len(out)-1]
}

// ---- 表单 ----

// looksLikeForm：k=v&k=v，没有空白。末尾可以有一个 &（截在两对之间），被截的正文最后一段可以还没有 =（截在键里）。
func looksLikeForm(t, contentType string, truncated bool) bool {
	if t == "" || strings.ContainsAny(strings.ReplaceAll(t, "+", ""), " \t\r\n") {
		return false
	}
	declared := strings.Contains(strings.ToLower(contentType), "urlencoded")
	parts := strings.Split(t, "&")
	withEq := 0
	for i, p := range parts {
		last := i == len(parts)-1
		if strings.HasPrefix(p, "=") || (p == "" && !last) {
			return false
		}
		if strings.Contains(p, "=") {
			withEq++
		} else if !(last && (p == "" || truncated || declared)) && !declared {
			return false
		}
	}
	return withEq > 0
}

func percentDecode(s string) string {
	s = strings.ReplaceAll(s, "+", " ")
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]) {
			b.WriteByte(unhex(s[i+1])<<4 | unhex(s[i+2]))
			i += 2
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func isHex(c byte) bool { return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' }
func unhex(c byte) byte {
	switch {
	case c >= 'a':
		return c - 'a' + 10
	case c >= 'A':
		return c - 'A' + 10
	}
	return c - '0'
}

// 显示的样子写回表单：只转义会破坏 k=v&k=v 的几个字符。
func formEncode(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '&' || r == '=' || r == '%' || r == '+' || r == '#' || r == ' ' || r < 0x20:
			b.WriteString("%" + strings.ToUpper(string("0123456789abcdef"[r>>4&0xf])+string("0123456789abcdef"[r&0xf])))
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// maskForm：k=v&k=v。键里的 . 与 [ ] 把键拆成路径（receiverInfo.phoneNo、receiver[tel]），外层当祖先。
// 被截的正文，最后一对的值不知道在哪里结束，命中的话整个遮。
func maskForm(text string, truncated bool) Masked {
	parts := strings.Split(text, "&")
	count := 0
	for i, p := range parts {
		at := strings.Index(p, "=")
		if at < 0 {
			continue
		}
		key := percentDecode(p[:at])
		segs := strings.FieldsFunc(key, func(r rune) bool { return r == '.' || r == '[' || r == ']' })
		if len(segs) == 0 {
			continue
		}
		c := classify(segs[len(segs)-1], segs[:len(segs)-1])
		if c == classNone {
			for _, a := range segs[:len(segs)-1] {
				if classify(a, nil) != classNone && !isNamedContainer(a) {
					c = classOther
				}
			}
		}
		if c == classNone {
			continue
		}
		val := percentDecode(p[at+1:])
		if val == "" {
			continue
		}
		shown := hidden
		if !(truncated && i == len(parts)-1) {
			shown = display(c, val)
		}
		parts[i] = p[:at+1] + wrap(formEncode(shown))
		count++
	}
	return Masked{Text: strings.Join(parts, "&"), Count: count}
}

func isNamedContainer(k string) bool { _, ok := namedUnder[strings.ToLower(k)]; return ok }
