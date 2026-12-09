package ports

import "go.idp.xyz/idp-gateway/internal/opsconsole/domain"

// CallerSource 给出此刻有效的调用方名单与它的状态（ADR-0032 决策 7）。实现负责文件变了就重读、读不成沿用上一份。
type CallerSource interface{ Callers() domain.CallerList }
