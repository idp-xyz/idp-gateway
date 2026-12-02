// Package ports 是限流服务向外要的东西：此刻该用的那张限额表。
package ports

import "go.idp.xyz/idp-gateway/internal/ingresslimit/domain"

// Limits 给出此刻该用的限额表。实现自己决定什么时候重读；换表之后新表的桶是满的。
type Limits interface {
	Current() *domain.Table
}
