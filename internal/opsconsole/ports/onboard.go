package ports

import "context"

// Onboarder 是替控制台建客户账号的那个程序（ADR-0044，deploy/install/install/onboard_helper.py）。管理密钥在它手里，
// 控制台只递一份请求，拿回一份应答。err 非 nil 表示没有拿到完整的应答：建没建成不知道。
type Onboarder interface {
	Ask(ctx context.Context, request []byte) ([]byte, error)
}
