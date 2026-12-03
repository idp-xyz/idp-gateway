package telemetry

import (
	"strings"
	"testing"
	"time"

	"go.idp.xyz/idp-gateway/internal/gatewayconfig/application"
	"go.idp.xyz/idp-gateway/internal/gatewayconfig/domain"
)

func inForce(number uint64, snapshot string, at time.Time) *domain.Release {
	return &domain.Release{Number: number, Snapshot: snapshot, Note: "operator-only note", By: domain.Initiator{Account: "alice"},
		Steps: []domain.ReleaseStep{{State: domain.StateStaged, At: at.Add(-time.Minute)}, {State: domain.StateActive, At: at}}}
}

// 在用的发布只给编号、快照前缀和时刻；没有时整项缺，不是 0，也不是上一眼的。
func TestReleaseInfoFollowsTheHistoryAndIsAbsentWhenItCannotBeRead(t *testing.T) {
	snapshot := strings.Repeat("ab", 32)
	activated := time.Date(2026, 12, 3, 9, 30, 0, 0, time.UTC)
	const family = "idp_gateway_pool_release_info"

	tests := []struct {
		name  string
		looks []*domain.Release
		want  string // 最后一眼之后的样本；空表示整项缺
	}{
		{"没有看过", nil, ""},
		{"发布了 4 号", []*domain.Release{inForce(4, snapshot, activated)},
			family + `{id="4",snapshot="abababababab",activated_at="2026-12-03T09:30:00Z"}`},
		{"回滚成了 5 号", []*domain.Release{inForce(4, snapshot, activated), inForce(5, snapshot, activated.Add(time.Hour))},
			family + `{id="5",snapshot="abababababab",activated_at="2026-12-03T10:30:00Z"}`},
		{"历史读不成时缺项而不是旧值", []*domain.Release{inForce(4, snapshot, activated), nil}, ""},
		{"读不成又读成了", []*domain.Release{nil, inForce(6, snapshot, activated)},
			family + `{id="6",snapshot="abababababab",activated_at="2026-12-03T09:30:00Z"}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m := New("idp-gateway-pool", application.DefaultPace(), started)
			for i, active := range tc.looks {
				seen := looked(three())
				seen.Active = active
				m.Observe(seen, after(time.Duration(i+1)*5*time.Second))
			}
			text := string(m.Text())
			found := samples(t, text)
			var got []string
			for series := range found {
				if strings.HasPrefix(series, family) {
					got = append(got, series)
				}
			}
			if tc.want == "" {
				if len(got) != 0 || strings.Contains(text, family) {
					t.Fatalf("该缺项，却有 %v", got)
				}
				return
			}
			if len(got) != 1 || got[0] != tc.want || found[tc.want] != "1" {
				t.Fatalf("样本是 %v，要的是 %s 取 1", got, tc.want)
			}
			if strings.Contains(text, "operator-only") || strings.Contains(text, "alice") {
				t.Fatalf("备注或发起的人进了指标：\n%s", text)
			}
		})
	}
}
