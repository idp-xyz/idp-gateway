// Package domain 是入口池限流服务（ADR-0028）的规则：限额规则、它们怎么匹配一次请求、
// 键由哪些维度拼成，以及请求里哪些值才配得上去扣额度。桶本身的算术在 internal/platform/tokenbucket。
package domain

import (
	"errors"
	"regexp"
	"strings"
	"time"

	"fmt"
	"go.idp.xyz/idp-gateway/internal/platform/tokenbucket"
)

// 键维度。这四项就是限流服务从网关拿到的全部信息（令牌本身不交给它）。
const (
	DimensionBackend = "backend"
	DimensionSubject = "subject"
	DimensionTenant  = "tenant"
	DimensionRoute   = "route"
)

// 三个值的形状与入口编译规格相同：主体与 gateway-authz 和入口路由上的主体规则同一个字符集，
// 后端 key 与路由 id 与 contracts/gateway/ingress-compile-spec.schema.json 的 pattern 相同。
// 这些头是网关写的，形状不对只说明网关与服务之间不同步或有人在中间动了手，
// 都按没有通过认证处理，不扣额度。
var (
	reSubject = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._~-]{0,127}$`)
	reBackend = regexp.MustCompile(`^[a-z][a-z0-9-]{1,31}$`)
	reRoute   = regexp.MustCompile(`^[a-z][a-z0-9-]{2,63}$`)
)

// maxTenantBytes 是租户值的长度上限。租户不由规格约束形状，只要求可见 ASCII：它会进桶键和日志。
const maxTenantBytes = 128

// Rule 是限额文件里的一条规则。三个数的含义与出站配额相同（ADR-0017）：补充速率是 MaxRequests/WindowSeconds，
// Burst 不写时容量就是 MaxRequests，写了必须在 1 和 MaxRequests 之间。
type Rule struct {
	ID            string
	KeyDimensions []string
	MaxRequests   int
	WindowSeconds int
	Burst         int
	// Match 非空的项要求请求的对应值恰好相等；规则只管这样的请求，让某个客户或某个应用有自己的数字。
	Match Match
	// Replaces 是被这条规则取代的共用规则的 id（ADR-0031 决策 6）。语义只有一句：请求被这条规则管到时
	// （Match 对得上、键里要的维度都在），Replaces 里的规则对这个请求不再查、不再扣；别的请求照旧。
	// 没有它，带 Match 的规则只能叠加在共用规则上（命中的一起查一起扣），某个客户在某个应用上比共用的多就写不出来。
	// 约束见 validateReplaces。
	Replaces []string
}

// Match 是规则的适用范围。空串表示不按这一项过滤。
type Match struct {
	Backend string
	Subject string
	Tenant  string
}

// Request 是一次请求里参与限流的四个值，加上请求的方法。Tenant 为空表示令牌里没有租户。
// Method 只有接口权限（grants.go）看：它是调用方原请求的方法，网关照原样用它来问，不是哪个头里写的。
type Request struct {
	Backend string
	Subject string
	Tenant  string
	Route   string
	Method  string
}

// ValidateRequest 检查网关交来的四个值。主体、后端、路由 id 必须在，且形状对；租户可以没有。
// 不过关就不该去碰任何桶。
func ValidateRequest(r Request) error {
	switch {
	case !reSubject.MatchString(r.Subject):
		return errors.New("subject is missing or malformed")
	case !reBackend.MatchString(r.Backend):
		return errors.New("backend is missing or malformed")
	case !reRoute.MatchString(r.Route):
		return errors.New("route id is missing or malformed")
	case !plainTenant(r.Tenant):
		return errors.New("tenant is malformed")
	}
	return nil
}

// Loggable 返回只留下形状合格的那些值的副本：日志里不写形状不对的头，那是别人能影响的字符串。
func (r Request) Loggable() Request {
	var out Request
	if reSubject.MatchString(r.Subject) {
		out.Subject = r.Subject
	}
	if reBackend.MatchString(r.Backend) {
		out.Backend = r.Backend
	}
	if reRoute.MatchString(r.Route) {
		out.Route = r.Route
	}
	if plainTenant(r.Tenant) {
		out.Tenant = r.Tenant
	}
	return out
}

func plainTenant(tenant string) bool {
	if len(tenant) > maxTenantBytes {
		return false
	}
	for i := 0; i < len(tenant); i++ {
		if tenant[i] < 0x21 || tenant[i] > 0x7e {
			return false
		}
	}
	return true
}

// ValidateRules 拒绝重复或空的 id、不认识或重复或为空的维度，以及越界的数字，最后查 replaces 的约束。
// 空列表合法：没有规则，请求都放行。
func ValidateRules(rules []Rule) error {
	seen := make(map[string]struct{}, len(rules))
	for _, rule := range rules {
		if err := tokenbucket.CheckID(seen, rule.ID); err != nil {
			return err
		}
		if err := rule.spec().Validate(); err != nil {
			return err
		}
		if err := validateDimensions(rule); err != nil {
			return err
		}
	}
	return validateReplaces(rules)
}

// validateReplaces 守 replaces 的四条约束，每条都是为了让「取代」只有一种读法：
//  1. 取代别人的规则必须有 match：没有 match 的取代等于对所有请求删掉那条规则，那就该删它，不是取代；
//  2. 被取代的必须在表里、不是自己，而且是共用规则（没有 match）：已经限定在某个客户上的规则再被取代，
//     两条的适用范围可能互不相交或互相嵌套，读的人要自己算；这也使链不可能出现（取代者有 match，被取代者没有，两类不相交）；
//  3. 键的维度集合要相同（顺序不论）：取代一条「每个主体」的规则用一条「每个后端」的规则，
//     是把按调用方的限额悄悄换成合用的一池，这不是调高某个客户的额度；
//  4. 同一条 replaces 里不重复。
//
// 因此删掉一条正被取代的共用规则，要先删取代它的那条：整份表过不了这里，被拒绝。
func validateReplaces(rules []Rule) error {
	byID := make(map[string]*Rule, len(rules))
	for i := range rules {
		byID[rules[i].ID] = &rules[i]
	}
	for i := range rules {
		rule := &rules[i]
		if len(rule.Replaces) == 0 {
			continue
		}
		if rule.Match == (Match{}) {
			return fmt.Errorf("limit rule %q: replaces needs a match; without one it would replace for every request", rule.ID)
		}
		named := make(map[string]struct{}, len(rule.Replaces))
		for _, id := range rule.Replaces {
			if _, dup := named[id]; dup {
				return fmt.Errorf("limit rule %q: replaces names %q twice", rule.ID, id)
			}
			named[id] = struct{}{}
			target, ok := byID[id]
			switch {
			case id == rule.ID:
				return fmt.Errorf("limit rule %q: a rule cannot replace itself", rule.ID)
			case !ok:
				return fmt.Errorf("limit rule %q: replaces %q, which does not exist", rule.ID, id)
			case target.Match != (Match{}):
				return fmt.Errorf("limit rule %q: replaces %q, which has a match; only a shared rule (no match) can be replaced", rule.ID, id)
			case !sameDimensions(rule.KeyDimensions, target.KeyDimensions):
				return fmt.Errorf("limit rule %q: replaces %q but their key_dimensions differ; a replacement must count the same thing", rule.ID, id)
			}
		}
	}
	return nil
}

func sameDimensions(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	set := make(map[string]struct{}, len(a))
	for _, name := range a {
		set[name] = struct{}{}
	}
	for _, name := range b {
		if _, ok := set[name]; !ok {
			return false
		}
	}
	return true
}

func (r Rule) spec() tokenbucket.Spec {
	return tokenbucket.Spec{ID: r.ID, MaxRequests: r.MaxRequests, WindowSeconds: r.WindowSeconds, Burst: r.Burst}
}

func validateDimensions(rule Rule) error {
	if len(rule.KeyDimensions) == 0 {
		return fmt.Errorf("limit rule %q: key_dimensions must not be empty", rule.ID)
	}
	seen := make(map[string]struct{}, len(rule.KeyDimensions))
	for _, name := range rule.KeyDimensions {
		switch name {
		case DimensionBackend, DimensionSubject, DimensionTenant, DimensionRoute:
		default:
			return fmt.Errorf("limit rule %q: unknown key dimension %q", rule.ID, name)
		}
		if _, ok := seen[name]; ok {
			return fmt.Errorf("limit rule %q: key dimension %q is duplicated", rule.ID, name)
		}
		seen[name] = struct{}{}
	}
	return nil
}

// Table 是一组规则加上它们的桶。规则在构造之后不变。
type Table struct {
	rules   []Rule
	buckets *tokenbucket.Table
	// replacedBy[i] 是取代第 i 条规则的那些规则的下标；构造时算好，判定时不再查名字。
	replacedBy [][]int
}

// NewTable 校验并编译规则。规则切片之后再改，不影响这张表。
func NewTable(rules []Rule) (*Table, error) {
	if err := ValidateRules(rules); err != nil {
		return nil, err
	}
	own := make([]Rule, len(rules))
	specs := make([]tokenbucket.Spec, len(rules))
	for i, rule := range rules {
		rule.KeyDimensions = append([]string(nil), rule.KeyDimensions...)
		own[i] = rule
		specs[i] = rule.spec()
	}
	buckets, err := tokenbucket.NewTable(specs)
	if err != nil {
		return nil, err
	}
	index := make(map[string]int, len(own))
	for i := range own {
		index[own[i].ID] = i
	}
	replacedBy := make([][]int, len(own))
	for i := range own {
		own[i].Replaces = append([]string(nil), own[i].Replaces...)
		for _, id := range own[i].Replaces {
			replacedBy[index[id]] = append(replacedBy[index[id]], i)
		}
	}
	return &Table{rules: own, buckets: buckets, replacedBy: replacedBy}, nil
}

// Len 是规则条数。
func (t *Table) Len() int { return len(t.rules) }

// Rules 是规则的副本，按表里的顺序。
func (t *Table) Rules() []Rule {
	if t == nil {
		return nil
	}
	out := make([]Rule, len(t.rules))
	for i, rule := range t.rules {
		rule.KeyDimensions = append([]string(nil), rule.KeyDimensions...)
		rule.Replaces = append([]string(nil), rule.Replaces...)
		out[i] = rule
	}
	return out
}

// Buckets 是此刻的桶数。
func (t *Table) Buckets() int { return t.buckets.Len() }

// Verdict 是一次扣费的结果。RefusedBy 只在拒绝时有，是等得最久的那条规则的 id。
type Verdict struct {
	Allowed           bool
	RetryAfterSeconds int
	RefusedBy         string
}

// Allow 对一次已通过 ValidateRequest 的请求过全部命中的规则：都有额度才一起扣；
// 任何一条拒绝就一个桶都不动。键里有 tenant 维度而请求没有租户时，这条规则不适用于它。
// 没有任何规则命中时放行，也不创建桶。
func (t *Table) Allow(now time.Time, req Request) Verdict {
	if t == nil || len(t.rules) == 0 {
		return Verdict{Allowed: true}
	}
	hits := make([]tokenbucket.Hit, 0, len(t.rules))
	applies := make([]bool, len(t.rules))
	keys := make([]string, len(t.rules))
	for i := range t.rules {
		keys[i], applies[i] = t.rules[i].keyFor(req)
	}
	for i := range t.rules {
		if !applies[i] || t.replaced(i, applies) {
			continue
		}
		hits = append(hits, tokenbucket.Hit{Rule: i, Key: keys[i]})
	}
	allowed, retry, refused := t.buckets.ChargeReport(now, hits)
	if allowed {
		return Verdict{Allowed: true}
	}
	return Verdict{RetryAfterSeconds: retry, RefusedBy: t.rules[refused].ID}
}

// replaced 报告第 i 条规则是否被一条对这次请求适用的规则取代。适用与否用的是 keyFor 的同一个结果：
// 取代者因为键里要租户而请求没有租户时，它管不到这次请求，被取代的共用规则就照常查，不会出现两边都不查。
func (t *Table) replaced(i int, applies []bool) bool {
	for _, by := range t.replacedBy[i] {
		if applies[by] {
			return true
		}
	}
	return false
}

// keyFor 报告这条规则管不管这次请求，管的话桶键是什么。
func (r *Rule) keyFor(req Request) (string, bool) {
	if r.Match.Backend != "" && r.Match.Backend != req.Backend {
		return "", false
	}
	if r.Match.Subject != "" && r.Match.Subject != req.Subject {
		return "", false
	}
	if r.Match.Tenant != "" && r.Match.Tenant != req.Tenant {
		return "", false
	}
	var b strings.Builder
	b.WriteString(r.ID)
	b.WriteByte(0)
	for _, name := range r.KeyDimensions {
		var value string
		switch name {
		case DimensionBackend:
			value = req.Backend
		case DimensionSubject:
			value = req.Subject
		case DimensionTenant:
			if req.Tenant == "" {
				return "", false
			}
			value = req.Tenant
		case DimensionRoute:
			value = req.Route
		}
		b.WriteString(name)
		b.WriteByte(0)
		b.WriteString(value)
		b.WriteByte(0)
	}
	return b.String(), true
}
