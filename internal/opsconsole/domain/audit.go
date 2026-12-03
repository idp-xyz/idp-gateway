package domain

// AuditRecord 是 console-audit.jsonl 的一行：控制台记「谁、为什么」，执行改动的服务记「改了什么」（决策 7）。
type AuditRecord struct {
	Time      string `json:"time"`
	Sub       string `json:"sub"`
	Role      string `json:"role"`
	Operation string `json:"operation"`
	Pool      string `json:"pool,omitempty"`
	Target    string `json:"target,omitempty"`
	Reason    string `json:"reason"`
	// Result：ok、refused（下游明确拒了，什么都没变）、failed（没拿到确定的结局，生效没生效要去看）。
	Result string `json:"result"`
	// DownstreamStatus 是下游应答的状态码，没拿到应答是 0。
	DownstreamStatus int `json:"downstream_status,omitempty"`
	// Ref 是下游给的结局标记：封禁的 id、限额表的新版本、撤销的 outcome 或错误名。
	Ref string `json:"ref,omitempty"`
}
