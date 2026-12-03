// Package udp 是 gateway-logd 听 docker syslog 驱动的那一头：回环上的 UDP，一个数据报一行。
package udp

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"time"

	"go.idp.xyz/idp-gateway/internal/gatewaylogs/domain"
)

// Listen 在 addr 上听 UDP。addr 必须写明回环地址：回环以外的地方谁都能往里塞行，
// 而这里的行没有任何身份可核对。recvBuffer 是内核接收缓冲（字节）；0 表示不设。
func Listen(addr string, recvBuffer int) (*net.UDPConn, error) {
	ap, err := netip.ParseAddrPort(addr)
	if err != nil {
		return nil, fmt.Errorf("--listen must be ip:port with the address written out: %w", err)
	}
	if !ap.Addr().IsLoopback() {
		return nil, fmt.Errorf("--listen %s is not a loopback address: anyone who can reach it could write log lines", addr)
	}
	conn, err := net.ListenUDP("udp", net.UDPAddrFromAddrPort(ap))
	if err != nil {
		return nil, err
	}
	if recvBuffer > 0 {
		// 内核可能给得比要的少；这只是尽力，丢了的数据报也没有别的办法数（UDP）。
		_ = conn.SetReadBuffer(recvBuffer)
	}
	return conn, nil
}

// Serve 一个一个读数据报交给 handle，直到 ctx 取消。它串行处理：一个数据报处理完才读下一个。
func Serve(ctx context.Context, conn *net.UDPConn, handle func([]byte)) error {
	go func() {
		<-ctx.Done()
		_ = conn.SetReadDeadline(time.Now())
	}()
	buf := make([]byte, domain.MaxDatagram+1)
	for {
		n, _, err := conn.ReadFromUDP(buf)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if errors.Is(err, net.ErrClosed) {
				return err
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			return err
		}
		handle(buf[:n])
	}
}
