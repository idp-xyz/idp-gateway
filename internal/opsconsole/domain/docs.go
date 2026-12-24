package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"time"
)

// 客户文档页的自动更新（docs/adr/ADR-0044.md）。控制台只写一份「现在开放了什么」，另一个没有任何凭证的账号
// 照它写网页（deploy/install/install/docs_site.py），再把结果写回来。这里是那份结果。

// DocsReasons 是没换成的几种原因。docs_site.py 写它们，契约与页面的字典同它一个不多、一个不少（tests/contracts 核对）。
var DocsReasons = []string{"source_unreadable", "openapi_unreadable", "openapi_invalid", "nothing_matched", "inside_address", "write_failed"}

// DocsStatus 是最近一次更新的结果。
type DocsStatus struct {
	State     string `json:"state"` // ok 或 failed
	CheckedAt string `json:"checked_at"`
	// Since：从什么时候起一直没换成；state 是 ok 时没有。
	Since     string `json:"since,omitempty"`
	WrittenAt string `json:"written_at,omitempty"`
	// Release 是网上那一页照的发布；Operations 是它写了几个接口。
	Release    uint64 `json:"release,omitempty"`
	Operations int    `json:"operations,omitempty"`
	Reason     string `json:"reason,omitempty"`
	App        string `json:"app,omitempty"`
	// Bare 是没有给接口说明的应用：页面上只有它们的方法和路径。
	Bare []string `json:"bare,omitempty"`
}

var docsApp = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

// ParseDocsStatus 读那份结果。写它的是另一个账号，所以逐项核对：认不出的字段、写法不对的一律不要，不往页面上透。
func ParseDocsStatus(raw []byte) (DocsStatus, error) {
	var s DocsStatus
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&s); err != nil {
		return DocsStatus{}, errors.New("docs status: not the expected JSON")
	}
	stamps := []string{s.CheckedAt}
	for _, v := range []string{s.Since, s.WrittenAt} {
		if v != "" {
			stamps = append(stamps, v)
		}
	}
	for _, v := range stamps {
		if _, err := time.Parse(time.RFC3339, v); err != nil {
			return DocsStatus{}, errors.New("docs status: a time is not RFC 3339")
		}
	}
	apps := s.Bare
	if s.App != "" {
		apps = append(slices.Clone(apps), s.App)
	}
	for _, app := range apps {
		if !docsApp.MatchString(app) {
			return DocsStatus{}, errors.New("docs status: an application name is malformed")
		}
	}
	failed := s.State == "failed"
	if (s.State != "ok" && !failed) || failed != (s.Reason != "") || failed != (s.Since != "") || (failed && !slices.Contains(DocsReasons, s.Reason)) || s.Operations < 0 {
		return DocsStatus{}, errors.New("docs status: state and reason do not go together")
	}
	return s, nil
}
