package wire

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"go.idp.xyz/idp-gateway/internal/ingresslimit/domain"
)

// Grant 是一项接口权限的 JSON（ADR-0045）。routes 是接口编号到方法；default 的 value 不写。
type Grant struct {
	Kind    string              `json:"kind"`
	Value   string              `json:"value,omitempty"`
	Backend string              `json:"backend"`
	Routes  map[string][]string `json:"routes"`
	Reason  string              `json:"reason"`
	By      string              `json:"by"`
	At      string              `json:"at"`
}

type grantsDocument struct {
	Version *string  `json:"version"`
	Entries *[]Grant `json:"entries"`
}

// FromGrant 把领域里的一项写成 JSON 形状。
func FromGrant(g domain.Grant) Grant {
	routes := g.Routes
	if routes == nil {
		routes = map[string][]string{}
	}
	return Grant{Kind: g.Kind, Value: g.Value, Backend: g.Backend, Routes: routes, Reason: g.Reason, By: g.By,
		At: g.At.UTC().Format(time.RFC3339Nano)}
}

// ToDomain 把 JSON 里的一项变成领域里的。routes 必须写：漏写和「一个也不能调」不能是一回事。
func (g Grant) ToDomain() (domain.Grant, error) {
	at, err := time.Parse(time.RFC3339, g.At)
	if err != nil {
		return domain.Grant{}, fmt.Errorf("grant %s %q: at: %w", g.Kind, g.Value, err)
	}
	if g.Routes == nil {
		return domain.Grant{}, fmt.Errorf("grant %s %q: routes is required", g.Kind, g.Value)
	}
	return domain.Grant{Kind: g.Kind, Value: g.Value, Backend: g.Backend, Routes: g.Routes, Reason: g.Reason, By: g.By, At: at}, nil
}

// ParseGrants 解接口权限文件：{"version","entries":[...]}。谁也没有限制是一份写着空列表的文件，不是没有文件。
func ParseGrants(raw []byte) (string, *domain.GrantTable, error) {
	var doc grantsDocument
	if err := Strict(raw, &doc); err != nil {
		return "", nil, err
	}
	if doc.Version == nil || *doc.Version == "" {
		return "", nil, errors.New("version is required")
	}
	if doc.Entries == nil {
		return "", nil, errors.New(`"entries" is required; with nobody restricted it is []`)
	}
	entries := make([]domain.Grant, len(*doc.Entries))
	for i, entry := range *doc.Entries {
		grant, err := entry.ToDomain()
		if err != nil {
			return "", nil, err
		}
		entries[i] = grant
	}
	table, err := domain.NewGrantTable(entries)
	if err != nil {
		return "", nil, err
	}
	return *doc.Version, table, nil
}

// MarshalGrants 写出接口权限文件。一项一行：接口多，每个值各占一行的话人读不了。
func MarshalGrants(version string, entries []domain.Grant) ([]byte, error) {
	head, err := json.Marshal(version)
	if err != nil {
		return nil, err
	}
	out := append([]byte(`{"version":`), head...)
	out = append(out, `,"entries":[`...)
	for i, entry := range entries {
		line, err := json.Marshal(FromGrant(entry))
		if err != nil {
			return nil, err
		}
		if i > 0 {
			out = append(out, ',')
		}
		out = append(append(out, '\n'), line...)
	}
	return append(out, "\n]}\n"...), nil
}

// GrantChange 是改动记录里的一项：接口多，前后两份整张写下来一行要几十 KB，所以只写开了几个、多了哪些、少了哪些。
// 从头一次的 added 起一条条加减，就还原得出任何一刻的样子。
type GrantChange struct {
	Kind    string              `json:"kind"`
	Value   string              `json:"value,omitempty"`
	Backend string              `json:"backend"`
	Routes  int                 `json:"routes"`
	Added   map[string][]string `json:"added,omitempty"`
	Removed map[string][]string `json:"removed,omitempty"`
}

// GrantChanges 把一次改动写成前后两项；哪一边没有就是 nil。删掉的一项，前一项的 removed 是它原来开着的全部。
func GrantChanges(before, after *domain.Grant) (*GrantChange, *GrantChange) {
	var was, now *GrantChange
	brief := func(g *domain.Grant) *GrantChange {
		return &GrantChange{Kind: g.Kind, Value: g.Value, Backend: g.Backend, Routes: countRoutes(g.Routes)}
	}
	if before != nil {
		was = brief(before)
	}
	if after == nil {
		if was != nil {
			was.Removed = before.Routes
		}
		return was, nil
	}
	now = brief(after)
	var old map[string][]string
	if before != nil {
		old = before.Routes
	}
	now.Added, now.Removed = missingFrom(after.Routes, old), missingFrom(old, after.Routes)
	return was, now
}

// countRoutes 数的是「接口加方法」：同一个路径的查和改是两个接口，控制台也这样数。
func countRoutes(routes map[string][]string) int {
	n := 0
	for _, methods := range routes {
		n += len(methods)
	}
	return n
}

// missingFrom 是 a 里有、b 里没有的。
func missingFrom(a, b map[string][]string) map[string][]string {
	out := map[string][]string{}
	for route, methods := range a {
		have := map[string]bool{}
		for _, m := range b[route] {
			have[m] = true
		}
		for _, m := range methods {
			if !have[m] {
				out[route] = append(out[route], m)
			}
		}
	}
	return out
}
