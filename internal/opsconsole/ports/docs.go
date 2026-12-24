package ports

import "go.idp.xyz/idp-gateway/internal/opsconsole/domain"

// DocsFiles 是控制台与写客户文档页的程序之间的两个文件（ADR-0044）：控制台写接口清单，读结果。
type DocsFiles interface {
	// WriteSource 换掉整份接口清单。
	WriteSource(raw []byte) error
	// Status 读最近一次的结果；还没有写过时 ok 为假，不是错误。
	Status() (status domain.DocsStatus, ok bool, err error)
}
