package httpapi

import (
	"net/http"
	"strconv"

	"go.idp.xyz/idp-gateway/internal/opsconsole/application"
)

// 池页的路由、发布历史和 Fabric 状态：四个只读路径（docs/adr/ADR-0032.md 工作包 5）。查看者就读得到。
// 下游读不到时是 502，照现有的整理；池清单里没有配那个口时是 200 加 configured:false。

// addPoolDetailRoutes 把四个路径加进路由表。没有装配 PoolDetail 时不加：这几个路径是 404。
func (h *handler) addPoolDetailRoutes() {
	if h.PoolDetail == nil {
		return
	}
	h.routes["/v1/pools/releases"] = route{get: h.poolReleases}
	h.routes["/v1/pools/release-routes"] = route{get: h.poolReleaseRoutes}
	h.routes["/v1/pools/release-diff"] = route{get: h.poolReleaseDiff}
	h.routes["/v1/pools/fabric"] = route{get: h.poolFabric}
}

// numberParam 读一个正整数查询参数：写成 "7" 才算，不收 "07"、"+7"、空格。没给时 ok 为真、值为 0。
func numberParam(r *http.Request, name string) (uint64, bool) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return 0, true
	}
	n, err := strconv.ParseUint(raw, 10, 64)
	if err != nil || n == 0 || strconv.FormatUint(n, 10) != raw {
		return 0, false
	}
	return n, true
}

func (h *handler) poolReleases(w http.ResponseWriter, r *http.Request, _ application.Principal) {
	limit, ok := numberParam(r, "limit")
	if !ok || limit > application.MaxReleases {
		h.fail(w, badRequest("limit"))
		return
	}
	surfaced, err := h.PoolDetail.Releases(r.Context(), r.URL.Query().Get("pool"), int(limit))
	h.writeSurfaced(w, surfaced, err)
}

func (h *handler) poolReleaseRoutes(w http.ResponseWriter, r *http.Request, _ application.Principal) {
	release, ok := numberParam(r, "release")
	if !ok || release == 0 {
		h.fail(w, badRequest("release is required and must be a release number"))
		return
	}
	surfaced, err := h.PoolDetail.ReleaseRoutes(r.Context(), r.URL.Query().Get("pool"), release)
	h.writeSurfaced(w, surfaced, err)
}

func (h *handler) poolReleaseDiff(w http.ResponseWriter, r *http.Request, _ application.Principal) {
	release, ok := numberParam(r, "release")
	if !ok || release == 0 {
		h.fail(w, badRequest("release is required and must be a release number"))
		return
	}
	against, ok := numberParam(r, "against")
	if !ok {
		h.fail(w, badRequest("against must be a release number"))
		return
	}
	surfaced, err := h.PoolDetail.ReleaseDiff(r.Context(), r.URL.Query().Get("pool"), release, against)
	h.writeSurfaced(w, surfaced, err)
}

func (h *handler) poolFabric(w http.ResponseWriter, r *http.Request, _ application.Principal) {
	surfaced, err := h.PoolDetail.FabricStatus(r.Context(), r.URL.Query().Get("pool"))
	h.writeSurfaced(w, surfaced, err)
}

func (h *handler) writeSurfaced(w http.ResponseWriter, surfaced application.Surfaced, err error) {
	if err != nil {
		h.fail(w, err)
		return
	}
	writeRaw(w, surfaced.Status, surfaced.Body)
}
