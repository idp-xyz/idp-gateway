package domain

import (
	"bytes"
	"strconv"
	"strings"
)

// MaxDatagram 是认的最大数据报。UDP 的上限本来就是 64 KiB；比这大的整个丢掉，不截。
const MaxDatagram = 65535

// Message 是一个 RFC 5424 数据报里 logd 用得着的两样。主机名、进程号、消息编号、结构化数据都不留：
// 主机名是宿主机的，进程号是 dockerd 的，与请求无关。
type Message struct {
	// App 是 APP-NAME。docker 的 syslog 驱动把容器的 tag 放在这里（2026-12-03 量到，同时也放在 MSGID 里）。
	App string
	// Text 是 MSG，去掉了 UTF-8 BOM 和结尾的换行。
	Text string
}

// ParseSyslog 读一个 docker syslog 驱动（syslog-format=rfc5424）送来的数据报：
//
//	<PRI>1 TIMESTAMP HOSTNAME APP-NAME PROCID MSGID STRUCTURED-DATA MSG
//
// 读不懂就返回 ErrDropped{DropMalformed}。
func ParseSyslog(datagram []byte) (Message, error) {
	bad := ErrDropped{DropMalformed}
	if len(datagram) > MaxDatagram {
		return Message{}, ErrDropped{DropMessageTooBig}
	}
	rest := datagram
	if len(rest) < 4 || rest[0] != '<' {
		return Message{}, bad
	}
	end := bytes.IndexByte(rest, '>')
	if end < 2 || end > 4 {
		return Message{}, bad
	}
	if pri, err := strconv.Atoi(string(rest[1:end])); err != nil || pri < 0 || pri > 191 {
		return Message{}, bad
	}
	rest = rest[end+1:]
	// VERSION、TIMESTAMP、HOSTNAME、APP-NAME、PROCID、MSGID 各以一个空格结束。
	var head [6][]byte
	for i := range head {
		space := bytes.IndexByte(rest, ' ')
		if space <= 0 {
			return Message{}, bad
		}
		head[i], rest = rest[:space], rest[space+1:]
	}
	if string(head[0]) != "1" {
		return Message{}, bad
	}
	// STRUCTURED-DATA：单个 "-"，或者一串 [..]。docker 送的是 "-"；有 [..] 时按转义规则跳过。
	switch {
	case len(rest) >= 1 && rest[0] == '-':
		rest = rest[1:]
	case len(rest) >= 1 && rest[0] == '[':
		skipped, ok := skipStructuredData(rest)
		if !ok {
			return Message{}, bad
		}
		rest = rest[skipped:]
	default:
		return Message{}, bad
	}
	if len(rest) > 0 {
		if rest[0] != ' ' {
			return Message{}, bad
		}
		rest = rest[1:]
	}
	rest = bytes.TrimPrefix(rest, []byte("\xef\xbb\xbf"))
	text := strings.TrimRight(string(rest), "\r\n")
	return Message{App: string(head[3]), Text: text}, nil
}

func skipStructuredData(b []byte) (int, bool) {
	i := 0
	for i < len(b) && b[i] == '[' {
		i++
		for i < len(b) && b[i] != ']' {
			if b[i] == '\\' {
				i++
			}
			i++
		}
		if i >= len(b) {
			return 0, false
		}
		i++ // ]
	}
	return i, true
}

// SplitTag 把 "<池>.<服务>" 拆开。服务要是三个来源之一，池要是合法的名字。
func SplitTag(tag string) (pool string, source Source, err error) {
	for _, s := range Sources {
		if p, ok := strings.CutSuffix(tag, "."+string(s)); ok {
			if ValidatePool(p) != nil {
				break
			}
			return p, s, nil
		}
	}
	return "", "", ErrDropped{DropUnknownTag}
}
