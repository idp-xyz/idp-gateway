package main

import (
	"encoding/binary"
	"fmt"
	"sort"
	"time"
)

// 一个够用的 protobuf 写入器：ExportLogsServiceRequest → resource_logs → scope_logs → log_records → 属性（字符串或整数）。
// 与 internal/gatewaylogs/domain/otlp_test.go 里的写入器一个样子（那是测试文件，不能导入）。

func pbVarint(v uint64) []byte {
	var b []byte
	for v >= 0x80 {
		b = append(b, byte(v)|0x80)
		v >>= 7
	}
	return append(b, byte(v))
}

func pbBytes(num int, v []byte) []byte {
	return append(append(pbVarint(uint64(num)<<3|2), pbVarint(uint64(len(v)))...), v...)
}

func pbFixed64(num int, v uint64) []byte {
	b := make([]byte, 8)
	binary.LittleEndian.PutUint64(b, v)
	return append(pbVarint(uint64(num)<<3|1), b...)
}

func pbAttr(k string, v any) ([]byte, error) {
	key := pbBytes(1, []byte(k))
	switch x := v.(type) {
	case string:
		return pbBytes(6, append(key, pbBytes(2, pbBytes(1, []byte(x)))...)), nil
	case float64:
		return pbBytes(6, append(key, pbBytes(2, append(pbVarint(3<<3), pbVarint(uint64(int64(x)))...))...)), nil
	}
	return nil, fmt.Errorf("attribute %q: only strings and integers", k)
}

func otlpRequest(records []map[string]any) ([]byte, error) {
	var scope []byte
	for _, attrs := range records {
		rec := append(append([]byte{}, pbVarint(2<<3)...), 9) // severity_number 9 (INFO)
		rec = append(rec, pbBytes(3, []byte("INFO"))...)
		rec = append(rec, pbFixed64(11, uint64(time.Now().UnixNano()))...)
		keys := make([]string, 0, len(attrs))
		for k := range attrs {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			a, err := pbAttr(k, attrs[k])
			if err != nil {
				return nil, err
			}
			rec = append(rec, a...)
		}
		scope = append(scope, pbBytes(2, rec)...)
	}
	return pbBytes(1, pbBytes(2, scope)), nil
}
