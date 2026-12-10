package domain

import (
	"bytes"
	"strconv"
	"strings"
	"time"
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

// ChunkBytes 是 docker 的 syslog 驱动（UDP、RFC 5424）一条消息最多装多少字节：一行日志更长，它就切成这么长的几段，
// 每段一个数据报，没有「后面还有」的标记（ADR-0033 第 21 条，2026-12-10 量到：16000 字节整个到；16384 字节起被切）。
// 恰为这个长度的消息不是整行就是被切下来的第一段或中间一段，分不出来，所以按被切的算：
// 正常的网关行都在它以下（compile 出来的字段有上限，见 routecompile/domain/bodylog.go）。
const ChunkBytes = 16384

// IsFullChunk 说这一条消息的长度到了被切的那一刻。
func (m Message) IsFullChunk() bool { return len(m.Text) >= ChunkBytes }

// StartsLine 说这条消息看着是一行的开头：网关的行以 RFC 3339 的时间加制表符开头，限流服务与 gateway-authz 的行是 JSON 对象。
// 前一条是满长度的，而这一条不像开头，它就是被切的那一行的下一段。
func (m Message) StartsLine() bool {
	if strings.HasPrefix(m.Text, "{") {
		return true
	}
	ts, _, ok := strings.Cut(m.Text, "\t")
	if !ok {
		return false
	}
	_, err := time.Parse(time.RFC3339Nano, ts)
	return err == nil
}
