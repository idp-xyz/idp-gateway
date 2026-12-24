package httpapi

import (
	"net/http"
	"time"

	"go.idp.xyz/idp-gateway/internal/opsconsole/application"
)

// onboardingTimeout：建一个账号要问 Gatekeeper 七八次，比服务器默认的写超时长。
const onboardingTimeout = 90 * time.Second

// addOnboardingRoutes 加两个路径（docs/adr/ADR-0044.md 决定 3）。没有接上代建程序时不加：404。
func (h *handler) addOnboardingRoutes() {
	if h.Onboarding == nil {
		return
	}
	h.routes["/v1/onboarding"] = route{get: h.onboarding}
	h.routes["/v1/onboarding/clients"] = route{write: h.createClient}
}

func (h *handler) onboarding(w http.ResponseWriter, r *http.Request, p application.Principal) {
	choices, err := h.Onboarding.Choices(r.Context(), p)
	if err != nil {
		if p.Role.CanWrite() {
			h.Log.Error("the onboarding helper did not say which customers there are", "error", err.Error())
			writeError(w, http.StatusBadGateway, "downstream_unreachable")
			return
		}
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, choices)
}

func (h *handler) createClient(w http.ResponseWriter, r *http.Request, p application.Principal) {
	var body struct {
		Pool      string   `json:"pool"`
		Tenant    string   `json:"tenant"`
		NewTenant string   `json:"new_tenant"`
		Name      string   `json:"name"`
		Apps      []string `json:"apps"`
		Reason    string   `json:"reason"`
	}
	if !decodeBody(w, r, &body) {
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(onboardingTimeout))
	reply, err := h.Onboarding.Create(r.Context(), p, application.NewClient{Pool: body.Pool, Tenant: body.Tenant, NewTenant: body.NewTenant, Name: body.Name, Apps: body.Apps, Reason: body.Reason})
	if err != nil {
		h.fail(w, err)
		return
	}
	writeRaw(w, reply.Status, reply.Body)
}
