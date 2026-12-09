package domain

import (
	"fmt"
	"strings"
)

// 快照是 agentgateway 的 YAML，由 routecompile 写出，也有手写的（deploy/providers/*/agentgateway.yaml）。
// 仓库不引入 YAML 库（go.mod 没有任何依赖），这里只读那种子集：按缩进的映射和序列，整行与行尾注释，
// 单引号、双引号和普通标量，以及 [] 和 {}。别的写法（锚点、多行标量、非空的流式集合）报错，不猜。
// 标量一律当字符串读：读路由用不着区分数字。

type yamlLine struct {
	n      int
	indent int
	text   string
}

func readYAML(src []byte) (any, error) {
	lines, err := splitYAML(string(src))
	if err != nil {
		return nil, err
	}
	if len(lines) == 0 {
		return nil, fmt.Errorf("empty yaml")
	}
	value, rest, err := yamlNode(lines)
	if err != nil {
		return nil, err
	}
	if len(rest) != 0 {
		return nil, fmt.Errorf("yaml line %d: trailing %q", rest[0].n, rest[0].text)
	}
	return value, nil
}

func splitYAML(src string) ([]yamlLine, error) {
	var out []yamlLine
	for n, raw := range strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n") {
		stripped, err := stripComment(raw)
		if err != nil {
			return nil, fmt.Errorf("yaml line %d: %w", n+1, err)
		}
		if strings.TrimSpace(stripped) == "" {
			continue
		}
		indent := 0
		for indent < len(stripped) && stripped[indent] == ' ' {
			indent++
		}
		if indent < len(stripped) && stripped[indent] == '\t' {
			return nil, fmt.Errorf("yaml line %d: tab indent", n+1)
		}
		out = append(out, yamlLine{n: n + 1, indent: indent, text: strings.TrimRight(stripped[indent:], " ")})
	}
	return out, nil
}

func stripComment(line string) (string, error) {
	var b strings.Builder
	quote := byte(0)
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch quote {
		case '\'':
			b.WriteByte(c)
			if c != '\'' {
				continue
			}
			if i+1 < len(line) && line[i+1] == '\'' {
				b.WriteByte('\'')
				i++
				continue
			}
			quote = 0
		case '"':
			b.WriteByte(c)
			if c == '\\' && i+1 < len(line) {
				i++
				b.WriteByte(line[i])
				continue
			}
			if c == '"' {
				quote = 0
			}
		default:
			if c == '#' && (i == 0 || line[i-1] == ' ') {
				return b.String(), nil
			}
			if (c == '\'' || c == '"') && (i == 0 || strings.ContainsRune(" :-[,{", rune(line[i-1]))) {
				quote = c
			}
			b.WriteByte(c)
		}
	}
	if quote != 0 {
		return "", fmt.Errorf("unterminated quote")
	}
	return b.String(), nil
}

func isDash(text string) bool { return text == "-" || strings.HasPrefix(text, "- ") }

func yamlNode(lines []yamlLine) (any, []yamlLine, error) {
	if isDash(lines[0].text) {
		return yamlSeq(lines, lines[0].indent)
	}
	return yamlMap(lines, lines[0].indent)
}

func yamlMap(lines []yamlLine, indent int) (any, []yamlLine, error) {
	obj := map[string]any{}
	for len(lines) > 0 && lines[0].indent == indent && !isDash(lines[0].text) {
		key, raw, ok := splitKey(lines[0].text)
		if !ok {
			return nil, nil, fmt.Errorf("yaml line %d: not a key: %q", lines[0].n, lines[0].text)
		}
		at := lines[0].n
		lines = lines[1:]
		switch {
		case raw != "":
			value, err := yamlScalar(raw)
			if err != nil {
				return nil, nil, fmt.Errorf("yaml line %d: %w", at, err)
			}
			obj[key] = value
		case len(lines) > 0 && lines[0].indent == indent && isDash(lines[0].text):
			seq, rest, err := yamlSeq(lines, indent)
			if err != nil {
				return nil, nil, err
			}
			obj[key], lines = seq, rest
		case len(lines) > 0 && lines[0].indent > indent:
			child, rest, err := yamlNode(lines)
			if err != nil {
				return nil, nil, err
			}
			obj[key], lines = child, rest
		default:
			obj[key] = nil
		}
	}
	return obj, lines, nil
}

