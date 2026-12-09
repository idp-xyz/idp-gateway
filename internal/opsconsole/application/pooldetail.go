package application

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"

	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
	"go.idp.xyz/idp-gateway/internal/opsconsole/ports"
)

// 池页的路由、发布历史和 Fabric 状态（docs/adr/ADR-0032.md 决策 9、10，工作包 5 的后端）。
// 这里只有读：控制台经看守的操作员口读发布列表、某一条发布里的路由和两条发布之间的差别，
// 经 Fabric 适配器的状态口读最近一次收到的发布意图。控制台不读历史目录，也不读 Fabric 的状态目录。
// 下游读不到时照现有的整理（Surface）：连不上是 502 downstream_unreachable，别的状态是 502 downstream_error。

// PoolDetail 是这几个读。
type PoolDetail struct {
	pools          map[string]domain.Pool
	keeper, fabric ports.OpsReader
}

// NewPoolDetail 构造它。keeper、fabric 是读两个口的客户端（没有池配那个口时可以是空的读者）。
func NewPoolDetail(pools []domain.Pool, keeper, fabric ports.OpsReader) *PoolDetail {
	d := &PoolDetail{pools: map[string]domain.Pool{}, keeper: keeper, fabric: fabric}
	for _, p := range pools {
		d.pools[p.Name] = p
	}
	return d
}

func (d *PoolDetail) pool(name string) (domain.Pool, error) {
	if name == "" {
		return domain.Pool{}, fmt.Errorf("%w: pool is required", ErrBadRequest)
	}
	p, ok := d.pools[name]
	if !ok {
		return domain.Pool{}, fmt.Errorf("%w: %q", ErrUnknownPool, name)
	}
	return p, nil
}

// notConfigured 是池清单里没有写这个口时的答案：这是一种正常的状态（没有接 Fabric 的池就没有 Fabric 状态口），
// 不是错误，页面照实写「没有配」。
func notConfigured(pool string) Surfaced {
	body, _ := json.Marshal(map[string]any{"pool": pool, "configured": false})
	return Surfaced{Status: 200, Body: body}
}

// Releases 读一个池的发布列表（新的在前）。limit 为 0 表示用看守的默认。
func (d *PoolDetail) Releases(ctx context.Context, pool string, limit int) (Surfaced, error) {
	p, err := d.pool(pool)
	if err != nil {
		return Surfaced{}, err
	}
	if limit < 0 || limit > MaxReleases {
		return Surfaced{}, fmt.Errorf("%w: limit must be 1 to %d", ErrBadRequest, MaxReleases)
	}
	path := "/v1/ops/releases"
	if limit > 0 {
		path += "?limit=" + strconv.Itoa(limit)
	}
	return d.readKeeper(ctx, p, path), nil
}

// MaxReleases 是发布列表一次最多读多少条，与看守的上限一致。
const MaxReleases = 200

// ReleaseRoutes 读某一条发布里的路由。
func (d *PoolDetail) ReleaseRoutes(ctx context.Context, pool string, release uint64) (Surfaced, error) {
	p, err := d.pool(pool)
	if err != nil {
		return Surfaced{}, err
	}
	if release == 0 {
		return Surfaced{}, fmt.Errorf("%w: release must be a release number", ErrBadRequest)
	}
	return d.readKeeper(ctx, p, "/v1/ops/releases/"+strconv.FormatUint(release, 10)+"/routes"), nil
}

// ReleaseDiff 读某一条发布与另一条之间路由的增删改。against 为 0 表示与它前一条生效的发布比。
func (d *PoolDetail) ReleaseDiff(ctx context.Context, pool string, release, against uint64) (Surfaced, error) {
	p, err := d.pool(pool)
	if err != nil {
		return Surfaced{}, err
	}
	if release == 0 || (against != 0 && against == release) {
		return Surfaced{}, fmt.Errorf("%w: release and against must be two release numbers", ErrBadRequest)
	}
	path := "/v1/ops/releases/" + strconv.FormatUint(release, 10) + "/diff"
	if against != 0 {
		path += "?against=" + strconv.FormatUint(against, 10)
	}
	return d.readKeeper(ctx, p, path), nil
}

func (d *PoolDetail) readKeeper(ctx context.Context, p domain.Pool, path string) Surfaced {
	if p.KeeperOps == nil || d.keeper == nil {
		return notConfigured(p.Name)
	}
	return Surface(d.keeper.Get(ctx, p.Name, path))
}

// fabricBody 是 Fabric 状态口的应答。字段与 internal/fabricpub/adapters/httpapi 的 opsStatusBody 对应；
// 这里按名字取，不认识的字段不透出。
type fabricBody struct {
	TargetID      string          `json:"target_id"`
	Received      bool            `json:"received"`
	LastIntent    json.RawMessage `json:"last_intent"`
	ActiveIntents json.RawMessage `json:"active_intents"`
}

// FabricStatus 读一个池的 Fabric 发布状态。三种结果分得开：
//   - 池清单里没有 fabric_status：200，configured 为假（这个池由人用命令发布）；
//   - 读到了：200，configured 与 connected 为真，带最近一次收到的发布意图（没有收到过时 received 为假、last_intent 为 null）
//     和现在记着的目标；
//   - 读不到：502（downstream_unreachable 或 downstream_error），照现有的整理。
func (d *PoolDetail) FabricStatus(ctx context.Context, pool string) (Surfaced, error) {
	p, err := d.pool(pool)
	if err != nil {
		return Surfaced{}, err
	}
	if p.FabricStatus == nil || d.fabric == nil {
		return notConfigured(p.Name), nil
	}
	reply, err := d.fabric.Get(ctx, p.Name, "/v1/ops/fabric-status")
	surfaced := Surface(reply, err)
	if surfaced.Status != 200 {
		return surfaced, nil
	}
	var body fabricBody
	if json.Unmarshal(reply.Body, &body) != nil || len(body.ActiveIntents) == 0 {
		// 200 却不是那种正文：读到的不是 Fabric 的状态，照读不到处理。
		raw, _ := json.Marshal(map[string]any{"error": "downstream_error", "downstream_status": 200, "downstream": nil})
		return Surfaced{Status: 502, Body: raw, DownstreamStatus: 200}, nil
	}
	if len(body.LastIntent) == 0 {
		body.LastIntent = json.RawMessage("null")
	}
	out, _ := json.Marshal(map[string]any{
		"pool": p.Name, "configured": true, "connected": true,
		"target_id": body.TargetID, "received": body.Received, "last_intent": body.LastIntent, "active_intents": body.ActiveIntents,
	})
	return Surfaced{Status: 200, Body: out, DownstreamStatus: 200}, nil
}
