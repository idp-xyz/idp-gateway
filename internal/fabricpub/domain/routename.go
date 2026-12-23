package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strconv"
	"strings"
)

// 路由的名字按 deploy/install/install/mkroutes.py 的算法起：同一条 OpenAPI 路径，装机的人手工生成的和 Fabric 发布的是同一个名字。
// 两边靠 contracts/fabric/route-naming.golden.json 对住，改一边必须改另一边。

const routeIDBodyMax = 64

var (
	reLiteralSegment  = regexp.MustCompile(`^[A-Za-z0-9_~-][A-Za-z0-9._~-]*$`)
	reTemplateSegment = regexp.MustCompile(`^\{([^{}/]+)\}$`)
	reNotNameRune     = regexp.MustCompile(`[^a-z0-9_]`)
	reNotSlugRun      = regexp.MustCompile(`[^a-z0-9]+`)
)

// lower 与 Python 的 str.lower 一致：İ 在那边变成两个字符，Go 的 ToLower 只给一个。
func lower(s string) string { return strings.ToLower(strings.ReplaceAll(s, "İ", "i̇")) }

func templateName(raw string, taken map[string]bool) string {
	name := reNotNameRune.ReplaceAllString(lower(raw), "_")
	if name == "" || name[0] < 'a' || name[0] > 'z' {
		name = "p" + name
	}
	name = name[:min(len(name), 32)]
	candidate := name
	for n := 2; taken[candidate]; n++ {
		suffix := "_" + strconv.Itoa(n)
		candidate = name[:min(len(name), 32-len(suffix))] + suffix
	}
	taken[candidate] = true
	return candidate
}

// LogicalPath 把 OpenAPI 契约里写的路径变成入口规格的 logical_path；表达不了时 ok 为假。
func LogicalPath(path string) (logical string, ok bool) {
	if !strings.HasPrefix(path, "/") || path == "/" {
		return "", false
	}
	body, trailing := strings.CutSuffix(path[1:], "/")
	taken := map[string]bool{}
	var out []string
	for _, part := range strings.Split(body, "/") {
		switch {
		case strings.ContainsAny(part, "{}"):
			found := reTemplateSegment.FindStringSubmatch(part)
			if found == nil {
				return "", false
			}
			out = append(out, "{"+templateName(found[1], taken)+"}")
		case reLiteralSegment.MatchString(part):
			out = append(out, part)
		default: // 空段也在这里
			return "", false
		}
	}
	logical = "/" + strings.Join(out, "/")
	if trailing {
		logical += "/"
	}
	return logical, true
}

// RouteNames 由后端 key 和路径原文推出 intent_id、route_id。
func RouteNames(key, path string) (intentID, routeID string) {
	sum := sha256.Sum256([]byte(path))
	digest := hex.EncodeToString(sum[:4])
	slug := strings.Trim(reNotSlugRun.ReplaceAllString(lower(path), "-"), "-")
	if slug == "" {
		slug = "root"
	}
	room := max(routeIDBodyMax-len(key)-len(digest)-2, 0)
	name := strings.Trim(slug[:min(len(slug), room)], "-")
	routeID = key + "-" + digest
	if name != "" {
		routeID = key + "-" + name + "-" + digest
	}
	return "gwi-" + routeID, routeID
}
