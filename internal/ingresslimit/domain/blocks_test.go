package domain

import (
	"strings"
	"testing"
	"time"
)

var blockT0 = time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

func block(id, kind, value, backend string) Block {
	return Block{ID: id, Kind: kind, Value: value, Backend: backend, Reason: "滥用", By: "ops-user-1", At: blockT0}
}

func TestBlockMatches(t *testing.T) {
	req := Request{Backend: "shipment", Subject: "client-a", Tenant: "tenant-blue", Route: "shipment-get"}
	noTenant := Request{Backend: "shipment", Subject: "client-a", Route: "shipment-get"}
	tests := []struct {
		name  string
		block Block
		req   Request
		want  bool
	}{
		{"主体命中", block("b1", BlockSubject, "client-a", ""), req, true},
		{"别的主体不受影响", block("b1", BlockSubject, "client-b", ""), req, false},
		{"主体加后端：后端对", block("b1", BlockSubject, "client-a", "shipment"), req, true},
		{"主体加后端：别的后端不拦", block("b1", BlockSubject, "client-a", "billing"), req, false},
		{"租户命中", block("b1", BlockTenant, "tenant-blue", ""), req, true},
		{"别的租户不受影响", block("b1", BlockTenant, "tenant-red", ""), req, false},
		{"租户加后端：别的后端不拦", block("b1", BlockTenant, "tenant-blue", "billing"), req, false},
		{"没有租户的请求不会被租户封禁命中", block("b1", BlockTenant, "tenant-blue", ""), noTenant, false},
		{"主体封禁不看租户", block("b1", BlockSubject, "client-a", ""), noTenant, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.block.Matches(tt.req); got != tt.want {
				t.Fatalf("Matches = %v", got)
			}
		})
	}
}

func TestBlockExpiry(t *testing.T) {
	b := block("b1", BlockSubject, "client-a", "")
	b.ExpiresAt = blockT0.Add(time.Minute)
	req := Request{Backend: "shipment", Subject: "client-a", Route: "shipment-get"}
	table, err := NewBlockTable([]Block{b})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		at   time.Time
		want bool
	}{{blockT0, true}, {blockT0.Add(59 * time.Second), true}, {blockT0.Add(time.Minute), false}, {blockT0.Add(time.Hour), false}} {
		if _, ok := table.Find(tt.at, req); ok != tt.want {
			t.Errorf("在 %v：命中 %v", tt.at.Sub(blockT0), ok)
		}
	}
	if (Block{}).Expired(blockT0) {
		t.Fatal("没有到期时间的项不会到期")
	}
}

func TestValidateBlock(t *testing.T) {
	good := block("blk-1", BlockSubject, "client-a", "shipment")
	mutate := func(f func(*Block)) Block { b := good; f(&b); return b }
	tests := []struct {
		name  string
		block Block
		want  string // 空表示合法
	}{
		{"合法", good, ""},
		{"没有 id", mutate(func(b *Block) { b.ID = "" }), "id"},
		{"id 含空格", mutate(func(b *Block) { b.ID = "a b" }), "id"},
		{"种类不认识", mutate(func(b *Block) { b.Kind = "route" }), "kind"},
		{"主体形状错", mutate(func(b *Block) { b.Value = "a b" }), "subject"},
		{"主体为空", mutate(func(b *Block) { b.Value = "" }), "subject"},
		{"租户为空", mutate(func(b *Block) { b.Kind, b.Value = BlockTenant, "" }), "tenant"},
		{"租户含控制字符", mutate(func(b *Block) { b.Kind, b.Value = BlockTenant, "t\n1" }), "tenant"},
		{"后端形状错", mutate(func(b *Block) { b.Backend = "Bad Backend" }), "backend"},
		{"没有理由", mutate(func(b *Block) { b.Reason = "" }), "reason"},
		{"理由只有空白", mutate(func(b *Block) { b.Reason = " \t " }), "reason"},
		{"理由带换行", mutate(func(b *Block) { b.Reason = "a\nb" }), "control"},
		{"理由太长", mutate(func(b *Block) { b.Reason = strings.Repeat("字", 200) }), "longer"},
		{"没有操作者", mutate(func(b *Block) { b.By = "" }), "by"},
		{"没有时间", mutate(func(b *Block) { b.At = time.Time{} }), "time"},
		{"到期早于创建", mutate(func(b *Block) { b.ExpiresAt = blockT0 }), "expires_at"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateBlock(tt.block)
			switch {
			case tt.want == "" && err != nil:
				t.Fatal(err)
			case tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)):
				t.Fatalf("要含 %q：%v", tt.want, err)
			}
		})
	}
}

func TestBlockTableRefusesDuplicates(t *testing.T) {
	a := block("b1", BlockSubject, "client-a", "")
	if _, err := NewBlockTable([]Block{a, block("b1", BlockSubject, "client-b", "")}); err == nil {
		t.Fatal("重复的 id 被接受了")
	}
	if _, err := NewBlockTable([]Block{a, block("b2", BlockSubject, "client-a", "")}); err == nil {
		t.Fatal("同一个对象两项被接受了")
	}
	// 范围不同不算重复：整个调用方，与它在某一个后端上。
	if _, err := NewBlockTable([]Block{a, block("b2", BlockSubject, "client-a", "shipment")}); err != nil {
		t.Fatal(err)
	}
}
