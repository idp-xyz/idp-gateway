package files

import (
	"encoding/json"
	"time"

	"go.idp.xyz/idp-gateway/internal/opsconsole/application"
)

// AttentionVersion 是状态文件的格式号。读它的是 gateway-alert（internal/opsalert/domain 的 ReportVersion）；
// 两边对得上由 cmd/gateway-alert 的测试守着：两个上下文互不导入。
const AttentionVersion = 1

// AttentionFile 把「需要处理」写给告警程序（ADR-0037）：控制台不出公网，只写这个文件，由另一个进程读了去发。
type AttentionFile struct{ path string }

// NewAttentionFile 给出写 path 的那一个。
func NewAttentionFile(path string) *AttentionFile { return &AttentionFile{path: path} }

type attentionReport struct {
	V         int                         `json:"v"`
	WrittenAt string                      `json:"written_at"`
	Pools     []string                    `json:"pools"`
	Attention []application.AttentionItem `json:"attention"`
}

// Write 换掉整个文件（replaceFile），0640：组是告警程序的账号（目录是 setgid 的，新文件继承它的组）。
func (f *AttentionFile) Write(report application.OverviewReport, now time.Time) error {
	doc := attentionReport{V: AttentionVersion, WrittenAt: now.UTC().Format(time.RFC3339), Pools: []string{}, Attention: report.Attention}
	for _, p := range report.Pools {
		doc.Pools = append(doc.Pools, p.Name)
	}
	if doc.Attention == nil {
		doc.Attention = []application.AttentionItem{}
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	return replaceFile(f.path, raw)
}
