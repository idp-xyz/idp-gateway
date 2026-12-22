package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"unicode/utf8"
)

// Role 是名单上的角色。不在名单上的 sub 没有角色（RoleNone），什么都不许看：
// 日志里有调用方和租户，查看也要点名（ADR-0031 决策 2）。
type Role string

const (
	RoleNone     Role = ""
	RoleViewer   Role = "viewer"
	RoleOperator Role = "operator"
)

// CanWrite：只有操作员能改。
func (r Role) CanWrite() bool { return r == RoleOperator }

// CanRead：查看者和操作员能读。
func (r Role) CanRead() bool { return r == RoleViewer || r == RoleOperator }

// Roles 是名单。它只由仓库所有者手改，控制台没有改它的口，所以没有「给自己提权」的路。
type Roles struct {
	role map[string]Role
	name map[string]string
}

// Of 返回 sub 的角色，不在名单上是 RoleNone。
func (r Roles) Of(sub string) Role { return r.role[sub] }

// Len 是名单上的人数。
func (r Roles) Len() int { return len(r.role) }

// Member 是名单上的一个人。
type Member struct {
	Sub  string `json:"sub"`
	Role Role   `json:"role"`
	Name string `json:"name,omitempty"`
}

// Person 是一个只有名字、没有角色的编号：以前在名单上，现在不在了。名字留着，旧的修改记录和发布历史才认得出是谁。
type Person struct {
	Sub  string `json:"sub"`
	Name string `json:"name"`
}

// List 给出名单上的每个人：操作员在前，同一角色按 sub 排。
func (r Roles) List() []Member {
	out := make([]Member, 0, len(r.role))
	for sub, role := range r.role {
		out = append(out, Member{Sub: sub, Role: role, Name: r.name[sub]})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Role != out[j].Role {
			return out[i].Role == RoleOperator
		}
		return out[i].Sub < out[j].Sub
	})
	return out
}

// Former 给出写了名字、但现在没有角色的人，按 sub 排。写了名字不等于能进来：能不能进只看两份名单。
func (r Roles) Former() []Person {
	var out []Person
	for sub, name := range r.name {
		if r.role[sub] == RoleNone {
			out = append(out, Person{Sub: sub, Name: name})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Sub < out[j].Sub })
	return out
}

// ParseRoles 严格读名单：{"operators":[sub…],"viewers":[sub…],"names":{sub:名字}}。一个 sub 同时在两边是拒绝：
// 哪一个说了算不该由实现的先后决定。names 可以没有，只影响显示，不给任何权限。
func ParseRoles(raw []byte) (Roles, error) {
	var doc struct {
		Operators *[]string         `json:"operators"`
		Viewers   *[]string         `json:"viewers"`
		Names     map[string]string `json:"names"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&doc); err != nil {
		return Roles{}, fmt.Errorf("roles: %w", err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return Roles{}, errors.New("roles: unexpected data after the document")
	}
	if doc.Operators == nil || doc.Viewers == nil {
		return Roles{}, errors.New("roles: operators and viewers are both required (an empty list is fine)")
	}
	out := Roles{role: map[string]Role{}, name: map[string]string{}}
	for _, group := range []struct {
		subs []string
		role Role
	}{{*doc.Operators, RoleOperator}, {*doc.Viewers, RoleViewer}} {
		for _, sub := range group.subs {
			if err := ValidateSubject(sub); err != nil || !utf8.ValidString(sub) {
				return Roles{}, fmt.Errorf("roles: bad subject %q", sub)
			}
			if _, dup := out.role[sub]; dup {
				return Roles{}, fmt.Errorf("roles: subject %q is listed more than once", sub)
			}
			out.role[sub] = group.role
		}
	}
	for sub, name := range doc.Names {
		if err := ValidateSubject(sub); err != nil || !utf8.ValidString(sub) {
			return Roles{}, fmt.Errorf("roles: names has a bad subject %q", sub)
		}
		if !plainText(name, 1) || strings.TrimSpace(name) != name {
			return Roles{}, fmt.Errorf("roles: the name of %q is empty, too long, or has control characters or outer spaces", sub)
		}
		out.name[sub] = name
	}
	return out, nil
}

// MaxReasonBytes 是改动理由的上限，与限流服务一致。
const MaxReasonBytes = 512

// ErrBadReason：理由缺、超长、全是空白或带控制字符。
var ErrBadReason = errors.New("a reason of 1 to 512 bytes without control characters is required")

// ValidateReason 检查理由。它在任何下游调用之前跑。
func ValidateReason(reason string) error {
	if reason == "" || len(reason) > MaxReasonBytes || !utf8.ValidString(reason) {
		return ErrBadReason
	}
	blank := true
	for _, r := range reason {
		if r < 0x20 || r == 0x7f {
			return ErrBadReason
		}
		if r != ' ' && r != '　' {
			blank = false
		}
	}
	if blank {
		return ErrBadReason
	}
	return nil
}