func yamlSeq(lines []yamlLine, indent int) (any, []yamlLine, error) {
	items := []any{}
	for len(lines) > 0 && lines[0].indent == indent && isDash(lines[0].text) {
		body := strings.TrimSpace(strings.TrimPrefix(lines[0].text, "-"))
		at := lines[0].n
		lines = lines[1:]
		var nested []yamlLine
		for len(lines) > 0 && lines[0].indent > indent {
			nested = append(nested, lines[0])
			lines = lines[1:]
		}
		switch {
		case body == "" && len(nested) == 0:
			items = append(items, nil)
		case body == "":
			child, rest, err := yamlNode(nested)
			if err != nil || len(rest) != 0 {
				return nil, nil, fmt.Errorf("yaml line %d: sequence item is not well formed", at)
			}
			items = append(items, child)
		case isKey(body):
			block := append([]yamlLine{{n: at, indent: indent + 2, text: body}}, nested...)
			child, rest, err := yamlMap(block, indent+2)
			if err != nil || len(rest) != 0 {
				return nil, nil, fmt.Errorf("yaml line %d: sequence item is not well formed", at)
			}
			items = append(items, child)
		default:
			if len(nested) != 0 {
				return nil, nil, fmt.Errorf("yaml line %d: scalar sequence item has nested lines", at)
			}
			value, err := yamlScalar(body)
			if err != nil {
				return nil, nil, fmt.Errorf("yaml line %d: %w", at, err)
			}
			items = append(items, value)
		}
	}
	return items, lines, nil
}

func isKey(text string) bool {
	_, _, ok := splitKey(text)
	return ok
}

// splitKey 在第一个不在引号里、后面是空格或行尾的冒号处切开；键里不许有空格。
func splitKey(text string) (key, rest string, ok bool) {
	inSingle, inDouble := false, false
	for i := 0; i < len(text); i++ {
		c := text[i]
		switch {
		case inSingle:
			if c == '\'' {
				if i+1 < len(text) && text[i+1] == '\'' {
					i++
					continue
				}
				inSingle = false
			}
		case inDouble:
			if c == '\\' && i+1 < len(text) {
				i++
				continue
			}
			if c == '"' {
				inDouble = false
			}
		case c == '\'' && i == 0:
			inSingle = true
		case c == '"' && i == 0:
			inDouble = true
		case c == ':' && (i+1 == len(text) || text[i+1] == ' '):
			key = strings.TrimSpace(text[:i])
			if key == "" || strings.ContainsAny(key, " \t") {
				return "", "", false
			}
			return key, strings.TrimSpace(text[i+1:]), true
		}
	}
	return "", "", false
}

func yamlScalar(raw string) (any, error) {
	switch {
	case strings.HasPrefix(raw, "'"):
		if len(raw) < 2 || raw[len(raw)-1] != '\'' {
			return nil, fmt.Errorf("bad single quote %q", raw)
		}
		return strings.ReplaceAll(raw[1:len(raw)-1], "''", "'"), nil
	case strings.HasPrefix(raw, `"`):
		return unquoteDouble(raw)
	case raw == "{}":
		return map[string]any{}, nil
	case raw == "[]":
		return []any{}, nil
	case strings.HasPrefix(raw, "[") && strings.HasSuffix(raw, "]"):
		return flowList(raw[1 : len(raw)-1])
	case strings.HasPrefix(raw, "[") || strings.HasPrefix(raw, "{"):
		return nil, fmt.Errorf("flow collection %q is not read", raw)
	case raw == "null" || raw == "~":
		return nil, nil
	}
	return raw, nil
}

func unquoteDouble(raw string) (string, error) {
	if len(raw) < 2 || raw[len(raw)-1] != '"' {
		return "", fmt.Errorf("bad double quote %q", raw)
	}
	var b strings.Builder
	body := raw[1 : len(raw)-1]
	for i := 0; i < len(body); i++ {
		if body[i] != '\\' {
			b.WriteByte(body[i])
			continue
		}
		i++
		if i >= len(body) {
			return "", fmt.Errorf("bad escape in %q", raw)
		}
		switch body[i] {
		case 'n':
			b.WriteByte('\n')
		case 't':
			b.WriteByte('\t')
		case '"', '\\', '/':
			b.WriteByte(body[i])
		default:
			return "", fmt.Errorf("escape \\%c in %q is not read", body[i], raw)
		}
	}
	return b.String(), nil
}

// flowList 读 [a, b, 'c'] 这样的一行列表：元素是标量，不带引号的逗号不嵌套。
func flowList(inner string) (any, error) {
	items := []any{}
	start, quote := 0, byte(0)
	flush := func(end int) error {
		part := strings.TrimSpace(inner[start:end])
		if part == "" {
			return nil
		}
		value, err := yamlScalar(part)
		if err != nil {
			return err
		}
		items = append(items, value)
		return nil
	}
	for i := 0; i < len(inner); i++ {
		c := inner[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == ',':
			if err := flush(i); err != nil {
				return nil, err
			}
			start = i + 1
		}
	}
	if err := flush(len(inner)); err != nil {
		return nil, err
	}
	return items, nil
}
